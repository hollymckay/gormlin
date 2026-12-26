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
func (h *Host) ApplyBrowserPresentation(ctx context.Context, key BrowserKey, pane, rect Rect, holes []OcclusionRect, zoom float64, visible bool, guards ...func() error) *DispatchTicket {
	ownedHoles := append([]OcclusionRect(nil), holes...)
	admission, guard := h.presentationDispatch(ctx, key, guards...)
	return h.Dispatch(ctx, admission, guard, func() error {
		nativeRect, err := h.prepareBrowserPane(key.handle, pane, rect, visible)
		if err != nil {
			return &PresentationError{Cause: err}
		}
		primary, secondary := h.applyPresentationNative(key.handle, nativeRect, ownedHoles, zoom, visible)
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
