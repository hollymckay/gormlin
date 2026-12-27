//go:build windows || darwin || linux

package cef

/*
#cgo windows LDFLAGS: -lgdi32
#include "shim.h"
#include "shim_viewport.h"
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

type inputGuardKey struct{}

// NativeInputOwnerError preserves the failing Win32 operation and the exact
// captured last-error value. Zero means that API supplied no extended error.
type NativeInputOwnerError struct {
	Stage  string
	Win32  uint32
	Status int
}

func (e *NativeInputOwnerError) Error() string {
	return fmt.Sprintf("cef: input owner native failure stage=%s win32=%d status=%d", e.Stage, e.Win32, e.Status)
}

func nativeInputOwnerError(status int) *NativeInputOwnerError {
	return &NativeInputOwnerError{Stage: C.GoString(C.shim_owner_error_stage()), Win32: uint32(C.shim_owner_error_code()), Status: status}
}

// WithInputGuard carries the host's exact lease revision check to the CEF
// thread. The guard must be fast, memory-only and safe for repeated calls.
func WithInputGuard(ctx context.Context, guard func() error) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, inputGuardKey{}, guard)
}

// WithAdditionalInputGuard preserves the caller's authority while narrowing
// an operation to a later exact target/selection. It cannot replace a lease.
func WithAdditionalInputGuard(ctx context.Context, guard func() error) context.Context {
	prior := ctx
	return WithInputGuard(ctx, func() error {
		if err := checkInputGuard(prior); err != nil {
			return err
		}
		if guard != nil {
			return guard()
		}
		return nil
	})
}

func checkInputGuard(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	if guard, ok := ctx.Value(inputGuardKey{}).(func() error); ok && guard != nil {
		if err := guard(); err != nil {
			return &DispatchError{Code: "input_owner_rejected", EffectStarted: false, Cause: err}
		}
	}
	return nil
}

// Runs only inside the native callback, immediately before one coherent unit.
func checkNativeInput(ctx context.Context, handle Handle) error {
	if err := checkInputGuard(ctx); err != nil {
		return err
	}
	if C.shim_input_ready(C.int(handle)) == 0 {
		return &DispatchError{Code: "native_input_owner_unavailable", Cause: nativeInputOwnerError(0)}
	}
	return nil
}

// SetInputOwnerContext establishes native physical exclusion. Darwin cursor
// painting retries independently; decoration cannot refuse input. An empty label
// restores physical input. It deliberately does not use the displaced guard.
func (h *Host) SetInputOwnerContext(ctx context.Context, handle Handle, agentLabel string) error {
	_, err := h.setInputOwnerContext(ctx, handle, agentLabel, false)
	return err
}

// SetInputOwnerIfLiveContext checks lifetime and the supplied ownership guard on
// the CEF thread. Retired handles are skipped; an old lease cannot label a new tab.
func (h *Host) SetInputOwnerIfLiveContext(ctx context.Context, handle Handle, agentLabel string) (bool, error) {
	return h.setInputOwnerContext(ctx, handle, agentLabel, true)
}

func (h *Host) setInputOwnerContext(ctx context.Context, handle Handle, agentLabel string, liveOnly bool) (bool, error) {
	if !utf8.ValidString(agentLabel) || strings.ContainsRune(agentLabel, 0) {
		return false, &DispatchError{Code: "invalid_input_owner", Cause: errors.New("cef: invalid input owner label")}
	}
	label := utf16Units(agentLabel)
	if uint64(len(label)) > uint64(1<<31-1) {
		return false, &DispatchError{Code: "invalid_input_owner", Cause: errors.New("cef: input owner label exceeds native C.int length")}
	}
	applied := false
	dispatch := h.doDuringShutdown
	if agentLabel != "" {
		dispatch = h.DoContentContext
	}
	err := dispatch(ctx, func() error {
		if liveOnly {
			if err := checkInputGuard(ctx); err != nil {
				return err
			}
			if C.shim_browser_live(C.int(handle)) == 0 {
				return nil
			}
		}
		rc := int(C.shim_set_input_owner(C.int(handle), u16ptr(label), C.int(len(label))))
		if rc != 0 {
			cause := nativeInputOwnerError(rc)
			h.log.Warn("cef.input_owner.failed", "effect", "input_ownership_not_applied", "module", moduleBrowser, "handle", handle, "agent", agentLabel != "", "native_status", rc, "native_stage", cause.Stage, "win32_error", cause.Win32)
			return &DispatchError{Code: "native_input_owner_unavailable", EffectStarted: true, Cause: cause}
		}
		h.log.Info("cef.input_owner.applied", "module", moduleBrowser, "handle", handle, "agent", agentLabel != "")
		applied = true
		h.logOwnerPresentation(handle, "owner_applied")
		return nil
	})
	return applied, err
}
