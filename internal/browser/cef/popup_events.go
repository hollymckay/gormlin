//go:build windows || darwin || linux

package cef

/*
#include "shim.h"
*/
import "C"

// Popup lifecycle events from shim_popup.c. Handle is the opener's tab handle
// (0 when the opener is not a Gormlin tab). Page popups are real windows that
// keep window.opener; Gormlin tracks them and closes them with the opener. A
// requested event with AsTab is a tab-disposition popup CEF creates at the stage.
const (
	EventPopupRequested EventKind = 40
	EventPopupOpened    EventKind = 41
	EventPopupClosed    EventKind = 42
	EventPopupRefused   EventKind = 43
	EventPopupAborted   EventKind = 44
	EventPopupAddress   EventKind = 45
	EventPopupTitle     EventKind = 46
	// EventPopupTabAdopted: Handle is the new tab's own handle, already live
	// with window.opener kept; Popup.OpenerHandle is the tab that opened it.
	EventPopupTabAdopted     EventKind = 49 // 47 and 48 are page permission events
	EventPrivatePopupOutcome EventKind = 72 // Go-only: blocked or refused before tab publication
)

// PopupInfo is the decoded payload of a popup event. URL is the raw page URL
// and must be redacted before logging. BrowserID is the popup's native browser
// id (0 for requested and aborted, which precede it).
type PopupInfo struct {
	BrowserID   int64
	PopupID     int64 // requested/aborted: the id CEF scopes to the opener
	URL         string
	Title       string
	UserGesture bool
	Disposition int
	// NoJavaScriptAccess is CEF's declared no_javascript_access; AsTab means
	// the popup is created as a Gormlin tab (route tab_adopted).
	NoJavaScriptAccess, AsTab bool
	// OpenerHandle and MatchedBy describe a tab adoption (EventPopupTabAdopted).
	OpenerHandle  Handle
	MatchedBy     string
	PrivateOpener bool
	OpenerKey     BrowserKey
	ElapsedMS     int64
	Cause         string
	// Context and Generation are captured from the adopted native owner before
	// publication. Empty Context means isolation could not be established.
	Context    BrowserContext
	Generation SecureGeneration
	// URLSource names where popup_opened's URL came from.
	URLSource string
	// Standalone: a link's own window (Shift+click), or one opened from it. It stays when the tab it came from closes.
	Standalone bool
	TrackedAt  int // refused: popups already tracked at the cap
	// WindowError is set on a refusal because Gormlin's popup window could
	// not be created: the Win32 error (refusals at the cap leave it -1).
	WindowError int64
	// CaptureWithheld is set on a refusal because a Secure popup's window could
	// not be kept out of screen capture: it was retired unshown.
	CaptureWithheld bool
}

// popupRefusedCaptureWithheld is SHIM_POPUP_REFUSED_CAPTURE_WITHHELD.
const popupRefusedCaptureWithheld = -1 << 31

// CEF window-open dispositions Gormlin routes on (cef_window_open_disposition_t).
const (
	DispositionNewForegroundTab = 3
	DispositionNewBackgroundTab = 4
	DispositionNewPopup         = 5
)

var popupURLSources = map[int64]string{0: "none", 1: "popup_request", 2: "opener_only_request", 3: "main_frame", 4: "link_window"}

// DispositionName names a CEF window-open disposition for receipts.
func DispositionName(d int) string {
	names := map[int]string{0: "unknown", 1: "current_tab", 2: "singleton_tab", 3: "new_foreground_tab",
		4: "new_background_tab", 5: "new_popup", 6: "new_window", 7: "save_to_disk", 8: "off_the_record",
		9: "ignore_action", 10: "switch_to_tab", 11: "new_picture_in_picture", 12: "new_split_view"}
	if name, ok := names[d]; ok {
		return name
	}
	return rawCode("disposition", d)
}

func decodePopupEvent(kind EventKind, str string, aux int64) PopupInfo {
	switch kind {
	case EventPopupRequested:
		return PopupInfo{PopupID: aux & 0xfffff, UserGesture: aux>>20&1 != 0,
			NoJavaScriptAccess: aux>>21&1 != 0, AsTab: aux>>22&1 != 0,
			Disposition: int(aux >> 23 & 0x3f), URL: str}
	case EventPopupOpened:
		return PopupInfo{BrowserID: aux & 0xffffff, URLSource: popupURLSources[aux>>24&7], Standalone: aux>>24&7 == 4, URL: str}
	case EventPopupRefused:
		if aux == popupRefusedCaptureWithheld {
			return PopupInfo{URL: str, TrackedAt: -1, WindowError: -1, CaptureWithheld: true}
		}
		if aux < 0 {
			return PopupInfo{URL: str, TrackedAt: -1, WindowError: -aux - 1}
		}
		return PopupInfo{URL: str, TrackedAt: int(aux), WindowError: -1}
	case EventPopupAborted:
		return PopupInfo{PopupID: aux}
	case EventPopupTitle:
		return PopupInfo{BrowserID: aux, Title: str}
	default:
		return PopupInfo{BrowserID: aux, URL: str}
	}
}

func isPopupKind(k EventKind) bool {
	return (k >= EventPopupRequested && k <= EventPopupTitle) || k == EventPopupTabAdopted || k == EventPrivatePopupOutcome
}

func popupKindName(k EventKind) string {
	switch k {
	case EventPopupRequested:
		return "popup_requested"
	case EventPopupOpened:
		return "popup_opened"
	case EventPopupClosed:
		return "popup_closed"
	case EventPopupRefused:
		return "popup_refused"
	case EventPopupAborted:
		return "popup_aborted"
	case EventPopupAddress:
		return "popup_address"
	case EventPopupTitle:
		return "popup_title"
	case EventPopupTabAdopted:
		return "popup_tab_adopted"
	case EventPrivatePopupOutcome:
		return "private_popup_outcome"
	}
	return ""
}

// ClosePagePopups closes the popups of a tab that stays open (final tab going
// Home) and returns the closes issued; each still arrives as EventPopupClosed.
func (h *Host) ClosePagePopups(handle Handle) (int, error) {
	var n int
	err := h.Do(func() error {
		n = int(C.shim_popup_close_for_opener(C.int(handle)))
		return nil
	})
	return n, err
}

// ClosePagePopup closes one popup window by its native browser id; false when
// it is not tracked or already closing. The close arrives as EventPopupClosed.
func (h *Host) ClosePagePopup(browserID int) (bool, error) {
	var issued bool
	err := h.Do(func() error {
		issued = C.shim_popup_close_one(C.int(browserID)) != 0
		return nil
	})
	return issued, err
}
