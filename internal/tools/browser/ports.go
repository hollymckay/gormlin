// Package browser is the browser tool family: the `browser` tool
// (navigate, read_page, click_selector, type_into_selector, screenshot, back,
// forward, reload) registered on the tools.Registry via RegisterRich.
//
// ports.go is the SEAM this family consumes. The browser engine, DOM and frame
// packages were built in parallel with this family, so the interfaces below
// are the contract wiring joins: BrowserHost against internal/browser/cef
// (Host{} with Navigate/Eval/Input methods/Capture/Events), DOM against
// internal/browser/dom (Snapshot/Text/ResolveTarget). Names and shapes mirror
// those two packages' own vocabulary so a concrete type wires to this
// interface with no adaptation layer.
package browser

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/browser/capture"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// FamilyModule is the slog module this family logs under (every
// action logs at module browser).
const FamilyModule = "browser"

// BrowserHost is the native browser engine port. Implemented by
// internal/browser/cef.Host. Every method takes ctx first so
// an action can abort promptly on cancellation (this family's Cancel
// contract); Navigate/back/forward/reload and the input methods are native
// CEF calls (input_path "host-injected"), Eval is JS
// measurement/read-only (shim_eval_js "never dispatches input").
type BrowserHost interface {
	// Navigate loads url in the one browser instance it manages (a
	// single Browser-tab child).
	Navigate(ctx context.Context, url string) error
	// Back, Forward, and Reload drive native browser-chrome navigation, the
	// same trust class as Navigate: no JS is evaluated to perform them.
	Back(ctx context.Context) error
	Forward(ctx context.Context) error
	Reload(ctx context.Context) error
	// Eval runs js in the page and returns its value-readback (or console
	// correlation) result. Read/measure only; never used to dispatch input
	// (input is native engine input only, never CDP or script).
	Eval(ctx context.Context, js string) (string, error)
	// MouseMove and MouseClick inject native, isTrusted mouse events at DIP
	// coordinates 1:1 (spike finding, cef_shim send_mouse_*). Neither moves
	// the real OS cursor -- that is the property this family's cursor_delta
	// measurement (actions.go) exists to witness.
	MouseMove(ctx context.Context, x, y float64) error
	MouseClick(ctx context.Context, x, y float64) error
	// MouseWheel uses native CEF content-motion deltas at a viewport DIP point.
	MouseWheel(ctx context.Context, x, y, dx, dy float64) error
	// Key injects one native key event (keydown+char+keyup, or Enter, per ev).
	Key(ctx context.Context, ev KeyEvent) error
	// Capture returns immutable native pixels and their acquisition provenance.
	// This is shell composition cropped to CEF, not an atomic DOM snapshot.
	Capture(ctx context.Context) (capture.Result, error)
	// Events is the one event stream for the single browser instance
	// (the minimum): TITLE/ADDRESS/CONSOLE/CREATED/BEFORECLOSE/LOADEND/
	// LOADERROR/RENDERGONE, decoded from the cef-shim's goCefEvent export.
	// A per-handle stream is a later concern once more than one browser
	// instance exists.
	Events() <-chan HostEvent
	// HWND is the native child window handle, for the join's SetBounds/show
	// wiring and for the native capture target. Not used by
	// this family's action handlers directly.
	HWND() uintptr
}

// HostEvent is one decoded event off BrowserHost.Events(). Kind is one of the
// HostEvent* constants below, mirroring the shim's export names
// verbatim so the join's decoder needs no translation table.
type HostEvent struct {
	Kind string
	Data string
}

const (
	HostEventTitle       = "TITLE"
	HostEventAddress     = "ADDRESS"
	HostEventCreated     = "CREATED"
	HostEventBeforeClose = "BEFORECLOSE"
	HostEventLoadEnd     = "LOADEND"
	HostEventLoadError   = "LOADERROR"
	HostEventLoadStart   = "LOADSTART"
	// HostEventRenderGone is the renderer-crash signal (CEF's
	// on_render_process_terminated), decoded alongside the events above.
	HostEventRenderGone = "RENDERGONE"
)

// KeyEvent is one injected key. Character carries the rune for a printable
// key; IsEnter selects the Enter/Return key instead (type_into_selector's
// submit). VirtualKey/NativeKeyCode/Modifiers are populated for a
// non-printable key; the known caveat (e.code arrives from the
// native scan code, not always) belongs to the host implementation, not here.
type KeyEvent struct {
	Character  rune
	IsEnter    bool
	VirtualKey int
	Modifiers  int
}

// DOM is the read/measure-only page-inspection port. Implemented by
// internal/browser/dom. No method here may dispatch an
// event or set a value -- that is the whole point of the trust contract
// this family enforces in actions.go: a hazard found here REFUSES the action,
// it never triggers a DOM-side fallback dispatch.
type DOM interface {
	// Snapshot returns the elements-format page structure (browser-dom's
	// SnapshotElement shape), already decoded from its console-marker
	// correlation channel.
	Snapshot(ctx context.Context) ([]SnapshotElement, error)
	// Text returns the page's elected readable-text root (browser-dom's
	// article/main/[role=main] scoring rule).
	Text(ctx context.Context) (string, error)
	// ResolveTarget measures selector's element and classifies any hazard.
	// It never clicks, types, or focuses; it is the input-target measurement
	// this family's click/type handlers gate on before any host-injected
	// event.
	ResolveTarget(ctx context.Context, selector string) (Target, error)
}

// SnapshotElement is the elements-format read_page shape (browser-dom's
// SnapshotElement shape).
// Defined here, not in the dom package, only because this family's read_page
// handler needs the shape to build its JSON result before browser-dom lands;
// the join keeps this definition (or an identical alias) so read_page's
// result shape does not change when the real DOM lands.
type SnapshotElement struct {
	Tag      string  `json:"tag"`
	Role     string  `json:"role,omitempty"`
	Text     string  `json:"text,omitempty"`
	Href     string  `json:"href,omitempty"`
	Selector string  `json:"selector"`
	X        float64 `json:"x"`
	Y        float64 `json:"y"`
	Width    float64 `json:"width"`
	Height   float64 `json:"height"`
	Visible  bool    `json:"visible"`
	// Value, ValueTruncated, ValueWithheld and Checked are a form control's
	// state as dom.SnapshotElement reads it; a secret field has no Value.
	Value          *string `json:"value,omitempty"`
	ValueTruncated bool    `json:"value_truncated,omitempty"`
	ValueWithheld  string  `json:"value_withheld,omitempty"`
	Checked        *bool   `json:"checked,omitempty"`
}

// Rect is a measured element rectangle in DIP (device-independent pixels),
// matching the coordinate space BrowserHost's mouse methods take.
type Rect struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

// Center returns the rectangle's midpoint, the click/focus point this
// family's host-injected input handlers target.
func (r Rect) Center() (x, y float64) {
	return r.X + r.Width/2, r.Y + r.Height/2
}

// Target is ResolveTarget's result: a measured rectangle plus a hazard
// classification. An empty Hazard means the target is clear to drive.
type Target struct {
	Rect       Rect                    `json:"rect"`
	Hazard     string                  `json:"hazard,omitempty"`
	Reason     string                  `json:"reason,omitempty"`
	Context    seam.BrowserReadContext `json:"context"`
	URL        string                  `json:"url"`
	Title      string                  `json:"title"`
	ObservedAt string                  `json:"observed_at"`
}

// The three hazard classes browser-dom's ResolveTarget names
// (dom_input_target.go hazard block): an overlay element covering the
// target's center per elementFromPoint mismatch, a target outside the
// viewport, and a disabled form control. Trust contract: any of these
// REFUSES the action; this family never downgrades to a DOM-dispatched click
// or keypress to route around a hazard.
const (
	HazardCovered     = "covered"
	HazardOffViewport = "off-viewport"
	HazardDisabled    = "disabled"
)

// cursorDelta is the OS cursor's displacement across one host-injected
// sequence, carried on every click_selector/type_into_selector result.
type cursorDelta struct {
	Measured bool `json:"measured"`
	DX       int  `json:"dx"`
	DY       int  `json:"dy"`
}

// measureCursorDelta runs inject (the host-injected sequence) and returns the
// cursor's displacement across it. A measurement failure is logged by the
// caller and marks the delta unmeasured rather than failing the action outright --
// the delta is a diagnostic witness, not a precondition for success.
func measureCursorDelta(inject func() error) (*cursorDelta, bool, error) {
	beforeX, beforeY, beforeErr := getCursorPos()
	injectErr := inject()
	afterX, afterY, afterErr := getCursorPos()
	if beforeErr != nil || afterErr != nil {
		return &cursorDelta{}, false, injectErr
	}
	return &cursorDelta{Measured: true, DX: afterX - beforeX, DY: afterY - beforeY}, true, injectErr
}
