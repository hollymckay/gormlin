//go:build windows || darwin || linux

package cef

/*
#include "shim.h"
*/
import "C"

import "log/slog"

// moduleBrowser is the --debug=browser module name this package logs under
// (`gormlin --debug=browser,bridge`). The join registers
// "browser" in internal/seam/modules.go; the literal here avoids importing
// seam from a leaf package.
const moduleBrowser = "browser"

// EventKind identifies the shape of an Event.
//
// The numeric values are the shim.h SHIM_EV_* codes verbatim (TITLE=1, CONSOLE=2,
// ADDRESS=3, CREATED=4, BEFORECLOSE=5, LOADEND=6, LOADERROR=7, LOADING_STATE=9):
// the shim's wire is the authority. 0 is never a valid kind.
type EventKind int

const EventFullscreen EventKind = 64

const (
	EventTitle            EventKind = 1
	EventConsole          EventKind = 2
	EventAddress          EventKind = 3
	EventCreated          EventKind = 4
	EventBeforeClose      EventKind = 5
	EventLoadEnd          EventKind = 6
	EventLoadError        EventKind = 7
	EventLoadStart        EventKind = 8
	EventLoadingState     EventKind = 9
	EventNativeNavigation EventKind = 10
	EventKeyboard         EventKind = 11
	// EventFavicon is SHIM_EV_FAVICON: the page's first icon URL, empty when
	// the page has none.
	EventFavicon EventKind = 24
	// EventRenderGone is SHIM_EV_RENDERGONE: this browser's renderer process
	// terminated (crash, kill, OOM). The handle stays valid and recovers on a
	// reload/navigate; see crash.go for the typed refusal in between.
	EventRenderGone              EventKind = 12
	EventShellFocusRequested     EventKind = 13
	EventOpenLinkTab             EventKind = 14
	EventDownload                EventKind = 15
	EventContextCopyImage        EventKind = 16
	EventContextSaveImage        EventKind = 17
	EventContextCopyImageAddress EventKind = 18
	EventContextCopyLinkAddress  EventKind = 19
	EventContextClipboardResult  EventKind = 20
)

// Events of a web_fetch windowless browser (fetch_browser.go). They are
// delivered to that session only and never reach Host.Events().
const (
	EventFetchLoadEnd    EventKind = 30
	EventFetchLoadError  EventKind = 31
	EventFetchDownload   EventKind = 32
	EventFetchPopup      EventKind = 33
	EventFetchRenderGone EventKind = 34
	EventFetchClosed     EventKind = 35
)

func (k EventKind) String() string {
	switch k {
	case EventFullscreen:
		return "fullscreen"
	case EventTitle:
		return "title"
	case EventFavicon:
		return "favicon"
	case EventAddress:
		return "address"
	case EventConsole:
		return "console"
	case EventCreated:
		return "created"
	case EventBeforeClose:
		return "before_close"
	case EventLoadEnd:
		return "load_end"
	case EventLoadError:
		return "load_error"
	case EventLoadStart:
		return "load_start"
	case EventLoadingState:
		return "loading_state"
	case EventNativeNavigation:
		return "native_navigation"
	case EventKeyboard:
		return "keyboard"
	case EventRenderGone:
		return "render_gone"
	case EventShellFocusRequested:
		return "shell_focus_requested"
	case EventOpenLinkTab:
		return "open_link_tab"
	case EventDownload:
		return "download"
	case EventFindResult:
		return "find_result"
	case EventContextCopyImage:
		return "context_copy_image"
	case EventContextSaveImage:
		return "context_save_image"
	case EventContextCopyImageAddress:
		return "context_copy_image_address"
	case EventContextCopyLinkAddress:
		return "context_copy_link_address"
	case EventContextClipboardResult:
		return "context_clipboard_result"
	case EventShellContextMenuCommand:
		return "shell_context_menu_command"
	case EventShellContextMenuNotice:
		return "shell_context_menu_notice"
	case EventPagePermission:
		return "page_permission"
	case EventPagePermissionWithdrawn:
		return "page_permission_withdrawn"
	case EventJSDialog:
		return "js_dialog"
	case EventJSDialogReset:
		return "js_dialog_reset"
	case EventPageActivated:
		return "page_activated"
	case EventKeyboardReturn:
		return "keyboard_return"
	case EventSecureRefusal:
		return "secure_refusal"
	case EventDownloadRefused:
		return "download_refused"
	case EventDownloadPopup:
		return "download_popup"
	default:
		if name, ok := kindNamedElsewhere(k); ok {
			return name
		}
		return rawCode("event_kind", int(k))
	}
}

// Event is one typed event decoded from the shim's goCefEvent callback.
// Exactly one of the payload fields is populated, per Kind; the others are
// the zero value.
type Event struct {
	Fullscreen          bool
	Key                 BrowserKey // Exact native incarnation, captured before close removes projections.
	Handle              Handle
	Kind                EventKind
	Title               string
	Address             string
	PostReached         bool // EventAddress: reached with post data, so a GET would not reproduce it
	FaviconURL          string
	FaviconUnreadable   bool // the shim could not read CEF's icon list
	Console             ConsoleMessage
	LoadEnd             LoadEndInfo
	LoadError           LoadErrorInfo
	LoadingState        LoadingStateInfo
	NativeBrowserID     int64
	Native              *NativeNavigationObservation
	Keyboard            KeyboardShortcutInfo
	RenderGone          RenderGoneInfo
	LinkURL             string
	LinkReferrer        int  // what NavigateLink takes, 0: no referrer goes with it
	LinkBackground      bool // a click with Ctrl, Cmd or the middle button: the page the link is on stays
	ContextKind         int
	ContextTarget       string
	ContextFrameID      int64
	ClipboardResult     ContextMenuClipboardResult
	ContextMenuIndex    int
	ContextMenuCause    string
	Download            DownloadInfo
	DownloadRefusalCode string
	DownloadPopup       PagePopup
	FetchAux            int // HTTP status, net error code or termination status
	Find                FindInfo
	Popup               PopupInfo
	PagePermission      PagePermissionRequest
	JSDialog            JSDialogRequest
	PageActivation      string // EventPageActivated: pointer_down or focus
	KeyboardReturn      string // EventKeyboardReturn: the Keyboard* decision
	KeyboardReturnAux   int64  // EventKeyboardReturn: the native decision value
	SecureRefusal       SecureRefusal
	AppLink             AppLinkRequest
}

// consoleSep matches shim_handlers.c's packing of source+message into
// goCefEvent's single str parameter (see ConsoleMessage's doc comment).
const consoleSep = '|'

// decodeEvent turns the raw goCefEvent parameters into a typed Event. It
// never panics on a malformed console payload -- a missing separator just
// puts the whole string in Message with an empty Source, which is a lossy
// but safe decode rather than a crash on engine input.
func decodeEvent(handle Handle, kind int, str string, aux int64) Event {
	ev := Event{Handle: handle, Kind: EventKind(kind)}
	switch ev.Kind {
	case EventFullscreen:
		ev.Fullscreen = aux != 0
	case EventTitle:
		ev.Title = str
	case EventFavicon:
		ev.FaviconURL, ev.FaviconUnreadable = str, aux == 1
	case EventAddress:
		ev.Address, ev.PostReached = str, aux == 1
	case EventConsole:
		source, message := "", str
		for i, r := range str {
			if r == consoleSep {
				source, message = str[:i], str[i+1:]
				break
			}
		}
		ev.Console = ConsoleMessage{Source: source, Line: aux, Message: message}
	case EventLoadEnd:
		ev.LoadEnd = LoadEndInfo{Status: aux}
	case EventLoadError:
		ev.LoadError = LoadErrorInfo{Code: aux, URL: str}
	case EventLoadStart:
		// No payload.
	case EventLoadingState:
		ev.LoadingState = LoadingStateInfo{
			Loading:      aux&1 != 0,
			CanGoBack:    aux&2 != 0,
			CanGoForward: aux&4 != 0,
		}
	case EventCreated, EventBeforeClose:
		if ev.Kind == EventCreated {
			ev.NativeBrowserID = aux
		}
	case EventFetchLoadEnd, EventFetchLoadError, EventFetchRenderGone:
		ev.FetchAux = int(aux)
	case EventNativeNavigation:
	case EventPopupRequested, EventPopupOpened, EventPopupClosed, EventPopupRefused,
		EventPopupAborted, EventPopupAddress, EventPopupTitle:
		ev.Popup = decodePopupEvent(ev.Kind, str, aux)
	case EventKeyboard:
		ev.Keyboard = KeyboardShortcutInfo{WindowsKeyCode: aux & 0xffff, Modifiers: (aux >> 16) & 0xffff, Source: str}
	case EventRenderGone:
		ev.RenderGone = decodeRenderGone(str, aux)
	case EventOpenLinkTab:
		ev.LinkURL, ev.LinkBackground, ev.LinkReferrer = str, aux&1 != 0, int(aux>>1)
	case EventPageActivated:
		ev.PageActivation = pageActivationCause(aux)
	case EventKeyboardReturn:
		ev.KeyboardReturn = keyboardReturnDecision(aux)
		ev.KeyboardReturnAux = aux
	case EventContextCopyImage:
		ev.ContextKind, ev.ContextTarget = int(aux), str
	case EventContextSaveImage:
		ev.ContextKind, ev.ContextTarget = int(aux), str
	case EventContextCopyImageAddress:
		ev.ContextKind, ev.ContextTarget = int(aux), str
	case EventContextCopyLinkAddress:
		ev.ContextKind, ev.ContextTarget = int(aux), str
	}
	return ev
}

// The process-wide Host that goCefEvent dispatches into lives in active_host.go.

// goCefEvent matches shim_internal.h's extern declaration EXACTLY:
// (int handle, int kind, const unsigned short* str, int len, int aux).
// The stand-in ABI used char*/long long; a mismatched aux width would read
// garbage in the upper 32 bits on the Win64 ABI, so the signature below is
// load-bearing, not cosmetic.
//
//export goCefEvent
func goCefEvent(handle C.int, kind C.int, str *C.ushort, length C.int, aux C.int) {
	h := getActiveHost()
	if h == nil {
		// No host to deliver to (e.g. a straggling callback after
		// Shutdown cleared activeHost). Drop with a log line rather than
		// panicking on the arbitrary C thread this may run on.
		slog.Warn("cef.event.no_active_host", "cause", "no_active_host", "effect", "native_event_dropped_after_host_shutdown", "module", moduleBrowser)
		return
	}
	ev := decodeEvent(Handle(handle), int(kind), decodeUTF16(str, length), int64(aux))
	capturePopupIdentity(&ev)
	// The incarnation key is captured before dispatch for the kinds whose
	// commit/retire decisions compare it against browserTabState.key: close
	// events for projection removal, address/load_error for the deferred
	// replay retire check. Later lookups may race a rebind.
	switch ev.Kind {
	case EventCreated, EventBeforeClose, EventAddress, EventLoadError:
		ev.Key, _ = h.BrowserKey(ev.Handle)
	}
	h.dispatchEvent(ev)
}

// Browser control: CreateBrowser/SetBounds/Show/Close/Shutdown live in pump.go;
// Navigate, Eval and Focus in page_commands.go; injected mouse and keyboard
// commands in input_events.go.
