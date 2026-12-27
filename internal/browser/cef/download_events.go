//go:build windows || darwin || linux

package cef

/*
#include "shim.h"
#include "shim_download.h"
*/
import "C"

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"unicode/utf16"
	"unsafe"
)

// EventDownloadRefused is a policy notice, not a Downloads row. A row would
// retain a private filename and has no identity when CEF never started an item.
const EventDownloadRefused EventKind = 73

// ErrPrivateDownloadRefused lets the Go destination backstop refuse without
// leaking the suggested filename into the Downloads list.
var ErrPrivateDownloadRefused = errors.New("private download refused")

func notifyDownloadRefusal(handle Handle, stage, code, cause, message string) {
	h := getActiveHost()
	level := slog.LevelInfo
	if cause == "download_tracking_unavailable" {
		level = slog.LevelError
	}
	if h == nil {
		slog.Log(context.Background(), level, "browser.download.refused", "module", moduleBrowser, "receipt", true,
			"handle", handle, "stage", stage, "code", code, "cause", cause,
			"notice_delivery", "no_active_host")
		return
	}
	h.log.Log(context.Background(), level, "browser.download.refused", "module", moduleBrowser, "receipt", true,
		"handle", handle, "stage", stage, "code", code, "cause", cause)
	h.dispatchEvent(Event{Handle: handle, Kind: EventDownloadRefused,
		DownloadRefusalCode: code, Download: DownloadInfo{Failure: message}})
}

func notifyPrivateDownloadRefusal(handle Handle, stage string) {
	notifyDownloadRefusal(handle, stage, "ERR-BROWSER-PRIVATE-DOWNLOAD", "private_tab",
		"Downloads are off in Private tabs.")
}

//export goCefDownloadRefused
func goCefDownloadRefused(handle C.int, stage C.int, refusal C.int) {
	where := map[C.int]string{
		C.SHIM_DOWNLOAD_CAN: "can_download", C.SHIM_DOWNLOAD_BEFORE: "before_download",
		C.SHIM_DOWNLOAD_UPDATE: "download_updated", C.SHIM_DOWNLOAD_MENU: "context_menu",
		C.SHIM_DOWNLOAD_ATTACHMENT: "owned_attachment", C.SHIM_DOWNLOAD_SAVE_PAGE: "save_page",
	}[stage]
	switch refusal {
	case C.SHIM_DOWNLOAD_PRIVATE:
		notifyPrivateDownloadRefusal(Handle(handle), where)
	case C.SHIM_DOWNLOAD_CONTEXT_UNTRACKED:
		notifyDownloadRefusal(Handle(handle), where, "ERR-BROWSER-DOWNLOAD-TRACKING",
			"download_tracking_unavailable", "The download could not start. Try again.")
	default:
		notifyDownloadRefusal(Handle(handle), where, "ERR-BROWSER-DOWNLOAD-CONTEXT",
			"download_context_unconfirmed", "The download was blocked because the browser could not confirm its tab’s mode.")
	}
}

// DownloadInfo carries one download's progress. Name is the suggested file
// name; Path is the saved location once the operator has chosen one. The
// source URL is never carried. Cancellable is true while the shim holds a
// cancel callback for this download.
type DownloadInfo struct {
	ID              uint32
	ReceivedBytes   int64
	TotalBytes      int64
	State           string
	InterruptReason int
	Cancellable     bool
	Paused          bool
	Name            string
	Path            string
	// Failure says why a download was refused before any byte was saved
	// (State "failed"): its folder is missing, not a folder, or not writable.
	Failure string
}

// Download operations the shim runs on a tracked download's callback.
const (
	downloadOpCancel = iota
	downloadOpPause
	downloadOpResume
)

func (h *Host) controlDownload(id uint32, op int, verb string) error {
	return h.Do(func() error {
		if C.shim_download_control(C.uint(id), C.int(op)) == 0 {
			return errors.New("cef: download cannot be " + verb + " (finished, or not tracked)")
		}
		return nil
	})
}

// CancelDownload asks CEF to cancel an in-progress download by id. The shim
// table is touched only on the CEF thread, so the call runs through Do.
func (h *Host) CancelDownload(id uint32) error {
	return h.controlDownload(id, downloadOpCancel, "cancelled")
}

// PauseDownload asks CEF to pause an in-progress download by id.
func (h *Host) PauseDownload(id uint32) error {
	return h.controlDownload(id, downloadOpPause, "paused")
}

// ResumeDownload asks CEF to resume a paused download by id.
func (h *Host) ResumeDownload(id uint32) error {
	return h.controlDownload(id, downloadOpResume, "resumed")
}

func downloadState(state int64) string {
	switch state {
	case 0:
		return "awaiting_save_as"
	case 1:
		return "in_progress"
	case 2:
		return "complete"
	case 3:
		return "cancelled"
	case 4:
		return "interrupted"
	case downloadStateFailed:
		return "failed"
	default:
		return rawCode("download_state", int(state))
	}
}

//export goCefDownloadEvent
func goCefDownloadEvent(handle C.int, downloadID C.uint, received C.longlong,
	total C.longlong, state C.int, interruptReason C.int, cancellable C.int, paused C.int,
	name *C.ushort, nameLen C.int, path *C.ushort, pathLen C.int) {
	if handle <= 0 {
		return
	}
	h := getActiveHost()
	if h == nil {
		slog.Warn("cef.download.no_active_host", "cause", "no_active_host", "effect", "native_event_dropped_after_host_shutdown", "module", moduleBrowser)
		return
	}
	h.dispatchEvent(Event{Handle: Handle(handle), Kind: EventDownload,
		Download: DownloadInfo{ID: uint32(downloadID), ReceivedBytes: int64(received),
			TotalBytes: int64(total), State: downloadState(int64(state)), InterruptReason: int(interruptReason),
			Cancellable: cancellable != 0, Paused: paused != 0, Name: decodeUTF16(name, nameLen), Path: decodeUTF16(path, pathLen)}})
}

// downloadStateFailed is Go-only: the shim never reports it. A download Go
// refused a save location for is reported once, from goCefDownloadTarget.
const downloadStateFailed = 5

// DownloadTarget names the file a download is saved to, given the tab and
// the name the site suggested. An error refuses the download; its text is
// shown on the download's row.
type DownloadTarget func(handle Handle, downloadID uint32, suggestedName string) (string, error)

var downloadTarget atomic.Pointer[DownloadTarget]

// SetDownloadTarget installs the authority that places downloads. Until one
// is installed, a download asks with CEF's Save As dialog.
func SetDownloadTarget(fn DownloadTarget) {
	if fn == nil {
		downloadTarget.Store(nil)
		return
	}
	downloadTarget.Store(&fn)
}

// goCefDownloadSaveAsDialog records that a Save image as... download opens the
// system dialog, and whether the dialog's start folder could be set (when not,
// it starts where Chromium last saved).
//
//export goCefDownloadSaveAsDialog
func goCefDownloadSaveAsDialog(handle C.int, downloadID C.uint, folderSet C.int) {
	level := slog.LevelInfo
	if folderSet == 0 {
		level = slog.LevelWarn
	}
	slog.Log(context.Background(), level, "cef.download.save_as_dialog", "module", moduleBrowser, "receipt", true,
		"handle", int(handle), "download_id", uint32(downloadID), "start_folder_set", folderSet != 0,
		"effect", "the system Save As dialog asks where to save")
}

//export goCefDownloadTarget
func goCefDownloadTarget(handle C.int, downloadID C.uint, name *C.ushort, nameLen C.int, out *C.ushort, outCap C.int) C.int {
	target := downloadTarget.Load()
	if target == nil || *target == nil {
		slog.Warn("cef.download.target_unset", "module", moduleBrowser, "handle", int(handle), "download_id", uint32(downloadID),
			"effect", "the Save As dialog asks where to save")
		return -1
	}
	suggested := decodeUTF16(name, nameLen)
	path, err := (*target)(Handle(handle), uint32(downloadID), suggested)
	if errors.Is(err, ErrPrivateDownloadRefused) {
		notifyPrivateDownloadRefusal(Handle(handle), "target_backstop")
		return 0
	}
	if err == nil {
		units := utf16.Encode([]rune(path))
		if len(units) == 0 || len(units) >= int(outCap) {
			err = errors.New("the save path is empty or longer than the browser accepts")
		} else {
			buf := unsafe.Slice((*uint16)(unsafe.Pointer(out)), int(outCap))
			copy(buf, units)
			buf[len(units)] = 0
			return C.int(len(units))
		}
	}
	h := getActiveHost()
	if h == nil {
		slog.Warn("cef.download.no_active_host", "cause", "no_active_host", "effect", "download refused without a row", "module", moduleBrowser)
		return 0
	}
	h.dispatchEvent(Event{Handle: Handle(handle), Kind: EventDownload,
		Download: DownloadInfo{ID: uint32(downloadID), TotalBytes: -1, State: downloadState(downloadStateFailed),
			Name: suggested, Failure: err.Error()}})
	return 0
}
