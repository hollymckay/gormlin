//go:build darwin && cgo

package capture

import "context"

// CaptureHidden reads the page's own window while it is ordered in outside
// every display.
func CaptureHidden(ctx context.Context, view, _ uintptr, ownerPID uint32, dispatch MainDispatch) (Result, error) {
	return CaptureWithDispatcher(ctx, view, ownerPID, dispatch)
}
