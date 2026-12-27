package main

// headless_nav.go -- navigation and tab receipts for the headless browser.
// Same contract as the visible browser's receipt: "issued" means the native
// command was dispatched, never that a document loaded.

import (
	"context"
	"errors"
	"time"

	"github.com/jeffpierce/gormlin/internal/bridge"
	"github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/shell"
	"github.com/jeffpierce/gormlin/internal/tools"
	browsertools "github.com/jeffpierce/gormlin/internal/tools/browser"
)

// headlessNavigation issues one navigation on s. Destination policy is the
// agent's egress policy, the same check the visible browser applies, except
// that a browser MCP face origin gets the fixed face policy instead.
func (b *browserWiring) headlessNavigation(s *headlessSurface) browsertools.Navigation {
	return b.headlessNavigationOn(s, s)
}

// headlessNavigator is the command set a receipt dispatches; a test replaces it
// because cef.AgentSession runs only against a started CEF host.
type headlessNavigator interface {
	Navigate(ctx context.Context, url string) error
	Back(ctx context.Context) error
	Forward(ctx context.Context) error
	Reload(ctx context.Context) error
	Stop(ctx context.Context) error
}

func (b *browserWiring) headlessNavigationOn(s *headlessSurface, commands headlessNavigator) browsertools.Navigation {
	return func(ctx context.Context, action, url string) seam.BrowserNavigationReceipt {
		execution := tools.ExecutionContextFrom(ctx)
		origin := tools.OriginFromContext(ctx)
		before := s.observation()
		r := seam.BrowserNavigationReceipt{
			OperationID: seam.NewOpaqueID(), ParentOperationID: execution.OperationID,
			ToolCallID: execution.ToolCallID, ConfigRevision: execution.ConfigRevision,
			OriginKind: origin.Kind, OriginID: origin.ID, Action: action, RequestedURL: url,
			TargetID: s.targetID, Generation: 1, ExpectedDocumentRevision: before.DocumentRevision,
			Outcome: "rejected", Completion: "not_confirmed", Association: "not_correlated",
			IssuedAt: time.Now().UTC(),
		}
		if err := s.alive(); err != nil {
			r.ErrorCode, r.Error = "renderer_gone", err.Error()
		} else if action == bridge.BrowserActionNavigate {
			var egressErr error
			switch {
			case origin.Kind != "browser-mcp":
				egressErr = b.checkAgentDestination(ctx, url)
			case b.egress == nil:
				egressErr = errors.New("egress: no guard is wired, so the browser MCP face's destination cannot be checked")
			default:
				// The face has no agent row or tier to widen it, so the fixed face policy decides alone.
				egressErr = b.egress.CheckFaceNavigation(ctx, url)
			}
			if egressErr != nil {
				r.ErrorCode, r.Error = egressErrorCode(egressErr), egressErr.Error()
			}
		}
		if r.ErrorCode == "" {
			dispatchCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := dispatchNavigation(dispatchCtx, commands, action, url)
			cancel()
			switch {
			case err == nil:
				r.Outcome, r.EffectStarted = "issued", true
			default:
				var dispatchErr *cef.DispatchError
				if errors.As(err, &dispatchErr) {
					r.ErrorCode, r.EffectStarted = dispatchErr.Code, dispatchErr.EffectStarted
					if dispatchErr.EffectStarted {
						r.Outcome = "effect_interrupted"
					}
				} else {
					r.ErrorCode, r.Outcome, r.EffectStarted = "native_dispatch_failed", "effect_interrupted", true
				}
				r.Error = err.Error()
			}
		}
		// A stop starts no document, so waiting for one would hold the answer for the full bound.
		if r.Outcome == "issued" && action != bridge.BrowserActionStop {
			r.ObservationWait = s.waitForDocument(ctx, before.DocumentRevision)
		}
		r.SettledAt = time.Now().UTC()
		r.ObservedState = s.observation()
		b.log.Info("headless browser navigation receipt", "module", "browser", "receipt", true,
			"operation_id", r.OperationID, "parent_operation_id", r.ParentOperationID,
			"tool_call_id", r.ToolCallID, "origin_kind", r.OriginKind, "origin_id", r.OriginID,
			"config_revision", r.ConfigRevision, "target_id", r.TargetID, "action", action,
			"requested_url", shell.RedactNavigationURL(url), "outcome", r.Outcome,
			"error_code", r.ErrorCode, "error", r.Error, "effect_started", r.EffectStarted,
			"observation_wait", r.ObservationWait, "elapsed_ms", r.SettledAt.Sub(r.IssuedAt).Milliseconds())
		return r
	}
}

func dispatchNavigation(ctx context.Context, commands headlessNavigator, action, url string) error {
	switch action {
	case bridge.BrowserActionNavigate:
		return commands.Navigate(ctx, url)
	case bridge.BrowserActionBack:
		return commands.Back(ctx)
	case bridge.BrowserActionForward:
		return commands.Forward(ctx)
	case bridge.BrowserActionReload:
		return commands.Reload(ctx)
	case bridge.BrowserActionStop:
		return commands.Stop(ctx)
	}
	return &cef.DispatchError{Code: "unknown_action", Cause: errors.New("headless browser has no navigation action " + action)}
}

// Stop cancels the load in flight and leaves the loading state to the native
// events, because a stop starts no document for dispatchLoading to predict.
func (s *headlessSurface) Stop(ctx context.Context) error { return s.session.Stop(ctx) }

// waitForDocument blocks, bounded, until a main-frame load completes after
// prior. It is an observation, not proof this command loaded that document.
func (s *headlessSurface) waitForDocument(ctx context.Context, prior uint64) string {
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		s.mu.Lock()
		observed := s.document > prior && !s.loading
		gone := s.rendererGone != nil
		changed := s.changed
		s.mu.Unlock()
		switch {
		case observed:
			return "new_document_observed"
		case gone:
			return "renderer_gone"
		}
		select {
		case <-changed:
		case <-waitCtx.Done():
			if ctx.Err() != nil {
				return "cancelled"
			}
			return "timed_out"
		}
	}
}

// headlessNewTab refuses: a headless browser is one page. The agent navigates
// that page; a second tab would be a second invisible browser nobody budgeted.
func (s *headlessSurface) newTab(ctx context.Context, url string) browsertools.TabCreationReceipt {
	execution := tools.ExecutionContextFrom(ctx)
	return browsertools.TabCreationReceipt{
		OperationID: seam.NewOpaqueID(), ParentOperationID: execution.OperationID,
		ToolCallID: execution.ToolCallID, ConfigRevision: execution.ConfigRevision,
		Action: "new_tab", RequestedURL: url, TargetID: s.targetID, Generation: 1,
		Outcome: "rejected", Completion: "not_confirmed", Association: "not_correlated",
		ErrorCode: "headless_single_page",
		Error:     "this run browses in an invisible one-page browser; use navigate to load a page in it",
	}
}
