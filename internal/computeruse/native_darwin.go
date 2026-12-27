//go:build darwin && cgo

package computeruse

/*
#cgo LDFLAGS: -framework Foundation -framework AppKit -framework ApplicationServices -framework CoreGraphics -framework ScreenCaptureKit -framework CoreMedia -framework CoreVideo -framework CoreImage -framework ImageIO -framework UniformTypeIdentifiers
#include <stdlib.h>
#include "native_mac.h"
*/
import "C"

import (
	"encoding/json"
	"unsafe"
)

func NativeAvailable() bool { return true }

// permissionPlace maps a missing-permission cause to the System Settings list that holds it.
var permissionPlace = map[string]string{
	"accessibility_permission_required":    "Accessibility",
	"screen_recording_permission_required": "Screen Recording",
	"post_event_permission_required":       "Accessibility",
}

func ExecuteNative(req Request) Response {
	if req.Action == "inspect_stable" {
		req.Action = "inspect"
		return inspectStable(req, executeNativeMac)
	}
	return executeNativeMac(req)
}

func executeNativeMac(req Request) Response {
	body, err := json.Marshal(req)
	if err != nil {
		return Response{Cause: "native_request_encode_failed"}
	}
	input := C.CString(string(body))
	defer C.free(unsafe.Pointer(input))
	output := C.cu_mac_execute_json(input)
	if output == nil {
		return Response{Cause: "native_response_unavailable"}
	}
	defer C.cu_mac_free(unsafe.Pointer(output))
	var response Response
	if err := json.Unmarshal([]byte(C.GoString(output)), &response); err != nil {
		return Response{Cause: "native_response_invalid", Message: "macOS native helper returned a response Gormlin could not decode: " + err.Error()}
	}
	if where := permissionPlace[response.Cause]; where != "" && response.Message == "" {
		response.Message = "Gormlin needs " + where + ". The person turns it on in System Settings > Privacy & Security > " + where + ", then the action can be tried again."
	}
	if isWindowManagement(req.Action) {
		return FinishWindowAction(req, response)
	}
	if response.OK && mayHaveEffect(req.Action) {
		response.EffectPossible = true
	}
	return response
}
