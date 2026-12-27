package main

import (
	"context"
	"errors"
	"time"

	"github.com/jeffpierce/gormlin/internal/bridge"
	"github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

// issueNavigation is the shared toolbar/tool dispatch boundary. Its terminal
// outcome is about issuing a native command, never about loading a document.
// CEF's request observations are delivered independently through fanout.
func (b *browserWiring) issueNavigation(ctx context.Context, action, url string) seam.BrowserNavigationReceipt {
	return b.issueBrowserNavigation(ctx, action, url, nil)
}

// browserActionNavigates reports whether the adapter dispatches action at all.
func browserActionNavigates(action string) bool {
	switch action {
	case bridge.BrowserActionNavigate, bridge.BrowserActionHome, bridge.BrowserActionBack,
		bridge.BrowserActionForward, bridge.BrowserActionReload, bridge.BrowserActionReloadHard,
		bridge.BrowserActionStop:
		return true
	}
	return false
}

func (b *browserWiring) issueBrowserNavigation(ctx context.Context, action, url string, operatorStop *cef.BrowserKey) seam.BrowserNavigationReceipt {
	execution := tools.ExecutionContextFrom(ctx)
	origin := tools.OriginFromContext(ctx)
	b.mu.Lock()
	r := seam.BrowserNavigationReceipt{
		OperationID: seam.NewOpaqueID(), ParentOperationID: execution.OperationID,
		ToolCallID: execution.ToolCallID, ConfigRevision: execution.ConfigRevision,
		OriginKind: origin.Kind, OriginID: origin.ID, Action: action, RequestedURL: url,
		TargetID: b.targetID, Generation: b.generation,
		ExpectedDocumentRevision: b.observation.DocumentRevision,
		Outcome:                  "rejected", Completion: "not_confirmed", Association: "not_correlated",
		IssuedAt: time.Now().UTC(),
	}
	if operatorStop == nil {
		if err := b.admitOrdinaryMutationLocked(ctx); err != nil {
			r.ErrorCode, r.Error = "ordinary_work_unavailable", err.Error()
		}
	} else if binding, ok := browserTargetFromContext(ctx); ok {
		r.TargetID, r.Generation = binding.targetID, binding.generation
	}
	retained, _ := ctx.Value(retainedTabNavigationKey{}).(*retainedTabNavigation)
	handle := b.activeHandle
	if binding, ok := browserTargetFromContext(ctx); ok {
		handle = binding.handle
	}
	// Snapshot the key of the tab this command binds to, once, under this lock.
	// A stop names its tab itself and a retained navigation names its own; the
	// later supersession must use this key, never a fresh handle lookup, or it
	// would retire a replacement tab's pending intent instead of its own.
	var key cef.BrowserKey
	if operatorStop != nil {
		handle, key = operatorStop.Handle(), *operatorStop
	} else if retained != nil {
		key = retained.key
	} else if tab := b.tabs[handle]; tab != nil {
		key = tab.Key
	}
	private, tabID := false, ""
	if tab := b.tabs[handle]; tab != nil {
		private, tabID = tab.Private, tab.ID
	}
	if retained != nil {
		r.OperationID, tabID = retained.operation, retained.tabID
		retained.receipt = r
	} else if r.ErrorCode == "" {
		// Only this snapshot's tab owns the intent: an operator stop that raced a
		// replacement must leave the replacement's intent alone.
		if tab := b.tabs[handle]; tab != nil && tab.Key == key {
			tab.navigationIntent = r.OperationID
		}
	}
	attached := b.attached && b.adapter != nil
	b.mu.Unlock()
	if private && (action == bridge.BrowserActionHome || action == bridge.BrowserActionNavigate && localHomeAddress(url)) {
		url, r.RequestedURL = privateBrowserHomeURL, privateBrowserHomeURL
	}
	if r.ConfigRevision.IsZero() && b.configRevision != nil {
		r.ConfigRevision = b.configRevision()
	}
	if r.ErrorCode == "" && action == bridge.BrowserActionHome && !private {
		if b.homepage != nil {
			url, r.ConfigRevision = b.homepage()
			r.RequestedURL = url
		}
		if b.homepage == nil || url == "" || r.ConfigRevision.IsZero() {
			r.ErrorCode = "home_unavailable"
		}
	}
	if r.ErrorCode == "" && action == bridge.BrowserActionNavigate {
		if egressErr := b.checkAgentDestination(ctx, url); egressErr != nil {
			r.ErrorCode, r.Error = egressErrorCode(egressErr), egressErr.Error()
		}
	}
	var err error
	var siteRefused <-chan struct{}
	if r.ErrorCode != "" {
		// Configuration absence is a pre-dispatch refusal, with no native effect.
	} else if !attached {
		r.ErrorCode = "host_unavailable"
	} else {
		// Admitted, configured, egress-checked and attached: this command now
		// owns the supersession of the intents bound to its snapshotted key. An
		// unknown action dispatches nothing and must not consume them.
		var retiredDeferred bool
		if browserActionNavigates(action) {
			b.mu.Lock()
			retiredDeferred = b.supersedeInitialTabNavigationLocked(key)
			if retained == nil && navigationCause(ctx) != "final_tab_home" {
				b.supersedeFinalHomeLocked(key)
			}
			b.mu.Unlock()
		}
		if retiredDeferred {
			// No later callback reports a removed deferred navigation, so its
			// removal is persisted here rather than waited for.
			b.queueLibraryEventSave()
		}
		b.log.Debug("browser navigation superseded tab intents", "module", "browser",
			"action", action, "browser_key", key.String(), "deferred_retired", retiredDeferred)
		// Native queue admission is bounded even when a browser callback wedges.
		dispatchCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		refused, stop := b.siteBlocks.awaitRefusal(execution.OperationID, tabID)
		defer stop()
		siteRefused = refused
		switch action {
		case bridge.BrowserActionNavigate, bridge.BrowserActionHome:
			if retained != nil {
				err = b.dispatchRetainedTabNavigation(dispatchCtx, retained, url)
			} else {
				err = b.adapter.Navigate(dispatchCtx, url)
			}
		case bridge.BrowserActionBack:
			err = b.adapter.Back(dispatchCtx)
		case bridge.BrowserActionForward:
			err = b.adapter.Forward(dispatchCtx)
		case bridge.BrowserActionReload:
			err = b.adapter.Reload(dispatchCtx)
		case bridge.BrowserActionReloadHard:
			err = b.adapter.ReloadHard(dispatchCtx)
		case bridge.BrowserActionStop:
			if operatorStop != nil {
				err = b.adapter.host.StopBrowserLoad(dispatchCtx, *operatorStop)
			} else {
				err = b.adapter.Stop(dispatchCtx)
			}
		default:
			r.ErrorCode = "unknown_action"
		}
		cancel()
		if r.ErrorCode == "" && err == nil {
			r.Outcome, r.EffectStarted = "issued", true
		} else if operatorStop != nil && errors.Is(err, cef.ErrCloseTargetGone) {
			r.Outcome = "accepted"
			r.ErrorCode = "target_already_gone"
		} else if err != nil {
			var dispatchErr *cef.DispatchError
			if errors.As(err, &dispatchErr) {
				r.ErrorCode, r.EffectStarted = dispatchErr.Code, dispatchErr.EffectStarted
				if r.EffectStarted {
					r.Outcome = "effect_interrupted"
				}
			} else {
				r.ErrorCode, r.Outcome, r.EffectStarted = "native_dispatch_failed", "effect_interrupted", true
			}
		}
	}
	// An operator navigation hands keyboard focus to the page (the active tab's
	// view); the focus receipt names the caller's cause. focusNativeTab itself
	// refuses unless the operator owns input.
	if r.Outcome == "issued" && r.ToolCallID == "" && action == bridge.BrowserActionNavigate {
		b.mu.Lock()
		tabID, visible := b.activeTabID, b.stageVisible
		b.mu.Unlock()
		_ = b.focusNativeTab(ctx, b.adapter.host, b.adapter.currentHandleNow(), tabID, navigationCause(ctx), visible)
	}
	if r.Outcome == "issued" && r.ToolCallID != "" && action != bridge.BrowserActionStop {
		r.ObservationWait = b.waitForBrowserObservation(ctx, r.ExpectedDocumentRevision, siteRefused)
	}
	r.SettledAt = time.Now().UTC()
	b.mu.Lock()
	b.observation.Revision++
	b.observation.ObservedAt = r.SettledAt
	r.ObservedState = b.observationLocked()
	if tab := b.activeTabLocked(); r.ToolCallID != "" && tab != nil &&
		(tab.Handle != handle || tab.Secure || tab.Private && !tab.AgentReadable) {
		r.ObservedState = seam.BrowserObservation{}
	}
	// Value copy: subsequent callbacks cannot rewrite an earlier tool result.
	b.lastNavigation, b.lastNavigationTab = &r, b.tabs[handle]
	b.mu.Unlock()
	b.log.Info("browser navigation receipt", "module", "browser", "receipt", true,
		"operation_id", r.OperationID, "parent_operation_id", r.ParentOperationID,
		"tool_call_id", r.ToolCallID, "origin_kind", r.OriginKind, "origin_id", r.OriginID,
		"config_revision", r.ConfigRevision, "target_id", r.TargetID, "generation", r.Generation,
		"expected_document_revision", r.ExpectedDocumentRevision, "action", action,
		"requested_url", tabLogURL(private, b.tabSecure(handle), url), "outcome", r.Outcome,
		"error_code", r.ErrorCode, "error", r.Error, "effect_started", r.EffectStarted,
		"completion", r.Completion, "association", r.Association, "observation_wait", r.ObservationWait, "title_observed", r.ObservedState.TitleObserved,
		"elapsed_ms", r.SettledAt.Sub(r.IssuedAt).Milliseconds())
	b.postState()
	return r
}

// navigationCauseKey carries why an operator issued a navigation:
// toolbar_navigate (the address field, a suggestion, a bookmark or a history
// entry), final_tab_home or closed_tab_reopen.
type navigationCauseKey struct{}

func withNavigationCause(ctx context.Context, cause string) context.Context {
	return context.WithValue(ctx, navigationCauseKey{}, cause)
}

// navigationCause is the cause its caller named; operator_navigate when none.
func navigationCause(ctx context.Context) string {
	if cause, _ := ctx.Value(navigationCauseKey{}).(string); cause != "" {
		return cause
	}
	return "operator_navigate"
}

func (b *browserWiring) observationLocked() seam.BrowserObservation {
	value := b.observation
	value.URL, value.Title = b.publishedPageLocked()
	value.Loading = b.loading
	// A new document that has not yet reported its own title must not be paired
	// with the previous page's title: report the title unknown instead.
	value.TitleObserved = !b.titlePendingLocked()
	if !value.TitleObserved {
		value.Title = ""
	}
	return value
}

func (b *browserWiring) titlePendingLocked() bool {
	tab := b.activeTabLocked()
	return tab != nil && tab.titlePending
}

// titleGrace bounds how long a settled new document waits for its own title.
const titleGrace = 750 * time.Millisecond

// A bounded observation wait preserves usable sequential tool actions without
// inventing command correlation. A newer document can belong to another actor;
// the receipt continues to report not_correlated association even when this wakes.
func (b *browserWiring) waitForBrowserObservation(ctx context.Context, priorDocument uint64, siteRefused <-chan struct{}) string {
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var grace <-chan time.Time
	for {
		select {
		case <-siteRefused:
			return "site_blocked"
		default:
		}
		b.mu.Lock()
		observed := b.observation.DocumentRevision > priorDocument && !b.loading
		titlePending := observed && b.titlePendingLocked()
		changed := b.observationChanged
		attached := b.attached
		b.mu.Unlock()
		if observed && !titlePending {
			return "new_document_observed"
		}
		if titlePending && grace == nil {
			timer := time.NewTimer(titleGrace)
			defer timer.Stop()
			grace = timer.C
			b.log.Debug("browser navigation wait: new document observed before its title", "module", "browser",
				"reason", "title_pending", "grace_ms", titleGrace.Milliseconds())
		}
		if !attached {
			return "host_unavailable"
		}
		select {
		case <-changed:
		case <-siteRefused:
		case <-grace:
			b.log.Info("browser navigation wait: settled without the new document's title", "module", "browser",
				"effect", "receipt_reports_title_observed_false", "reason", "title_not_reported_within_grace",
				"grace_ms", titleGrace.Milliseconds())
			return "new_document_observed"
		case <-waitCtx.Done():
			if ctx.Err() != nil {
				return "cancelled"
			}
			return "timed_out"
		}
	}
}
