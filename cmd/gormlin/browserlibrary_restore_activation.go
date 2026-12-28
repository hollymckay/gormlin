package main

import (
	"context"
	"errors"
	"fmt"
	"runtime"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

type browserRestoreActivation struct {
	old, target        cef.BrowserKey
	oldID, targetID    string
	claimed            bool
	hide, presentation *cef.DispatchTicket
}

// restoreSavedActivation shows the selected tab. The page's place can change
// while it is being shown (a line above the page comes or goes): it is then
// measured again, as for a tab a page opens. Only a tab that could not be shown
// at all says so.
func (b *browserWiring) restoreSavedActivation(ctx context.Context, s *browserTabRestoreState) error {
	err := retryAdoptionPresentation(ctx, func(int) error { return b.restoreTabActivation(ctx, s, nil) }, func(attempt int, err error) bool {
		b.log.Info("browser tab presentation retry", "module", "browser", "receipt", true, "tab_id", s.activeID, "attempt", attempt, "error", err)
		return true
	})
	if err != nil {
		b.mu.Lock()
		if tab := b.tabs[b.activeHandle]; tab != nil && tab.selection == s && !b.attached {
			b.stateError = "This tab could not be shown. Select it again."
		}
		b.mu.Unlock()
	}
	return err
}

func (b *browserWiring) restoreTabActivation(ctx context.Context, s *browserTabRestoreState, adoption *browserPopupAdoption) error {
	ctx = b.ordinaryEffectContext(ctx)
	s.activationMu.Lock()
	defer s.activationMu.Unlock()
	if s.activeID == "" {
		return nil
	}
	b.presentationMu.Lock()
	if scope, _ := ctx.Value(browserSelectionScopeKey{}).(browserSelectionScope); scope.id == 0 {
		b.mu.Lock()
		err := b.admitOrdinaryMutationLocked(ctx)
		b.mu.Unlock()
		if err != nil {
			b.presentationMu.Unlock()
			return err
		}
	}
	if s.nativeGuard != nil {
		if err := s.nativeGuard(); err != nil {
			b.presentationMu.Unlock()
			return err
		}
	}
	b.persistence.mu.Lock()
	declined := b.persistence.preparation != nil && b.persistence.preparation.declined
	b.persistence.mu.Unlock()
	b.mu.Lock()
	current := b.tabs[b.activeHandle]
	attached := b.attached
	b.mu.Unlock()
	if s.preserveCurrentAfterStay && declined && attached && current != nil && (s.activation == nil || current.Key != s.activation.target) && !s.host.BrowserClosed(current.Key) {
		b.presentationMu.Unlock()
		return nil
	}
	if s.activation == nil {
		b.mu.Lock()
		target := b.tabByIDLocked(s.activeID)
		if target == nil {
			b.mu.Unlock()
			b.presentationMu.Unlock()
			return nil
		}
		// A tab already shown needs no presentation unless it still holds its
		// saved page unloaded; a prompt presentation never loads it.
		if target.Handle == b.activeHandle && attached && (target.deferred == nil || s.promptScope != 0) {
			b.mu.Unlock()
			b.presentationMu.Unlock()
			return nil
		}
		if target.deferred != nil && s != &b.tabRestore && target.selection != s {
			// A tab holding its saved page already has a presentation owner;
			// a later switch must not claim the tab out from under it.
			b.mu.Unlock()
			b.presentationMu.Unlock()
			return errRestoreSelectionSuperseded
		}
		old := b.tabs[b.activeHandle]
		if !target.Key.Valid() || (old != nil && !old.Key.Valid()) {
			b.mu.Unlock()
			b.presentationMu.Unlock()
			return fmt.Errorf("restore activation lacks exact native identity")
		}
		s.activation = &browserRestoreActivation{target: target.Key, targetID: target.ID}
		b.mu.Unlock()
	}
	a := s.activation
	if !a.claimed {
		b.mu.Lock()
		target := b.tabs[a.target.Handle()]
		if target == nil || target.Key != a.target {
			b.mu.Unlock()
			b.presentationMu.Unlock()
			return fmt.Errorf("restore activation target retired")
		}
		if adoption != nil && (b.activeHandle != adoption.initialActive || b.activeTabID != adoption.initialTabID) {
			b.mu.Unlock()
			b.presentationMu.Unlock()
			return errRestoreSelectionSuperseded
		}
		// The startup cursor, and a foreign selection the startup stage resumes,
		// must not publish over a selection that owns the tab on screen. That
		// owner may still be driving the browser it has to show, or the one it has
		// yet to hide, and taking the logical active tab here would leave a
		// browser on screen with no owner left to present or hide it. An ordinary
		// switch made exactly this claim itself and still takes the tab.
		if activeID, cause := b.startupYieldBeforeClaimLocked(ctx, s, target); cause != "" {
			tabID, browserKey := target.ID, target.Key
			b.mu.Unlock()
			b.presentationMu.Unlock()
			b.log.Info("browser restore activation yielded active selection", "module", "browser", "receipt", true,
				"tab_id", tabID, "browser_key", browserKey.String(), "active_tab_id", activeID, "cause", cause)
			return errRestoreSelectionSuperseded
		}
		// A selection that claimed this tab after the target was staged owns it
		// and the hide it still owes. Publishing over it here would leave that
		// browser on screen with no owner left to hide it.
		if target.selection != nil && target.selection != s {
			b.mu.Unlock()
			b.presentationMu.Unlock()
			b.log.Info("browser restore activation yielded selection", "module", "browser", "receipt", true,
				"tab_id", target.ID, "browser_key", target.Key.String(), "cause", "selection_replaced_before_claim")
			return errRestoreSelectionSuperseded
		}
		// Record the hide this selection owes before publishing the logical
		// active tab. The browser still on screen is not always the logically
		// active one: a pending selection that never hid its own predecessor
		// never reached its presentation, so the browser it inherited is the
		// visible one. A presentation already queued has paid that hide and
		// left no debt, and the replaced tab itself is then on screen. The tab
		// being presented is never its own hide, and a browser the host has
		// already retired cannot be carried as visible.
		inheritedHide := b.recordRestoreHideDebtLocked(s, target)
		a.old, a.oldID = s.hideKey, s.hideID
		if inheritedHide {
			b.log.Info("browser restore activation hides inherited browser", "module", "browser", "receipt", true,
				"tab_id", target.ID, "browser_key", target.Key.String(), "outstanding_hide", a.old.String(),
				"cause", "unresolved_hide_obligation")
		}
		b.activeHandle, b.activeTabID = target.Handle, target.ID
		b.url, b.title, b.loading = target.URL, target.Title, target.Loading
		b.attached = false
		b.reason = "browser_restore_activation_pending"
		b.stateError = "" // a line here would move the page that is being shown
		b.observation.Revision++
		target.selection = s
		a.claimed = true
		b.mu.Unlock()
	}
	// A pre-claimed owner installed over a selection that still owed a hide
	// (carryRestoreHideDebtLocked) never ran the claim above: take that debt
	// here, on this goroutine, so the activation is never written elsewhere.
	b.mu.Lock()
	if !a.old.Valid() && s.hideKey.Valid() && s.hideKey != a.target {
		if s.host.BrowserClosed(s.hideKey) {
			retiredHide := s.hideKey
			forgetRestoreHideDebtLocked(s, s.hideKey, s.hideID)
			b.log.Info("browser restore activation released retired hide", "module", "browser", "receipt", true,
				"tab_id", a.targetID, "browser_key", a.target.String(), "outstanding_hide", retiredHide.String(),
				"cause", "hide_target_retired_before_claim")
		} else {
			a.old, a.oldID = s.hideKey, s.hideID
			b.log.Info("browser restore activation hides inherited browser", "module", "browser", "receipt", true,
				"tab_id", a.targetID, "browser_key", a.target.String(), "outstanding_hide", a.old.String(),
				"cause", "unresolved_hide_obligation")
		}
	}
	b.mu.Unlock()
	selectionGuard := func() error {
		if s.nativeGuard != nil {
			if err := s.nativeGuard(); err != nil {
				return err
			}
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		tab := b.tabs[a.target.Handle()]
		if tab == nil || tab.Key != a.target || b.activeHandle != a.target.Handle() || tab.selection != s {
			return errRestoreSelectionSuperseded
		}
		return nil
	}
	retired := a.old.Valid() && s.host.BrowserClosed(a.old)
	if retryRestoreHide(ctx, a.hide, retired) {
		b.log.Info("browser restore activation discarded refused hide", "module", "browser", "receipt", true,
			"tab_id", a.targetID, "outstanding_hide", a.old.String(), "retired", retired, "cause", "retry_before_effect")
		a.hide = nil
	}
	if a.old.Valid() && a.old != a.target && !retired && a.hide == nil {
		a.hide = s.host.ShowBrowser(ctx, a.old, false, selectionGuard)
	}
	b.presentationMu.Unlock()
	b.postState()
	if a.hide != nil {
		if o, err := a.hide.Wait(ctx); err != nil {
			// The old key may have retired between enqueue and browserGuard.
			// Check the exact host record now, not the pre-enqueue snapshot.
			if failure := restoreHideWaitError(ctx, o, err, s.host.BrowserClosed(a.old)); failure != nil {
				return fmt.Errorf("restore previous tab hide: %w", failure)
			}
			a.hide = nil
			b.log.Info("browser restore activation released retired hide", "module", "browser", "receipt", true,
				"tab_id", a.targetID, "browser_key", a.target.String(), "outstanding_hide", a.old.String(),
				"cause", "hide_target_retired_before_guard", "dispatch_id", o.ID)
		}
	}
	if a.old.Valid() {
		b.mu.Lock()
		forgetRestoreHideDebtLocked(s, a.old, a.oldID)
		b.mu.Unlock()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := b.activateDeferredTab(ctx, s.host, a.target, s); err != nil {
		return fmt.Errorf("restore deferred tab navigation: %w", err)
	}
	if restoreDispatchRetryable(a.presentation) {
		a.presentation = nil
	}
	if a.presentation == nil {
		b.mu.Lock()
		stage, visible, zoom := b.stageRect, b.stageVisible, b.stageZoom
		holes := cloneStageOcclusions(b.stageOcclusions)
		b.mu.Unlock()
		renderer, source, err := b.resolveRendererRect(ctx, s.host, stage)
		if err != nil {
			return err
		}
		geometryGuard := func() error {
			if err := selectionGuard(); err != nil {
				return err
			}
			b.mu.Lock()
			defer b.mu.Unlock()
			if b.stageRect != stage || b.stageVisible != visible || b.stageZoom != zoom || !sameBrowserOcclusions(b.stageOcclusions, holes) {
				return errRestoreGeometrySuperseded
			}
			return b.secureHiddenLocked(0, a.target)
		}
		b.presentationMu.Lock()
		if err := geometryGuard(); err != nil {
			b.presentationMu.Unlock()
			return err
		}
		b.rememberRendererRect(renderer, source)
		a.presentation = s.host.ApplyBrowserPresentation(ctx, a.target, stage, renderer, holes, zoom, visible, geometryGuard)
		b.presentationMu.Unlock()
	}
	if _, err := a.presentation.Wait(ctx); err != nil {
		var secondary *cef.PresentationError
		if runtime.GOOS != "darwin" || !errors.As(err, &secondary) || !secondary.Secondary {
			return fmt.Errorf("restore active tab presentation: %w", err)
		}
		b.log.Warn("browser selected tab secondary presentation pending", "module", "browser", "tab_id", a.targetID, "retry", "current_stage_measurement")
	}
	b.presentationMu.Lock()
	defer b.presentationMu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	target := b.tabs[a.target.Handle()]
	if target == nil || target.ID != a.targetID || target.Key != a.target {
		return fmt.Errorf("restore activation target changed")
	}
	if b.activeHandle != target.Handle || target.selection != s {
		return errRestoreSelectionSuperseded
	}
	b.observation.NativeBrowserID = target.NativeBrowserID
	b.attached = true
	b.reason, b.stateError = "", ""
	b.observation.Revision++
	b.refreshNavFlagsLocked()
	return nil
}

func sameBrowserOcclusions(a, b []cef.OcclusionRect) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
