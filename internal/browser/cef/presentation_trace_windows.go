package cef

/*
#include "shim_presentation_trace.h"
#include "shim_hidden_capture.h"
*/
import "C"

import (
	"image"
	"log/slog"
	"slices"
	"strings"
	"time"
)

const presentationInterval = 250 * time.Millisecond

// Owned by the CEF UI thread, including native callbacks. The pump flushes
// the latest request after CEF has settled the current batch of callbacks.
type presentationTrace struct {
	active  Handle
	intent  presentationRequest
	pending map[Handle]presentationRequest
	pages   map[Handle]*presentationPage
	repairs chan repairRemeasureResult
}

type presentationRequest struct {
	pane, renderer Rect
	visible        bool
	source         string
}

type presentationPage struct {
	last                            time.Time
	reasons                         []string
	clickWarned                     bool
	clickPoint                      image.Point
	snapshotFailures, clickFailures []presentationWin32Failure
	nativeFailures                  map[string]uint32
	cleanHWND                       uintptr
	cleanPageRect                   *image.Rectangle
	cleanSeen                       bool
	episode                         presentationRepairEpisode
}

func (s *presentationTrace) page(handle Handle) *presentationPage {
	if s.pages == nil {
		s.pages = make(map[Handle]*presentationPage)
	}
	page := s.pages[handle]
	if page == nil {
		page = &presentationPage{}
		s.pages[handle] = page
	}
	return page
}

func (h *Host) noteBrowserPane(handle Handle, pane, renderer Rect, visible bool) {
	s := &h.pump.presentation
	source := "pane_apply"
	if s.active != handle {
		source = "tab_activation"
	}
	s.active = handle
	s.intent = presentationRequest{pane: pane, renderer: renderer, visible: visible}
	s.request(source)
}

func (h *Host) noteBrowserPaneHidden(handle Handle) {
	s := &h.pump.presentation
	h.noteBrowserPane(handle, s.intent.pane, s.intent.renderer, false)
}

func (s *presentationTrace) request(source string) {
	if s.active == 0 {
		return
	}
	if s.pending == nil {
		s.pending = make(map[Handle]presentationRequest)
	}
	request := s.intent
	request.source = source
	s.pending[s.active] = request
}

//export goCefPresentationEvent
func goCefPresentationEvent(event, nativeHandle C.int) {
	h := getActiveHost()
	if h == nil {
		return
	}
	s := &h.pump.presentation
	handle := Handle(nativeHandle)
	switch event {
	case C.SHIM_PRESENTATION_PAGE_CLOSED:
		delete(s.pages, handle)
		delete(s.pending, handle)
		if s.active == handle {
			s.active = 0
		}
	case C.SHIM_PRESENTATION_NAVIGATION_COMMIT:
		if handle == s.active {
			s.request("navigation_commit")
		}
	case C.SHIM_PRESENTATION_WINDOW_ACTIVATED:
		s.request("window_activation")
	case C.SHIM_PRESENTATION_POPUP_CLOSED:
		s.request("popup_close")
	}
}

func (s *presentationTrace) flush(log *slog.Logger) {
	for handle, request := range s.pending {
		page := s.page(handle)
		// A page lent to a screenshot is not where the shell put it; look when it is back.
		if time.Since(page.last) < presentationInterval || C.shim_hidden_capture_active(C.int(handle)) != 0 {
			continue
		}
		delete(s.pending, handle)
		s.snapshot(log, handle, request, page)
		page.last = time.Now()
	}
	s.repairTick(log)
}

func (s *presentationTrace) snapshot(log *slog.Logger, handle Handle, request presentationRequest, pageState *presentationPage) {
	var raw C.shim_presentation_snapshot_t
	C.shim_read_presentation(C.int(handle), &raw)
	page, shell, renderer := observedWindow(raw.page), observedWindow(raw.shell), observedWindow(raw.shell_renderer)
	pane := paneRect(request.pane)
	var chrome image.Rectangle
	if !pane.Empty() && shell.Client != nil && pane.Min.Y > shell.Client.Min.Y+paneTolerance {
		// The DOM feed supplies the content origin below the chrome. Native
		// HWND state cannot distinguish the individual shell controls above it.
		chrome = *shell.Client
		chrome.Max.Y = min(chrome.Max.Y, pane.Min.Y-paneTolerance)
	}
	reasons, effects := presentationMismatch(pane, chrome, request.visible, page, shell, renderer)
	mismatch := len(reasons) != 0
	failures := win32Failures(raw.failures)
	logPresentationProbeFailure(log, handle, "snapshot", &pageState.snapshotFailures, failures)
	level := slog.LevelDebug
	if mismatch && !slices.Equal(pageState.reasons, reasons) {
		level = slog.LevelWarn
	}
	if len(failures) == 0 {
		if !mismatch && len(pageState.reasons) != 0 {
			pageState.clickWarned = false
		}
		pageState.reasons = reasons
	} else if mismatch {
		pageState.reasons = reasons
	}
	extra := s.observePresentation(log, handle, request, pane, page, pageState, reasons, mismatch, len(failures) == 0)
	args := []any{"module", moduleBrowser, "receipt", true,
		"handle", handle, "source", request.source, "active_at_sample", handle == s.active,
		"requested_pane_rect", pane, "requested_renderer_rect", paneRect(request.renderer), "pane_visible", request.visible, "shell_chrome_band", chrome, "page", page, "shell", shell, "shell_renderer", renderer,
		"previous_sibling", windowIdentity(raw.previous), "next_sibling", windowIdentity(raw.next),
		"mismatch", mismatch, "reasons", reasons, "effect", strings.Join(slices.Compact(effects), ", "), "win32_failures", failures}
	log.Log(nil, level, "browser presentation snapshot", append(args, extra...)...)
}

type presentationHit struct {
	Window     presentationIdentity `json:"window"`
	Root       presentationIdentity `json:"root"`
	Role       string               `json:"role"`
	PageHandle Handle               `json:"page_handle,omitempty"`
}

func clickHit(raw C.shim_presentation_hit_t) presentationHit {
	role := "other"
	switch raw.role {
	case C.SHIM_HIT_SHELL:
		role = "shell"
	case C.SHIM_HIT_PAGE:
		role = "page"
	}
	return presentationHit{Window: windowIdentity(raw.window), Root: windowIdentity(raw.root),
		Role: role, PageHandle: Handle(raw.page_handle)}
}

//export goCefPresentationClick
func goCefPresentationClick(recipient C.uintptr_t, x, y C.long, message C.uint) {
	h := getActiveHost()
	if h == nil || h.pump.presentation.active == 0 {
		return
	}
	s := &h.pump.presentation
	active := s.page(s.active)
	point := C.POINT{x: x, y: y}
	var errors C.shim_presentation_failures_t
	if C.shim_presentation_client_point(&point, &errors) == 0 {
		failures := win32Failures(errors)
		logPresentationProbeFailure(h.log, s.active, "click_point", &active.clickFailures, failures)
		h.log.Debug("browser click pane point unavailable", "module", moduleBrowser, "receipt", true,
			"handle", s.active, "screen_point", image.Pt(int(x), int(y)), "win32_failures", failures)
		return
	}
	clientPoint := image.Pt(int(point.x), int(point.y))
	pane := paneRect(s.intent.pane)
	if !outsideBrowserPane(clientPoint, pane, s.intent.visible) {
		return
	}
	var raw C.shim_presentation_click_t
	C.shim_read_presentation_click(recipient, C.POINT{x: x, y: y}, &raw)
	failures := win32Failures(raw.failures)
	logPresentationProbeFailure(h.log, s.active, "click_hit_test", &active.clickFailures, failures)
	receiver, hit := clickHit(raw.receiver), clickHit(raw.point_hit)
	level, effect := slog.LevelDebug, ""
	if receiver.PageHandle != 0 {
		effect = "shell_controls_may_be_unreachable"
		page := s.page(receiver.PageHandle)
		if !page.clickWarned {
			page.clickWarned, page.clickPoint = true, clientPoint
			level = slog.LevelWarn
		}
	} else if receiver.Role == "shell" && hit.Role == "shell" {
		// Re-arm a click-only episode when the same point reaches the shell.
		if len(active.reasons) == 0 && active.clickPoint == clientPoint {
			active.clickWarned = false
		}
	}
	h.log.Log(nil, level, "browser click outside pane", "module", moduleBrowser, "receipt", true,
		"handle", s.active, "message", uint32(message), "screen_point", image.Pt(int(x), int(y)),
		"shell_client_point", clientPoint, "requested_pane_rect", pane, "pane_visible", s.intent.visible,
		"receiver", receiver, "point_hit", hit, "effect", effect, "win32_failures", failures)
}
