#ifndef CEF_SHIM_INTERNAL_H
#define CEF_SHIM_INTERNAL_H

/* Shared native internals use the selected public CEF SDK headers. CEF is
 * loaded dynamically; calls use resolved exports and the public C-API. */

#if defined(_WIN32) && !defined(__APPLE__)
#include <windows.h>
#else
#include <stdint.h>
#include <time.h>
#include <unistd.h>
#include <wchar.h>
typedef int32_t LONG;
typedef unsigned long long ULONGLONG;
typedef uintptr_t ULONG_PTR;
static inline LONG InterlockedIncrement(LONG* p) { return __atomic_add_fetch(p, 1, __ATOMIC_SEQ_CST); }
static inline LONG InterlockedDecrement(LONG* p) { return __atomic_sub_fetch(p, 1, __ATOMIC_SEQ_CST); }
static inline ULONGLONG GetTickCount64(void) {
  struct timespec ts;
  clock_gettime(CLOCK_MONOTONIC, &ts);
  return (ULONGLONG)ts.tv_sec * 1000u + (ULONGLONG)ts.tv_nsec / 1000000u;
}
#endif
#if defined(__linux__)
#ifndef CEF_X11
#define CEF_X11 1
#endif
#include <X11/Xlib.h>
#include <X11/extensions/shape.h>
#endif
#include <stdlib.h>
#include <string.h>

#include "shim_utf16.h"
#include "include/cef_api_hash.h"

typedef const char* (*fp_api_hash_t)(int, int);
extern fp_api_hash_t p_cef_api_hash;
int shim_verify_cef_api_hash(void);

#include "include/capi/cef_app_capi.h"
#include "include/capi/cef_browser_capi.h"
#include "include/capi/cef_browser_process_handler_capi.h"
#include "include/capi/cef_client_capi.h"
#include "include/capi/cef_devtools_message_observer_capi.h"
#include "include/capi/cef_drag_handler_capi.h"
#include "include/capi/cef_frame_capi.h"
#include "include/capi/cef_keyboard_handler_capi.h"
#include "include/capi/cef_process_message_capi.h"
#include "include/capi/cef_request_context_capi.h"
#include "include/capi/cef_render_process_handler_capi.h"
#include "include/capi/cef_resource_handler_capi.h"
#include "include/capi/cef_response_capi.h"
#include "include/capi/cef_scheme_capi.h"
#include "include/capi/cef_shared_process_message_builder_capi.h"
#include "include/capi/cef_v8_capi.h"
#include "include/capi/cef_values_capi.h"
#include "include/capi/views/cef_browser_view_capi.h"
#include "include/capi/views/cef_window_capi.h"

/* CEF154 renamed these public C API types. Keep shim-local names stable. */
typedef cef_v8_context_t cef_v8context_t;
typedef cef_v8_value_t cef_v8value_t;
typedef cef_v8_handler_t cef_v8handler_t;
typedef cef_v8_exception_t cef_v8exception_t;

#include "shim.h"
#include "shim_slot_state.h"
#include "shim_context_kind.h"
#include "shim_lifecycle_internal.h"
#include "shim_context_menu_internal.h"

/* Implemented in Go (internal/browser/cef/host.go, cef-host task) and linked
 * in via cgo. Declared directly rather than including the generated
 * _cgo_export.h, which does not exist until the Go package builds — this
 * package is compiled standalone (gcc -c) with no Go present yet. */
extern void goCefEvent(int handle, int kind, const unsigned short* str,
                        int len, int aux);
extern void goCefNavigation(int handle, int phase, int browser_id,
                            unsigned long long request_id, int status,
                            int http_status, int transition, int flags,
                            const unsigned short* frame_id, int frame_len,
                            const unsigned short* url, int url_len,
                            int truncated);
extern void goCefArtifactNavigationBlocked(int handle, int browser_id,
                                           const unsigned short* frame_id,
                                           int frame_len);
int shim_artifact_navigation_before_browse(cef_browser_t* browser,
                                           cef_frame_t* frame,
                                           cef_request_t* request);
void shim_artifact_navigation_frame_destroyed(cef_browser_t* browser,
                                               cef_frame_t* frame);
extern void goCefSchedulePump(long long delay_ms);
extern void goCefWindowDestroyed(void);
extern void goCefWindowClosing(void);
extern void goCefApplicationQuitRequested(void);
extern void goCefApplicationQuitCancelled(int);
void shim_mac_request_application_quit(void);
void shim_mac_views_reset_close(void);
#if defined(_WIN32)
extern void goCefTaskbarReady(void);
int shim_taskbar_register(void);
int shim_taskbar_watch(void);
#endif
extern void goCefReadResult(int handle, int browser_id,
                            const unsigned short* operation_id,
                            int operation_len, int ok,
                            const unsigned short* frame_id, int frame_len,
                            const unsigned short* renderer_id,
                            int renderer_len,
                            const unsigned short* context_id,
                            int context_len, const unsigned short* value,
                            int value_len, const unsigned short* error,
                            int error_len);
extern void goCefAXResult(int handle, int message_id, int success,
                          const char* result, int result_len, int too_large);
extern void goCefAXLifecycle(int handle, int browser_id, int phase);
extern int goCefHomeLookup(const unsigned short* raw_url, int raw_len, int private_profile,
                           unsigned char** body, int* body_len, char** mime,
                           int* status);
extern int goCefShellLookup(const unsigned short* raw_url, int raw_len,
                            unsigned char** body, int* body_len, char** mime,
                            int* status);
extern void goCefShellInbound(int handle, const unsigned short* body, int len);
extern void goCefShellActivated(int handle);
extern void goCefWindowActivationChanged(int active);
extern void goCefShellRejected(int handle, int reason);
extern void goCefShellRetired(int handle, int reason);
int shim_shell_bind(int handle);
int shim_shell_is_bound(int handle);
extern void goCefNavigationRefused(int handle, int kind, const unsigned short* url, int url_len);
extern void goCefExtMismatch(int handle, int where);
int shim_app_link_kept(cef_browser_t* browser, cef_frame_t* frame, cef_request_t* request, int user_gesture);
#define SHELL_URL_PREFIX "gormlin://shell/"
#define EXT_URL_PREFIX "chrome://extensions"
int shim_utf16_has_prefix(const unsigned short* s, int len, const char* prefix);
int shim_frame_url_has_prefix(cef_frame_t* frame, const char* prefix);
unsigned long long shim_now_ms(void);
void shim_shell_retire(int handle, int reason);
void shim_shell_navigation(int handle);
int shim_shell_post(int handle, const unsigned short* body, int len);
int shim_shell_browser_message(cef_browser_t* browser, cef_frame_t* frame,
                               cef_process_id_t source,
                               cef_process_message_t* message);
void shim_shell_render_created(cef_browser_t* browser, cef_frame_t* frame,
                               cef_v8context_t* context);
int shim_shell_render_message(cef_browser_t* browser, cef_frame_t* frame,
                              cef_process_id_t source,
                              cef_process_message_t* message);

extern cef_v8value_t* (*p_cef_v8value_create_function)(
    const cef_string_t*, cef_v8handler_t*);
extern cef_v8value_t* (*p_cef_v8value_create_string)(const cef_string_t*);
extern cef_v8value_t* (*p_cef_v8value_create_undefined)(void);
extern cef_v8value_t* (*p_cef_v8value_create_int)(int32_t);
extern cef_v8value_t* (*p_cef_v8value_create_double)(double);
extern cef_v8context_t* (*p_cef_v8context_get_current_context)(void);
extern cef_shared_process_message_builder_t* (*p_cef_shared_message_builder_create)(
    const cef_string_t*, size_t);
#define SHELL_MAX_UNITS (64 * 1024 * 1024)
typedef struct {
  cef_shared_memory_region_t* region;
  const unsigned short *renderer, *context, *body;
  int renderer_len, context_len, body_len;
} shell_wire_view_t;
cef_process_message_t* shim_shell_wire_build(const char* name,
    const unsigned short* renderer, int renderer_len,
    const unsigned short* context, int context_len,
    const unsigned short* body, int body_len);
int shim_shell_wire_read(cef_process_message_t* message, shell_wire_view_t* out);
void shim_shell_wire_release(shell_wire_view_t* view);

/* --- libcef.dll entry points, resolved in shim_bootstrap (shim_core.c) --- */
typedef int (*fp_execute_process_t)(const cef_main_args_t*, cef_app_t*, void*);
typedef int (*fp_initialize_t)(const cef_main_args_t*, const cef_settings_t*,
                               cef_app_t*, void*);
typedef void (*fp_plain_t)(void);
typedef int (*fp_command_id_t)(const char*);
extern fp_command_id_t p_cef_id_for_command_id_name;
typedef int (*fp_register_scheme_handler_factory_t)(
    const cef_string_t* scheme_name, const cef_string_t* domain_name,
    cef_scheme_handler_factory_t* factory);
typedef void (*fp_string_userfree_free_t)(void*);
typedef cef_process_message_t* (*fp_process_message_create_t)(
    const cef_string_t* name);
extern fp_string_userfree_free_t p_cef_string_userfree_utf16_free;
extern fp_process_message_create_t p_cef_process_message_create;
typedef cef_browser_t* (*fp_create_browser_sync_t)(
    const cef_window_info_t*, cef_client_t*, const cef_string_t*,
    const cef_browser_settings_t*, cef_dictionary_value_t*,
    cef_request_context_t*);
typedef cef_request_context_t* (*fp_create_request_context_t)(
    const cef_request_context_settings_t*, cef_request_context_handler_t*);
typedef cef_window_t* (*fp_create_window_t)(cef_window_delegate_t*);
typedef cef_browser_view_t* (*fp_create_browser_view_t)(
    cef_client_t*, const cef_string_t*, const cef_browser_settings_t*,
    cef_dictionary_value_t*, cef_request_context_t*,
    cef_browser_view_delegate_t*);
typedef cef_browser_view_t* (*fp_get_browser_view_t)(cef_browser_t*);
extern int (*p_cef_post_task)(cef_thread_id_t, struct _cef_task_t*); /* shim_site_resource.c */

extern fp_execute_process_t p_cef_execute_process;
extern fp_initialize_t p_cef_initialize;
extern fp_plain_t p_cef_shutdown;
extern fp_plain_t p_cef_do_message_loop_work;
extern fp_register_scheme_handler_factory_t
    p_cef_register_scheme_handler_factory;
extern fp_create_browser_sync_t p_cef_browser_host_create_browser_sync;
extern fp_create_request_context_t p_cef_request_context_create_context;
extern fp_create_window_t p_cef_window_create_top_level;
extern fp_create_browser_view_t p_cef_browser_view_create;
extern fp_get_browser_view_t p_cef_browser_view_get_for_browser;
#if defined(__linux__)
extern Display* (*p_cef_get_xdisplay)(void);
#endif

void shim_views_after_created(cef_browser_t* browser);
void shim_views_before_close(int handle);
int shim_views_is_handle(int handle);
void shim_views_request_focus(int handle);
int shim_views_set_input_enabled(int handle, int enabled);
int shim_views_input_enabled(int handle);
void shim_views_request_close(int handle);
void shim_views_install_drag_handler(cef_client_t* client);

/* shim_profile_prefs.c: content-profile password and download-bubble
 * preferences, and the secure profile's no-retention preferences. */
extern cef_value_t* (*p_cef_value_create)(void);
void shim_profile_prefs_apply(cef_request_context_t* context);
void shim_secure_prefs_apply(cef_request_context_t* context);
int shim_profile_reauth_status(char* cause, int cause_len); /* 0 none, 1 set, 2 rejected */
int shim_profile_download_bubble_status(char* cause, int cause_len); /* same codes */
#define SHIM_SECURE_PREF_COUNT 5
int shim_secure_pref_status(int index, char* cause, int cause_len); /* same codes */

extern cef_app_t* g_app;

/* Slot pointers are lifetime-scoped; do not retain one across a retiring callback. */
int shim_owner_refresh(int handle);
int shim_owner_active(int handle);
void shim_owner_target(int handle, int x, int y);
void shim_owner_forget(int handle);
int shim_owner_reserve(int handle);

/* Shim objects start with cef_base_ref_counted_t; shim_rc_new appends an
 * atomic counter and wires the CEF ref-count callbacks, freeing at zero. */
void* shim_rc_new(size_t struct_size);
void* shim_nav_rc_new(size_t api_size, size_t storage_size);
/* As shim_nav_rc_new, with dtor(self) called once when the last ref is released. */
void* shim_nav_rc_new_dtor(size_t api_size, size_t storage_size, void (*dtor)(void*));
void shim_emit_event(int handle, int kind, const cef_string_t* s, int aux);
int shim_address_entry_has_post_data(cef_browser_t* browser);
void shim_favicon_install(cef_display_handler_t* handler);

/* shim_client_init is idempotent: the shim reuses one client (and its
 * display/life-span/load handlers) across every browser it creates. Reuse is
 * safe because every handler callback disambiguates by the cef_browser_t
 * argument CEF passes in, looked up in the slot table by browser id. */
void shim_client_init(void);
/* shim_fetch_capture.c. A windowless agent page's frame committed or failed. */
void shim_fetch_capture_committed(cef_browser_t* browser, cef_frame_t* frame, int error,
                                  const cef_string_t* failed_url);
void shim_fetch_capture_hooks(cef_load_handler_t* load, cef_request_handler_t* request);
/* shim_capture_document.c, from on_before_browse. Agent typing stops here
 * (input_document.go). Chromium sets the tab loading before it asks; a page
 * prerendered behind an idle tab leaves it idle. A redirect is reported before
 * it can be refused: its abort then names the redirect's address. */
void shim_main_navigation_started(cef_browser_t* browser, cef_frame_t* frame,
                                  cef_request_t* request, int is_redirect);
/* shim_capture_document.c. A frame committed (error 0) or failed: keep which
 * files the browser shows. The others are 1 when a Project-mode agent's gate on this
 * browser (file_navigation.go) refuses the file: URL. */
#define SHIM_FILE_SUBFRAME 0
#define SHIM_FILE_MAIN_FRAME 1
#define SHIM_FILE_POPUP 2 /* a window this browser's page asks for, not this browser */
void shim_file_frame_committed(cef_browser_t* browser, cef_frame_t* frame, int error,
                               const cef_string_t* failed_url);
int shim_file_url_refused(cef_browser_t* browser, const cef_string_t* url, int target);
int shim_file_navigation_refused(cef_browser_t* browser, cef_frame_t* frame, cef_request_t* request);
int shim_file_resource_refused(cef_browser_t* browser, cef_request_t* request, int is_navigation);
/* Serve a gated page's file: requests from the file the gate opened: a new
 * handler for one request (NULL when it is no file), or added to one. */
cef_resource_request_handler_t* shim_file_resource_handler(cef_request_t* request);
void shim_file_serve(cef_resource_request_handler_t* handler);

void shim_native_navigation_install(cef_client_t* client);
void shim_native_document_commit(int handle, cef_browser_t* browser,
    cef_frame_t* frame, cef_transition_type_t transition_type);
void shim_native_document_error(int handle, cef_browser_t* browser,
    cef_frame_t* frame, cef_errorcode_t error_code,
    const cef_string_t* failed_url);
void shim_native_address_change(int handle, cef_browser_t* browser,
    cef_frame_t* frame, const cef_string_t* url);
void CEF_CALLBACK shim_on_loading_state_change(cef_load_handler_t* self,
    cef_browser_t* browser, int is_loading, int can_go_back, int can_go_forward);
cef_client_t* shim_client(void);
void shim_keyboard_init(void);
cef_keyboard_handler_t* CEF_CALLBACK shim_get_keyboard_handler(cef_client_t* self);
/* Keyboard handler plus, on Windows/Linux, Chrome's zoom commands (shim_zoom_command.c). */
void shim_keyboard_install(cef_client_t* client);
void shim_zoom_command_install(cef_client_t* client);
/* SHIM_EV_KEYBOARD raised by Chrome's command layer, tagged source=chrome_command. */
void shim_emit_chrome_command_key(int handle, int packed);
/* Gormlin's address-bar badge is the one page-zoom indicator: no Chrome zoom bubble. */
static inline void shim_page_no_zoom_bubble(cef_browser_settings_t* s) { s->chrome_zoom_bubble = STATE_DISABLED; }
int CEF_CALLBACK shim_on_do_close(cef_life_span_handler_t* self, cef_browser_t* browser);
cef_browser_process_handler_t* shim_browser_process_handler(void);

/* cef_app_t.get_browser_process_handler callback (shim_handlers.c), wired up
 * by shim_bootstrap (shim_core.c) since g_app is allocated there. */
cef_browser_process_handler_t* CEF_CALLBACK
shim_app_get_browser_process_handler(cef_app_t* self);

/* Windows process policy (shim_process_switches.c). */
void CEF_CALLBACK shim_app_on_before_command_line_processing(
    cef_app_t* self, const cef_string_t* process_type,
    struct _cef_command_line_t* command_line);

void CEF_CALLBACK shim_home_on_register_custom_schemes(
    cef_app_t* self, cef_scheme_registrar_t* registrar);
int shim_home_register(void);
void shim_home_unregister(void);
int shim_home_scheme_registration_failed(void);

/* cef_shim_core.c — points a cef_string_t at a caller-owned UTF-16 buffer
 * (dtor NULL, no copy); the buffer must outlive the CEF call it is passed
 * to. */
void shim_set_str(cef_string_t* out, const unsigned short* s, int n);

/* shim_download.c - releases remembered download callbacks: those of one
 * closing browser_id (> 0), or all of them (0) before cef_shutdown. Returns the
 * number released. UI thread only. */
int shim_download_release_callbacks(int browser_id);

#include "shim_webmcp.h"
#include "shim_ext.h"
#include "shim_page_access_internal.h"
#include "shim_read_internal.h"

#endif /* CEF_SHIM_INTERNAL_H */
