#include "shim_lifecycle.h"
#ifndef CEF_SHIM_H
#define CEF_SHIM_H

#include "shim_owner_readback.h"
#include "shim_wheel.h"
#include "shim_context_menu_api.h"

/* Public CEF-free, plain-C API called through cgo. The implementation builds
 * against CEF 158 headers; each browser has its own positive handle returned
 * by shim_create_browser, and APIs are scoped to that handle.
 *
 * Call on the CEF UI thread. UTF-16 inputs carry lengths and live through the
 * call; void* window handles avoid requiring windows.h in this header.
 */

/* Runs cef_execute_process: >=0 helper, -1 browser, <=-1000 load failure. */
int shim_bootstrap(const unsigned short* cef_release_dir, int dir_len);

/* Exit statuses of a CEF helper that refused to run (helper_exit.go): it could
 * not start (Linux child entry), or the macOS sandbox refused it. */
#define SHIM_HELPER_EXIT_BOOTSTRAP_FAILED 70
#define SHIM_HELPER_EXIT_SANDBOX_REFUSED 77

#if defined(__APPLE__)
/* 1 when this process is a CEF helper (a --type= switch, or " Helper" in
 * argv[0]); the same test shim_bootstrap uses. Safe before shim_bootstrap. */
int shim_is_helper_process(void);

/* Reads switch `name` (no prefix) from argv the way Chromium's
 * base::CommandLine does on POSIX; writes its last value to out and returns
 * its occurrence count. The helper sandbox decision uses it (and its test). */
int shim_chromium_switch(int argc, char** argv, const char* name, char* out,
                         int cap);

/* 1 when argv is a CEF helper's: Chromium would read a --type switch, or
 * argv[0]'s basename is a packaged helper executable. is_helper's test. */
int shim_helper_argv(int argc, char** argv);
#endif

unsigned int shim_last_error(void); /* Win32 GetLastError at the last failure */
int shim_signals_replaced(void);
const char* shim_creation_error(void);

/* cef_initialize and the content, shell and in-memory secure request contexts;
 * no window/browser. content_dir is the Browser-tab profile, root_dir its
 * parent, shell_dir a disjoint sibling profile. 0 on success. */
int shim_start(const unsigned short* content_dir, int content_len,
               const unsigned short* root_dir, int root_len,
               const unsigned short* shell_dir, int shell_len,
               const unsigned short* log_file, int log_len);

/* One iteration of the CEF message loop (cef_do_message_loop_work). Driven by
 * the Go-side external pump, scheduled via goCefSchedulePump below. */
void shim_do_work(void);

/* Creates native content and navigates to url. Returns a never-reused positive
 * handle, or 0 with shim_creation_error. Windows uses parent_hwnd/WS_CHILD;
 * Darwin uses the owned shell container, hidden until stamped stage apply. */
int shim_create_browser(void* parent_hwnd, int x, int y, int w, int h,
                         const unsigned short* url, int url_len);
/* The same content child in the secure profile; then the explicit shell. */
int shim_create_secure_browser(void* parent_hwnd, int x, int y, int w, int h,
                               const unsigned short* url, int url_len);
int shim_create_shell_browser(void* parent_hwnd, int x, int y, int w, int h,
                              const unsigned short* url, int url_len);

/* CEF Views owns the top-level application window and shell BrowserView.
 * The shell is created on its isolated context; bind its privileged channel
 * before navigating away from about:blank. Coordinates are CEF DIP. */
int shim_create_shell_window(int x, int y, int width, int height, int center_default,
                             const unsigned short* title, int title_len,
                             const unsigned short* url, int url_len,
                             const unsigned char* icon, int icon_len);
int shim_create_content_view(int x, int y, int w, int h,
                              const unsigned short* url, int url_len);
int shim_views_ready(int handle);
int shim_views_set_bounds(int handle, int x, int y, int w, int h);
int shim_views_show(int handle, int show);
unsigned long long shim_views_window_handle(void);
/* action: 1=minimize, 2=maximize, 3=restore. */
int shim_views_window_action(int action);
/* bits: present=1, visible=2, minimized=4, maximized=8, closed=16. */
int shim_views_window_state(void);
int shim_views_window_bounds(int* x, int* y, int* width, int* height);

typedef struct shim_context_readback_t {
  int kind; /* shim_context_kind.h: content, shell or secure */
  int same_expected;
  int shares_other_storage;
  int cache_len;
  unsigned short cache_path[1024];
} shim_context_readback_t;
/* Reads the actual browser host context, not just the requested kind. */
int shim_context_readback(int handle, shim_context_readback_t* out);
/* Reports every frame's committed URL to goCefCaptureFrame in one UI-thread step
 * and returns the main frame's navigation revision plus 2, 1 while one of its
 * frames cannot be named, or 0 without a readable browser (shim_capture_document.c). */
unsigned long long shim_capture_document(int handle, uintptr_t collector);
typedef struct shim_capture_target_t {
  int browser_id;
  unsigned long long view;
  unsigned long long native_child;
  unsigned long long geometry_revision;
  int x, y, width, height;
} shim_capture_target_t;
int shim_capture_target(int handle, shim_capture_target_t* out);
int shim_ax_set_accessibility_state(int handle, int state);
int shim_ax_enable_accessibility(int handle);

/* Shell message channel: bind an exact shell-context handle, then send typed
 * page transport strings. 0 is success; nonzero means refused/no effect. */
int shim_shell_bind(int handle);
int shim_shell_post(int handle, const unsigned short* body, int len);

/* Repositions the browser's host HWND within its parent (SetWindowPos).
 * Returns zero on refusal and writes the Win32 error (zero when no HWND). */
int shim_set_bounds(int handle, int x, int y, int w, int h,
                    unsigned int* win32_error);

/* Shows (nonzero) or hides (zero) the browser's host HWND. */
void shim_show(int handle, int show);

/* Applies a child-window region with popup rectangles removed. Coordinates
 * are client pixels relative to the child; SetWindowRgn takes ownership of
 * a successfully applied region. */
typedef struct shim_occlusion_rect_t {
  int x, y, width, height, radius;
} shim_occlusion_rect_t;

int shim_set_window_occlusions(int handle, const shim_occlusion_rect_t* rects,
                               int count);
void shim_owner_occlusion(int handle, const shim_occlusion_rect_t* rects, int count);

/* Returns the browser's host window handle as a plain 64-bit integer (0 for
 * an invalid/closed handle). The Go side needs
 * the native child HWND for PrintWindow capture (browser-frame's
 * capture_windows.go) and for the parent-check receipt (GetParent(child) ==
 * shell hwnd), and no other shim call exposes it. Integer rather than void*
 * so Go never converts an integer to unsafe.Pointer (go vet unsafeptr). */
unsigned long long shim_get_hwnd(int handle);

/* Bounded native composition readback. All HWNDs are numeric so the Go side
 * never converts them to unsafe.Pointer. hit0..hit3 are WindowFromPoint at
 * the browser child center followed through GetParent; prev/next are the
 * immediate sibling z-order neighbors. */
typedef struct shim_window_readback_t {
  unsigned long long hwnd, parent, prev, next;
  unsigned long long native_child, geometry_revision, cursor;
  unsigned long long hit0, hit1, hit2, hit3;
  int x, y, width, height, region_type;
  int visible;
} shim_window_readback_t;

int shim_window_readback(int handle, shim_window_readback_t* out);

/* Native physical-input gate plus independent cursor. Empty label restores
 * human input. Nonzero return refuses ownership; effects may have started. */
int shim_set_input_owner(int handle, const unsigned short* label, int len);
int shim_input_ready(int handle);
/* Same-thread failure detail captured before cleanup can overwrite last-error. */
const char* shim_owner_error_stage(void);
unsigned int shim_owner_error_code(void);
int shim_focus(int handle);
/* Bounded, observation-only Windows focus ingress trace. The ID is ASCII
 * UTF-16, <=64 units. Returns -1 when the current logical shell View state
 * is unknown, 0 when blurred, 1 when focused, or -2 when unsupported/refused. */
int shim_focus_trace_arm(int handle, const unsigned short* trace_id, int length);
void shim_focus_trace_disarm(void);
int shim_focus_getmessage_status(unsigned long long* thread_id);
void shim_focus_trace_view_state(int handle, int focused);
void shim_focus_trace_key(int handle, int phase);
typedef struct shim_zoom_state_t {
  double level;
  double default_level;
  unsigned long long epoch;
} shim_zoom_state_t;
enum {
  SHIM_ZOOM_IN = 1,
  SHIM_ZOOM_OUT = 2,
  SHIM_ZOOM_RESET = 3,
  SHIM_ZOOM_RESTORE = 4
};
/* Zoom calls run on the CEF UI thread. 0=success, 1=browser/host missing,
 * 2=invalid action/restore level/output, 3=CEF cannot zoom in that direction,
 * 4=the native change ran but level readback was invalid. */
int shim_zoom_observe(int handle, shim_zoom_state_t* out);
int shim_zoom_apply(int handle, int action, double restore_level,
                    shim_zoom_state_t* out);
/* Returns 1 when a live main frame accepted the request, 0 when unavailable. */
int shim_load_url(int handle, const unsigned short* url, int len);
/* The same with the referrer of the page the link was on; ticket 0: none. */
int shim_load_link(int handle, const unsigned short* url, int len, int ticket);
int shim_go_back(int handle);
int shim_go_forward(int handle);
void shim_reload(int handle);
void shim_stop_load(int handle);
int shim_can_go_back(int handle);
int shim_can_go_forward(int handle);

/* Measurement/read only: runs code in the main frame's JS context so its
 * result reaches Go via console.log + SHIM_EV_CONSOLE (the correlation
 * channel). This function never dispatches input and must not be used to
 * synthesize clicks/keys/values.
 */
void shim_eval_js(int handle, const unsigned short* code, int len);

/* Renderer-owned V8 read bridge. The call runs on the CEF UI thread and
 * transfers an IPC message to the renderer. Return values are immediate
 * admission errors: 0 accepted, 1 unavailable, 2 stale_context, 3 invalid. */
int shim_read_context_eval(int handle, const unsigned short* operation_id,
                           int operation_len, int expected_browser_id,
                           const unsigned short* expected_frame,
                           int expected_frame_len,
                           const unsigned short* expected_renderer,
                           int expected_renderer_len,
                           const unsigned short* expected_context,
                           int expected_context_len,
                           const unsigned short* expression,
                           int expression_len, int bundled_script);

/* Host-API input injection (cef_browser_host_t->send_*_event). No CDP, no
 * SendInput, no DOM dispatchEvent. The wheel returns a
 * SHIM_WHEEL_* status (shim_wheel.h); macOS uses Chromium's Cocoa wheel. */
int shim_mouse_move(int handle, int x, int y, int modifiers);
int shim_mouse_click(int handle, int x, int y, int button, int up,
                       int click_count, int modifiers);
int shim_mouse_wheel(int handle, int x, int y, int delta_x, int delta_y,
                     shim_wheel_report_t* out);
/* character/unmodified_character are ignored (pass 0) for RAWKEYDOWN/KEYUP;
 * set them for KEYEVENT_CHAR. native_key_code carries the Win32
 * WM_KEYDOWN/WM_KEYUP lParam scan-code layout — see shim_input.c for how the
 * caller should derive it from MapVirtualKeyW. */
int shim_key_event(int handle, int type, int windows_key_code,
                     int native_key_code, int modifiers,
                     unsigned short character,
                     unsigned short unmodified_character);

/* shim_close forces the close on Windows and Linux (no beforeunload: teardown
 * and shutdown); a Mac page closes through its window's can_close, which asks.
 * shim_close_ask asks a page tab: its beforeunload may ask the person (Leave
 * this page?), who may Stay. 1 asked, 0 no such browser, -1 refused. Either
 * way SHIM_EV_BEFORECLOSE fires once CEF tears the browser down. */
void shim_close(int handle);
int shim_close_ask(int handle);

/* cef_shutdown. Must be called on the host thread, after every outstanding
 * browser has reported SHIM_EV_BEFORECLOSE (the CEF shutdown sequence). */
void shim_shutdown(void);

/* macOS only: bootstrap CefAppProtocol-compatible NSApplication and dispatch
 * Cocoa events from the locked process-main thread during the external pump. */
#if defined(__APPLE__)
int shim_mac_app_init(void);
void shim_mac_app_activate(void);
void shim_mac_pump_events(void);
void shim_mac_app_termination_complete(int success);
#endif

/* Event kinds delivered to Go's goCefEvent(handle, kind, str, len, aux). */
enum {
  SHIM_EV_TITLE = 1,       /* str = new title */
  SHIM_EV_CONSOLE = 2,     /* str = "source|message", aux = line number */
  SHIM_EV_ADDRESS = 3,     /* str = new main-frame URL, aux = 1 when reached by POST */
  SHIM_EV_CREATED = 4,     /* aux = native browser identifier */
  SHIM_EV_BEFORECLOSE = 5, /* no payload; handle is no longer valid after */
  SHIM_EV_LOADEND = 6,     /* aux = HTTP status code */
  SHIM_EV_LOADERROR = 7,   /* str = failed URL, aux = cef_errorcode_t */
  SHIM_EV_LOADSTART = 8,   /* main-frame load started */
  SHIM_EV_LOADING_STATE = 9, /* aux bits: loading=1, back=2, forward=4 */
  SHIM_EV_KEYBOARD = 11, /* key low16 (0 = native traversal), CEF modifiers high16 */
  /* Renderer process for this browser is gone (CEF
   * on_render_process_terminated). str = "<error_code>|<error_string>",
   * aux = cef_termination_status_t. The browser handle stays valid and can be
   * reloaded/navigated to recover; page-effect commands and renderer-owned
   * reads are refused typed until it does (crash.go). */
  SHIM_EV_RENDERGONE = 12,
  SHIM_EV_SHELL_FOCUS_REQUESTED = 13, /* visible shell on window activation */
  SHIM_EV_OPEN_LINK_TAB = 14, /* str = link URL to open in a tab; aux bit 0: behind this one, above it the number shim_load_link takes */
  SHIM_EV_DOWNLOAD = 15, /* download progress/state, no URL or path */
  SHIM_EV_FAVICON = 24, /* str = page icon URL; aux=1 unreadable */
  SHIM_EV_FULLSCREEN = 64 /* aux: entered=1, left=0 */
};
#include "shim_page_access.h" /* popup event codes and the permission answer call */
#include "shim_fetch.h" /* web_fetch's windowless browsers and their event codes */

/* Native navigation observations are a separate provenance channel. They
 * never turn LOADEND/LOADING_STATE into command completion. All IDs are
 * optional: request_id is 0 when CEF does not provide one. */
enum {
  SHIM_NAV_BEFORE_BROWSE = 1,
  SHIM_NAV_RESOURCE_START = 2,
  SHIM_NAV_RESOURCE_REDIRECT = 3,
  SHIM_NAV_RESOURCE_COMPLETE = 4,
  SHIM_NAV_FRAME_CREATED = 5,
  SHIM_NAV_DOCUMENT_CREATED = 6,
  SHIM_NAV_DOCUMENT_COMMIT = 7,
  SHIM_NAV_DOCUMENT_ERROR = 8,
  SHIM_NAV_ADDRESS_CHANGE = 9
};

/* Key event types mirror CEF's cef_key_event_type_t 1:1 so Go does not need
 * to depend on CEF headers to construct a shim_key_event call. */
enum { SHIM_KEY_RAWKEYDOWN = 0, SHIM_KEY_KEYDOWN = 1, SHIM_KEY_KEYUP = 2, SHIM_KEY_CHAR = 3 };

/* Mouse buttons mirror cef_mouse_button_type_t 1:1. */
enum { SHIM_MOUSE_LEFT = 0, SHIM_MOUSE_MIDDLE = 1, SHIM_MOUSE_RIGHT = 2 };
#endif /* CEF_SHIM_H */
