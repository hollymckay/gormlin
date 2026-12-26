package main

// browserhost.go -- the adapter that implements the browser
// tool family's ports (internal/tools/browser ports.go BrowserHost + DOM)
// over the landed engine pieces: cef.Host (host-injected input, navigation,
// eval), the native renderer read bridge, and the
// browser-frame capture. Split from browserwiring.go for the 300-line house
// limit; wiring/fan-out lives there, per-call adaptation lives here.
//
import (
	"context"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/browser/capture"
	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	browsertools "github.com/jeffpierce/gormlin/internal/tools/browser"
)

// cefBrowserHost adapts one cef.Host+Handle pair to the family's
// BrowserHost port. events is owned and fed by browserwiring.go's fan-out.
type cefBrowserHost struct {
	host         *cef.Host
	handle       cef.Handle
	activeHandle func() cef.Handle
	events       chan browsertools.HostEvent
	// guard refuses a native read, capture or input on a secure tab's handle.
	guard            func(ctx context.Context, feature string, handle cef.Handle) error
	beginPrivateRead func(context.Context, string, cef.Handle) (func() error, error)
}

// secureGuard is nil-safe so state-only probes build an adapter without one.
func (a *cefBrowserHost) secureGuard(ctx context.Context, feature string, handle cef.Handle) error {
	if a.guard == nil {
		return nil
	}
	return a.guard(ctx, feature, handle)
}

func (a *cefBrowserHost) beginRead(ctx context.Context, feature string, handle cef.Handle) (func() error, error) {
	if err := a.secureGuard(ctx, feature, handle); err != nil {
		return nil, err
	}
	if a.beginPrivateRead == nil {
		return nil, nil
	}
	return a.beginPrivateRead(ctx, feature, handle)
}

func (a *cefBrowserHost) currentHandle(ctx context.Context) cef.Handle {
	if binding, ok := browserTargetFromContext(ctx); ok {
		return binding.handle
	}
	return a.currentHandleNow()
}

func (a *cefBrowserHost) currentHandleNow() cef.Handle {
	if a.activeHandle != nil {
		return a.activeHandle()
	}
	return a.handle
}

// drainEvents empties the buffered reaction-event channel. Called at the
// START of an action that later waits for the page's reaction: without it,
// a LOADEND buffered from an EARLIER load (observed live: about:blank's
// boot-time LOADEND) satisfies the new action's wait instantly and the
// action reports completion against the previous page.
func (a *cefBrowserHost) drainEvents() {
	for {
		select {
		case <-a.events:
		default:
			return
		}
	}
}

func (a *cefBrowserHost) Navigate(ctx context.Context, url string) error {
	return a.host.NavigateContext(ctx, a.currentHandle(ctx), url)
}

func (a *cefBrowserHost) Back(ctx context.Context) error {
	return a.host.BackContext(ctx, a.currentHandle(ctx))
}
func (a *cefBrowserHost) Forward(ctx context.Context) error {
	return a.host.ForwardContext(ctx, a.currentHandle(ctx))
}
func (a *cefBrowserHost) Reload(ctx context.Context) error {
	return a.host.ReloadContext(ctx, a.currentHandle(ctx))
}
func (a *cefBrowserHost) ReloadHard(ctx context.Context) error {
	return a.host.ReloadIgnoreCacheContext(ctx, a.currentHandle(ctx))
}
func (a *cefBrowserHost) Stop(ctx context.Context) error {
	return a.host.StopLoadContext(ctx, a.currentHandle(ctx))
}

func (a *cefBrowserHost) CanGoBack() (bool, error) { return a.host.CanGoBack(a.currentHandleNow()) }
func (a *cefBrowserHost) CanGoForward() (bool, error) {
	return a.host.CanGoForward(a.currentHandleNow())
}

func (a *cefBrowserHost) MouseMove(ctx context.Context, x, y float64) error {
	return a.host.MouseMoveContext(ctx, a.currentHandle(ctx), int32(x), int32(y), 0)
}

func (*cefBrowserHost) ConfirmsInputDelivery() bool { return true }

// MouseClick focuses the browser, then injects a native left down+up pair at
// (x, y). Focus first: CEF routes key events (the usual next step after a
// click, and the click's own page reaction) to the focused browser.
func (a *cefBrowserHost) MouseClick(ctx context.Context, x, y float64) error {
	a.drainEvents() // stale-reaction guard; see drainEvents
	if err := a.secureGuard(ctx, "browser.click", a.currentHandle(ctx)); err != nil {
		return err
	}
	return a.host.ClickContext(withTargetDispatch(ctx), a.currentHandle(ctx), int32(x), int32(y), 0, 1, 0)
}

// Capture reads the selected live browser without changing stage or focus.
func (a *cefBrowserHost) Capture(ctx context.Context) (capture.Result, error) {
	handle := a.currentHandle(ctx)
	check, err := a.beginRead(ctx, "browser.screenshot", handle)
	if err != nil {
		return capture.Result{}, err
	}
	result, err := a.host.CaptureRenderer(ctx, handle, check)
	if check != nil {
		if accessErr := check(); accessErr != nil {
			return capture.Result{}, accessErr
		}
	}
	if err != nil {
		return capture.Result{}, err
	}
	if a.currentHandle(ctx) != handle {
		return capture.Result{}, fmt.Errorf("browser: capture target retired or replaced")
	}
	return result, nil
}

func (a *cefBrowserHost) Events() <-chan browsertools.HostEvent { return a.events }

func (a *cefBrowserHost) HWND() uintptr {
	hwnd, err := a.host.WindowHandle(a.currentHandleNow())
	if err != nil {
		return 0
	}
	return hwnd
}
