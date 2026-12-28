//go:build windows || darwin || linux

package cef

import (
	"context"
	"errors"
)

// PresentationError is a settled apply failure. Reapplying the same desired
// geometry/visibility to the same exact key is idempotent; an unsettled ticket
// must still be observed, never replayed. Secondary preserves legacy diagnostics.
type PresentationError struct {
	Cause     error
	Secondary bool
}

func (e *PresentationError) Error() string { return e.Cause.Error() }
func (e *PresentationError) Unwrap() error { return e.Cause }

// BrowserPlace is where a page stands in the window and how it is shown there.
type BrowserPlace struct {
	Pane, Rect Rect
	Holes      []OcclusionRect
	Zoom       float64
	Visible    bool
}

// ApplyBrowserPresentation places the page as asked now.
func (h *Host) ApplyBrowserPresentation(ctx context.Context, key BrowserKey, pane, rect Rect, holes []OcclusionRect, zoom float64, visible bool, guards ...func() error) *DispatchTicket {
	place := BrowserPlace{Pane: pane, Rect: rect, Holes: append([]OcclusionRect(nil), holes...), Zoom: zoom, Visible: visible}
	return h.PlaceBrowser(ctx, key, func() BrowserPlace { return place }, guards...)
}

// PlaceBrowser places the page where current says at the moment it is placed.
// current runs on the CEF thread and must not wait for it.
func (h *Host) PlaceBrowser(ctx context.Context, key BrowserKey, current func() BrowserPlace, guards ...func() error) *DispatchTicket {
	admission, guard := h.presentationDispatch(ctx, key, guards...)
	return h.Dispatch(ctx, admission, guard, func() error {
		p := current()
		nativeRect, err := h.prepareBrowserPane(key.handle, p.Pane, p.Rect, p.Visible)
		if err != nil {
			return &PresentationError{Cause: err}
		}
		primary, secondary := h.applyPresentationNative(key.handle, nativeRect, p.Holes, p.Zoom, p.Visible)
		if primary != nil {
			return &PresentationError{Cause: primary}
		}
		if secondary != nil {
			return &PresentationError{Cause: secondary, Secondary: true}
		}
		return nil
	})
}
func (h *Host) ApplyPresentation(handle Handle, rect Rect, holes []OcclusionRect, zoom float64, visible bool) (error, error) {
	key, ok := h.BrowserKey(handle)
	if !ok {
		return ErrCloseTargetGone, nil
	}
	_, err := h.ApplyBrowserPresentation(context.Background(), key, rect, rect, holes, zoom, visible).Wait(context.Background())
	var presentation *PresentationError
	if errors.As(err, &presentation) && presentation.Secondary {
		return nil, presentation.Cause
	}
	return err, nil
}
