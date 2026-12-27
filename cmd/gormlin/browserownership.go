package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/bridge"
	"github.com/jeffpierce/gormlin/internal/browser/cef"
	browserlibrary "github.com/jeffpierce/gormlin/internal/browser/library"
	"github.com/jeffpierce/gormlin/internal/browser/ownership"
	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

func (b *browserWiring) configureOwnership(db *homes.Homes, pal browserlibrary.Palace, endpoint seam.SurfaceEndpoint, cancel func(context.Context, seam.OpaqueID) (seam.CancelOutcome, error)) {
	b.ownerStore = ownership.NewStore(db)
	b.libraryStore = browserlibrary.NewStore(db, pal)
	b.ownerEndpoint = endpoint
	b.cancelOperation = cancel
}

func (b *browserWiring) startOwnership(ctx context.Context) error {
	if b.ownerStore == nil {
		return fmt.Errorf("browser: ownership store unavailable")
	}
	a, err := ownership.New(ctx, b.ownerStore, b.targetID, b.generation, b.ownerEndpoint,
		b.setNativeTabOwners, b.postState, b.log)
	if err != nil {
		return err
	}
	b.ownership = a
	// The person's own click or key in a page an agent drives is taken here,
	// from the browser's native input route (browser_page_input.go).
	cef.SetPageInputObserver(b.observePageInput)
	return nil
}

// closeOwnership joins the authority's in-memory latch writer before the
// browser releases shared settings and data-root resources.
func (b *browserWiring) closeOwnership() error {
	// Stop taking page notices before the latch writer joins: a click during
	// shutdown marks an operation that is no longer driving the browser.
	cef.SetPageInputObserver(nil)
	if b.ownership == nil {
		return nil
	}
	if err := b.ownership.Close(); err != nil {
		b.log.Error("browser ownership shutdown durability unresolved", "module", "browser", "target_id", b.targetID,
			"generation", b.generation, "cause", "latest_latch_write_failed", "error", err.Error())
		return err
	}
	b.log.Info("browser ownership latch writer joined", "module", "browser", "target_id", b.targetID,
		"generation", b.generation)
	return nil
}

func (b *browserWiring) ownerSnapshot() seam.BrowserOwnership {
	if b.ownership == nil {
		return seam.BrowserOwnership{State: "unavailable", Cause: "ownership_not_initialized", LatchDurability: seam.BrowserLatchUnknown}
	}
	return b.ownership.Snapshot()
}

// admitBrowserMutation writes one admission receipt per call: admitted, or
// refused with its cause. The WebMCP refusal writes its own receipt.
func (b *browserWiring) admitBrowserMutation(ctx context.Context, action string) (context.Context, error) {
	e := tools.ExecutionContextFrom(ctx)
	receipt := []any{"module", "browser", "receipt", true, "operation_id", e.OperationID, "tool_call_id", e.ToolCallID, "action", action}
	refuse := func(cause string, err error) (context.Context, error) {
		b.log.Info("browser ownership admission", append(receipt, "admitted", false, "cause", cause, "error", err.Error())...)
		return nil, err
	}
	if b.ownership == nil {
		return refuse("ownership_unavailable", fmt.Errorf("browser ownership unavailable"))
	}
	o := e.AcceptedOrigin
	if o == nil {
		return refuse("accepted_origin_unavailable", fmt.Errorf("browser ownership: accepted origin unavailable"))
	}
	actor := seam.BrowserActor{OperationID: e.OperationID, ConversationID: o.ConversationID, StandingAgentID: e.StandingAgentID, HostID: o.Endpoint.HostID,
		EndpointID: o.Endpoint.EndpointID, AttachmentID: o.AttachmentID, AttachmentRevision: o.AttachmentRevision, AcceptedAt: e.AcceptedAt}
	b.mu.Lock()
	binding := browserTargetBinding{handle: b.activeHandle, targetID: b.targetID, generation: b.generation}
	b.mu.Unlock()
	if pinned, ok := browserTargetFromContext(ctx); ok && pinned != binding {
		return refuse("target_changed_before_admission", fmt.Errorf("browser target changed before admission"))
	}
	if binding.handle == 0 {
		return refuse("target_unavailable", fmt.Errorf("browser target unavailable"))
	}
	if err := b.admitWebMCPInteraction(binding.handle, action, e.OperationID, e.ToolCallID); err != nil {
		return nil, err
	}
	guard, err := b.ownership.Acquire(ctx, actor, latestHumanInput(e), e.OperationDone)
	if err != nil {
		return refuse("ownership_refused", err)
	}
	b.mu.Lock()
	unchanged := b.activeHandle == binding.handle && b.targetID == binding.targetID && b.generation == binding.generation
	b.mu.Unlock()
	if !unchanged {
		return refuse("target_changed_during_admission", fmt.Errorf("browser target changed during admission"))
	}
	guarded := withBrowserTarget(cef.WithInputGuard(ctx, guard), binding)
	inputAction := false
	switch action {
	case "click_selector", "type_into_selector", "scroll", "select_option":
		inputAction = true
	}
	if err := b.ensureRendererViewport(guarded, binding.handle, inputAction); err != nil {
		return refuse("renderer_viewport_unavailable", err)
	}
	switch action {
	case "new_tab", "switch_tab", "close_tab", "stop", "handle_dialog":
		// These do not act on the page showing now. A new tab and a dialog's tab
		// come under the site rules where they are known.
	default:
		if err := b.driveSiteTab(guarded, binding.handle, action); err != nil {
			return refuse("site_rules_unavailable", err)
		}
	}
	b.log.Info("browser ownership admission", append(receipt, "admitted", true)...)
	return guarded, nil
}

// latestHumanInput is the newest human message this operation has received:
// the Allow agent grant is ordered against it, not against a clock.
func latestHumanInput(e tools.ExecutionContext) seam.OpaqueID {
	if e.LatestHumanInput != nil {
		if latest := e.LatestHumanInput(); latest != "" {
			return latest
		}
	}
	return e.HumanSourceMessageID
}

func ownershipAction(action string) bool {
	return action == "take_wheel" || action == "stop_agent" || action == "resume_agent" || action == "allow_agent"
}

func (b *browserWiring) controlOwnership(ctx context.Context, cmd bridge.BrowserControlEvent, result bridge.BrowserControlResult) bridge.BrowserControlResult {
	intervention := cmd.Action == "take_wheel" || cmd.Action == "stop_agent"
	if b.ownership == nil {
		result.InputOwner = b.ownerSnapshot()
		result.Outcome = "rejected"
		result.ErrorCode = "ownership_unavailable"
		b.logOwnershipControl(cmd, result, "")
		return result
	}
	var cancelErr error
	var onResolved func(seam.OpaqueID)
	var resolvedOperation seam.OpaqueID
	if intervention {
		onResolved = func(operation seam.OpaqueID) {
			resolvedOperation = operation
			if cmd.Action != "stop_agent" || operation == "" {
				return
			}
			if b.cancelOperation == nil {
				cancelErr = errors.New("browser operation cancellation unavailable")
				return
			}
			_, cancelErr = b.cancelOperation(ctx, operation)
		}
	}
	err := b.ownership.Control(string(cmd.Action), cmd.Endpoint, onResolved)
	err = errors.Join(err, cancelErr)
	result.InputOwner = b.ownerSnapshot()
	if err != nil {
		result.Outcome = "rejected"
		result.ErrorCode = "ownership_rejected"
		if ownership.IsLatchPersistenceFailure(err) {
			// The state banner carries the safe current-intent failure; do not
			// expose a filesystem path or settings implementation detail to UI.
			result.ErrorCode = "latch_persistence_failed"
		} else {
			result.Error = err.Error()
		}
	} else {
		result.Outcome = "accepted"
		if intervention {
			b.releaseSiteTabs("operator_"+string(cmd.Action), func(*siteDriver) bool { return true })
		}
	}
	b.logOwnershipControl(cmd, result, resolvedOperation)
	b.postState()
	return result
}

// logOwnershipControl writes the one receipt for an operator ownership
// control, with the error code and cause of a rejection.
func (b *browserWiring) logOwnershipControl(cmd bridge.BrowserControlEvent, result bridge.BrowserControlResult, resolved seam.OpaqueID) {
	status := result.InputOwner.LatchDurability
	pending := status == seam.BrowserLatchPending || status == seam.BrowserLatchFailed
	durabilityFailure := ""
	if status == seam.BrowserLatchFailed {
		durabilityFailure = "settings_write_failed"
	}
	b.log.Info("browser ownership control", "module", "browser", "receipt", true, "action", cmd.Action,
		"target_id", result.TargetID, "generation", result.Generation,
		"resolved_operation_id", resolved, "outcome", result.Outcome, "revision", result.InputOwner.Revision,
		"error_code", result.ErrorCode, "error", result.Error,
		"latch_durability", result.InputOwner.LatchDurability,
		"latch_write_pending", pending, "latch_write_failure", durabilityFailure)
}
