//go:build windows || darwin || linux

package cef

/*
#include "shim.h"
#include "shim_context_menu_api.h"
*/
import "C"

import (
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"strings"
)

const (
	contextClipboardImage = 1
	contextClipboardText  = 2
)

// ContextMenuClipboardResult is the receipt returned by the renderer for a
// right-click menu's single clipboard write.
type ContextMenuClipboardResult struct {
	RequestID string
	Action    string
	Outcome   string
	Cause     string
	PNGBytes  int
	Width     int
	Height    int
}

// ContextMenuClipboard begins the one clipboard write authorized by a
// right-click menu command. value is an image URL or clipboard text and is
// intentionally excluded from diagnostics.
func (h *Host) ContextMenuClipboard(handle Handle, frameID int64,
	requestID, action, value string) error {
	actionCode := contextClipboardAction(action)
	if actionCode == 0 {
		return fmt.Errorf("cef: unsupported context menu clipboard action")
	}
	id, data := utf16Units(requestID), utf16Units(value)
	cause := "host_command_refused"
	err := h.DoHandleMutation(handle, func() error {
		rc := C.shim_context_menu_clipboard(C.int(handle), C.longlong(frameID),
			u16ptr(id), C.int(len(id)), C.int(actionCode), u16ptr(data), C.int(len(data)))
		runtime.KeepAlive(id)
		runtime.KeepAlive(data)
		cause = clipboardRequestCause(int(rc))
		if rc != 0 {
			return fmt.Errorf("cef: context menu clipboard request refused (rc=%d)", int(rc))
		}
		return nil
	})
	decision := "queued"
	if err != nil {
		decision = "rejected"
	}
	h.log.Info("cef.context_menu.clipboard_requested", "module", moduleBrowser,
		"receipt", true, "operation_id", requestID, "handle", int(handle),
		"request_id", requestID, "action", action, "frame_id", frameID,
		"decision", decision, "cause", cause)
	return err
}

// ErrDownloadPolicyRefused is returned when the native browser already
// published a typed, operator-visible refusal for this save.
var ErrDownloadPolicyRefused = errors.New("download refused by browser policy")

// ContextMenuStartDownload uses CEF's user-initiated Save As path. The
// shim marks the URL so shim_download.c on_before_download continues this one
// download with show_dialog=1; every other download saves without a dialog.
func (h *Host) ContextMenuStartDownload(handle Handle, contextKind int,
	requestID, url string) error {
	units := utf16Units(url)
	cause := "host_command_refused"
	err := h.DoHandleMutation(handle, func() error {
		rc := C.shim_context_menu_start_download(C.int(handle), u16ptr(units),
			C.int(len(units)))
		runtime.KeepAlive(units)
		if rc == C.SHIM_CONTEXT_DOWNLOAD_POLICY_REFUSED {
			return ErrDownloadPolicyRefused
		}
		if rc != 0 {
			cause = "cef_start_download_refused"
			return fmt.Errorf("cef: context menu download refused (rc=%d)", int(rc))
		}
		cause = "cef_start_download_called"
		return nil
	})
	if errors.Is(err, ErrDownloadPolicyRefused) {
		return err // the native boundary owns the outcome and notice
	}
	decision := "requested"
	if err != nil {
		decision = "rejected"
	}
	h.log.Info("cef.context_menu.download_requested", "module", moduleBrowser,
		"receipt", true, "operation_id", requestID, "handle", int(handle),
		"context_kind", contextKind, "decision", decision, "cause", cause)
	return err
}

func contextClipboardAction(action string) int {
	switch action {
	case "copy_image":
		return contextClipboardImage
	case "copy_text":
		return contextClipboardText
	default:
		return 0
	}
}

func clipboardRequestCause(code int) string {
	switch code {
	case 0:
		return "renderer_effect_queued"
	case 2:
		return "invalid_context_menu_target"
	case 3:
		return "effect_queue_full_or_duplicate"
	default:
		return "renderer_effect_unavailable"
	}
}

func contextClipboardCause(value string) string {
	switch value {
	case "NotAllowedError", "SecurityError", "DataError", "TypeError",
		"InvalidStateError", "AbortError", "TimeoutError", "UnknownError",
		"ClipboardError", "clipboard_api_unavailable", "download_image_no_result",
		"png_encoding_unavailable", "png_too_large", "renderer_message_refused",
		"clipboard_write_failed", "renderer_context_unavailable",
		"effect_script_unavailable", "report_callback_unavailable",
		"effect_argument_unavailable", "effect_execution_failed":
		return value
	default:
		return "ClipboardError"
	}
}

func contextClipboardOutcome(value string) string {
	switch value {
	case "ok", "failed", "image_unavailable", "image_too_large":
		return value
	default:
		return "failed"
	}
}

//export goCefContextMenuEvent
func goCefContextMenuEvent(handle C.int, kind C.int, contextKind C.int,
	frameID C.longlong, target *C.ushort, targetLen C.int) {
	h := getActiveHost()
	if h == nil {
		slog.Warn("cef.context_menu.event", "module", moduleBrowser,
			"receipt", true, "operation_id", nextContextMenuOperationID("event"),
			"handle", int(handle), "context_kind", int(contextKind),
			"decision", "rejected", "cause", "host_unavailable")
		return
	}
	h.dispatchEvent(Event{Handle: Handle(handle), Kind: EventKind(kind),
		ContextKind: int(contextKind), ContextTarget: decodeUTF16(target, targetLen),
		ContextFrameID: int64(frameID)})
}

//export goCefContextMenuClipboardResult
func goCefContextMenuClipboardResult(handle C.int, operation *C.ushort,
	operationLen C.int, action C.int, outcome *C.ushort, outcomeLen C.int,
	cause *C.ushort, causeLen C.int, pngBytes C.int, width C.int, height C.int) {
	h := getActiveHost()
	requestID := decodeUTF16(operation, operationLen)
	actionName := "copy_image"
	if int(action) == contextClipboardText {
		actionName = "copy_text"
	}
	outcomeName := contextClipboardOutcome(decodeUTF16(outcome, outcomeLen))
	causeName := contextClipboardCause(strings.TrimSpace(decodeUTF16(cause, causeLen)))
	if outcomeName == "ok" {
		causeName = ""
	}
	if h == nil {
		slog.Warn("cef.context_menu.clipboard_result", "module", moduleBrowser,
			"receipt", true, "operation_id", requestID, "handle", int(handle),
			"request_id", requestID, "action", actionName,
			"outcome", contextClipboardOutcome(decodeUTF16(outcome, outcomeLen)),
			"cause", "host_unavailable")
		return
	}
	args := []any{"module", moduleBrowser, "receipt", true,
		"operation_id", requestID, "handle", int(handle), "request_id", requestID,
		"action", actionName, "outcome", outcomeName, "cause", causeName,
		"decision", "record_result"}
	if int(pngBytes) > 0 {
		args = append(args, "png_bytes", int(pngBytes))
	}
	if int(width) > 0 {
		args = append(args, "width", int(width))
	}
	if int(height) > 0 {
		args = append(args, "height", int(height))
	}
	h.log.Info("cef.context_menu.clipboard_result", args...)
	h.dispatchEvent(Event{Handle: Handle(handle), Kind: EventContextClipboardResult,
		ClipboardResult: ContextMenuClipboardResult{RequestID: requestID,
			Action: actionName, Outcome: outcomeName, Cause: causeName,
			PNGBytes: int(pngBytes), Width: int(width), Height: int(height)}})
}
