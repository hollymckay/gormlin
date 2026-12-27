//go:build darwin && cgo

package defaultbrowser

// macOS: the app bundle's Info.plist declares CFBundleURLTypes (http, https) and
// CFBundleDocumentTypes (HTML), which is what makes Launch Services offer Gormlin
// as a browser. The default is changed with NSWorkspace
// setDefaultApplicationAtURL:toOpenURLsWithScheme:completionHandler: (macOS 12+),
// where the system itself asks the user to confirm, and read back with
// URLForApplicationToOpenURL:. URLs reach a running or cold-launching process as
// the kAEGetURL Apple event and HTML files as kAEOpenDocuments (darwin.m).
//
// https://developer.apple.com/documentation/appkit/nsworkspace/setdefaultapplication(at:toopenurlswithscheme:completiontohandler:)
// https://developer.apple.com/documentation/appkit/nsworkspace/urlforapplication(toopen:)

/*
#cgo CFLAGS: -fblocks
#cgo LDFLAGS: -framework AppKit -framework UniformTypeIdentifiers
#include <stdlib.h>
int gormlin_db_bundled(void);
int gormlin_db_declares_http(void);
const char* gormlin_db_own_bundle_id(void);
char* gormlin_db_default_handler(const char* scheme);
char* gormlin_db_default_name(const char* scheme);
int gormlin_db_set_default(void);
void gormlin_db_install_handlers(void);
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"unsafe"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// InstallNativeHandlers registers the Apple event handlers. It must run on the
// main thread right after NSApp exists (cef.OnMacApplicationCreated), so a
// cold-launch URL is not lost. Targets go to the receiver set by
// SetNativeReceiver, or wait for one.
func InstallNativeHandlers() { C.gormlin_db_install_handlers() }

// Register has nothing to write: the bundle's Info.plist is the registration.
// It reports whether this process is such a bundle and declares the schemes.
func Register(executable, dataRoot string) (Registration, error) {
	if C.gormlin_db_bundled() == 0 {
		return Registration{}, errors.New("defaultbrowser: not running from an app bundle, so macOS cannot offer Gormlin as a browser")
	}
	if C.gormlin_db_declares_http() == 0 {
		return Registration{}, errors.New("defaultbrowser: this bundle's Info.plist does not declare CFBundleURLTypes http/https")
	}
	return Registration{Where: "Info.plist CFBundleURLTypes (" + C.GoString(C.gormlin_db_own_bundle_id()) + ")"}, nil
}

func Unregister() error { return nil }

func Read(ctx context.Context) State {
	state := newState("darwin", seam.DefaultBrowserSystemPrompt)
	if err := ctxErr(ctx); err != nil {
		state.Cause = err.Error()
		return state
	}
	state.Registered = C.gormlin_db_bundled() != 0 && C.gormlin_db_declares_http() != 0
	http, https := nativeHandler("http"), nativeHandler("https")
	state.Handler = nativeName("https")
	if http == "" || https == "" {
		state.Cause = "no_default_browser_reported: HTTP and HTTPS must both be observed"
	} else if http != https {
		state.Cause = fmt.Sprintf("split_browser_associations: HTTP uses %q; HTTPS uses %q. Make Gormlin default to repair both.", nativeName("http"), state.Handler)
	}
	state.IsDefault = state.Registered && http == C.GoString(C.gormlin_db_own_bundle_id()) && https == http
	return state
}

// nativeHandler is the bundle identifier of the scheme's default app.
func nativeHandler(scheme string) string {
	value := C.CString(scheme)
	defer C.free(unsafe.Pointer(value))
	return takeString(C.gormlin_db_default_handler(value))
}

// nativeName is that app's name as people see it.
func nativeName(scheme string) string {
	value := C.CString(scheme)
	defer C.free(unsafe.Pointer(value))
	return takeString(C.gormlin_db_default_name(value))
}

func takeString(value *C.char) string {
	if value == nil {
		return ""
	}
	defer C.free(unsafe.Pointer(value))
	return C.GoString(value)
}

// MakeDefault asks macOS to make this bundle the handler for http, https and
// HTML. The system shows its own confirmation; the call returns once the
// requests are issued, and Read reports whether the user agreed.
func MakeDefault(ctx context.Context) (string, error) {
	state := Read(ctx)
	if state.IsDefault {
		return OutcomeAlreadyDefault, nil
	}
	if !state.Registered {
		return "", errors.New("defaultbrowser: Gormlin is not registered as a browser (not an app bundle declaring http/https)")
	}
	if C.gormlin_db_set_default() == 0 {
		return "", errors.New("defaultbrowser: macOS 12 or later is required to change the default browser")
	}
	return OutcomeRequested, nil
}

//export goDefaultBrowserSetDone
func goDefaultBrowserSetDone(scheme *C.char, ok C.int, text *C.char) {
	level := slog.LevelInfo
	if ok == 0 {
		level = slog.LevelWarn
	}
	slog.Default().Log(context.Background(), level, "default browser set completed", "module", "browser", "receipt", true,
		"scheme", C.GoString(scheme), "ok", ok != 0, "error", C.GoString(text))
}

//export goDefaultBrowserOpen
func goDefaultBrowserOpen(source C.int, raw *C.char) {
	name := SourceAppleEvent
	if source == 2 {
		name = SourceAppleOpen
	}
	deliverNative(name, C.GoString(raw))
}
