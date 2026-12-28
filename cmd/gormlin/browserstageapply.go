package main

import (
	"context"
	"errors"
	"runtime"
	"strconv"

	"github.com/jeffpierce/gormlin/internal/bridge"
	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// StageRect serializes shell geometry with tab identity and observed shell zoom.
// Device scale belongs to the native backing store, separately from app zoom.
func (b *browserWiring) applyStageRect(ctx context.Context, ev bridge.StageRectEvent, sequence uint64, admit func() error) {
	if b.gate.EngineMissing {
		return
	}
	b.mu.Lock()
	if admit() != nil {
		b.mu.Unlock()
		return
	}
	host, handle, tabID := b.adapter, b.activeHandle, b.activeTabID
	var key cef.BrowserKey
	if tab := b.tabs[handle]; tab != nil {
		key = tab.Key
	}
	previousVisible := b.surfaceVisible
	b.mu.Unlock()
	if host != nil && handle != 0 && !key.Valid() {
		key, _ = host.host.BrowserKey(handle)
	}
	activeGuard := func() error {
		if !b.persistence.stageApply.current(sequence) {
			return cef.ErrStageFeedSuperseded
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		if err := admit(); err != nil {
			return err
		}
		return b.stageTargetChangeLocked(host, handle, tabID, key)
	}
	cause := stageVisibilityCause(ev, previousVisible)
	// Stage hiding is independent of zoom/renderer geometry availability.
	if host != nil && handle != 0 && !ev.Visible {
		_, hideErr := host.host.HideBrowserPane(ctx, key, activeGuard).Wait(context.Background())
		if !b.persistence.stageApply.current(sequence) {
			return
		}
		if hideErr != nil && !b.stageEffectReplaced("hide", handle, tabID, cause, hideErr) {
			b.log.Warn("browser stage hide failed", "effect", "tab_may_stay_visible", "module", "browser", "handle", handle, "visibility_cause", cause, "cause", hideErr)
		}
		b.mu.Lock()
		if hideErr == nil {
			b.surfaceVisible = false
		}
		b.mu.Unlock()
	}
	zoom := 1.0
	if host != nil {
		var err error
		var epoch uint64
		zoom, epoch, err = host.host.AppliedShellZoom(ctx)
		if !b.persistence.stageApply.current(sequence) {
			return
		}
		if err != nil {
			b.log.Warn("browser stage zoom observation unavailable", "effect", "page_zoom_may_be_out_of_step_with_the_shell", "module", string(seam.ModuleBrowser), "cause", err, "retry", "current_shell_remeasure")
			return
		}
		if ev.Visible && (ev.ProjectionEpoch != strconv.FormatUint(epoch, 10) || ev.ProjectionZoom != zoom) {
			_ = host.host.RequestStageRemeasureContext(ctx)
			b.log.Debug("browser geometry awaiting current shell measurement", "module", "browser", "cause", "projection_observation_changed", "epoch", epoch)
			return
		}
	} else if ev.Visible {
		return // Host startup asks for current shell geometry.
	}
	scale := browserStageScale(ev.DPR, zoom)
	left, top := nativeStagePixel(ev.X*scale), nativeStagePixel(ev.Y*scale)
	width, height := nativeStagePixel(ev.W*scale), nativeStagePixel(ev.H*scale)
	if runtime.GOOS == "darwin" {
		width, height = nativeStagePixel((ev.X+ev.W)*scale)-left, nativeStagePixel((ev.Y+ev.H)*scale)-top
	}
	rect := cef.Rect{X: int32(left), Y: int32(top), W: int32(width), H: int32(height)}
	holes := stageOcclusions(ev, rect, zoom)
	if !b.persistence.stageApply.current(sequence) {
		return
	}
	b.persistence.stageApply.mu.Lock()
	if b.persistence.stageApply.sequence != sequence {
		b.persistence.stageApply.mu.Unlock()
		return
	}
	b.mu.Lock()
	if admit() != nil {
		b.mu.Unlock()
		b.persistence.stageApply.mu.Unlock()
		return
	}
	b.stageRect, b.stageZoom = rect, zoom
	b.stageOcclusions = cloneStageOcclusions(holes)
	b.mu.Unlock()
	b.persistence.stageApply.mu.Unlock()
	if host == nil || handle == 0 {
		b.mu.Lock()
		if rect.W > 0 && rect.H > 0 {
			b.rendererRect, b.rendererRectSource = rect, "stage"
		}
		b.mu.Unlock()
		return
	}
	renderer, source, resolveErr := b.resolveRendererRect(ctx, host.host, rect)
	if !b.persistence.stageApply.current(sequence) {
		return
	}
	if resolveErr != nil {
		b.log.Warn("browser renderer viewport unavailable", "effect", "page_view_not_placed", "module", "browser", "handle", handle, "cause", resolveErr)
		_, hideErr := host.host.ShowBrowser(ctx, key, false, activeGuard).Wait(context.Background())
		b.mu.Lock()
		if hideErr == nil {
			b.surfaceVisible = false
		}
		b.mu.Unlock()
		return
	}
	geometryGuard := func() error {
		if err := activeGuard(); err != nil {
			return err
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.stageRect != rect || b.stageVisible != ev.Visible || b.stageZoom != zoom || !sameBrowserOcclusions(b.stageOcclusions, holes) {
			return errors.New("browser stage geometry superseded")
		}
		return b.secureHiddenLocked(handle, key)
	}
	_, err := host.host.ApplyBrowserPresentation(ctx, key, rect, renderer, holes, zoom, ev.Visible, geometryGuard).Wait(context.Background())
	if !b.persistence.stageApply.current(sequence) {
		return
	}
	var presentationErr error
	var pending *cef.PresentationError
	if errors.As(err, &pending) && pending.Secondary {
		presentationErr, err = pending.Cause, nil
	}
	if err != nil && b.stageEffectReplaced("presentation", handle, tabID, cause, err) {
		b.mu.Lock()
		now := b.tabs[b.activeHandle]
		chosen := b.adapter == host && now != nil && (now.Handle != handle || now.Key != key)
		b.mu.Unlock()
		if chosen { // another tab was chosen meanwhile: this place is its place
			b.applyStageRect(ctx, ev, sequence, admit)
		}
		return
	}
	if err != nil {
		b.log.Warn("browser stage apply failed", "effect", "page_view_not_updated_remeasure_requested", "module", string(seam.ModuleBrowser), "handle", handle, "tab_id", tabID, "cause", err)
		_ = host.host.RequestStageRemeasureContext(ctx)
		return
	}
	if presentationErr != nil {
		b.log.Warn("browser stage presentation pending", "effect", "tab_not_yet_shown_retrying", "module", string(seam.ModuleBrowser), "handle", handle, "tab_id", tabID, "cause", presentationErr, "retry", "automatic")
	}
	effectiveVisible := ev.Visible
	if runtime.GOOS != "darwin" {
		effectiveVisible = ev.Visible && presentationErr == nil
	}
	if previousVisible && !effectiveVisible && !b.sessionSaveFenced() {
		if shellHandle, ok := b.sh.CEFShellHandle(); ok {
			_ = host.host.FocusContext(cef.WithAdditionalInputGuard(ctx, activeGuard), shellHandle)
		}
	}
	readback := b.logNativeVisibility(context.Background(), handle, tabID, "stage.rect", cause, effectiveVisible)
	b.logNativeOcclusion(handle, tabID, "stage.rect", len(holes), presentationErr, readback)
	b.rememberRendererRect(renderer, source)
	b.logRendererRect(ctx, handle, "stage.rect", source, rect, renderer, ev.Visible)
	b.mu.Lock()
	shouldReplay := effectiveVisible && !b.surfaceVisible
	b.surfaceVisible = effectiveVisible
	b.mu.Unlock()
	if shouldReplay {
		b.postState()
	}
}
