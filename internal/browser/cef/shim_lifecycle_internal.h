#ifndef GORMLIN_SHIM_LIFECYCLE_INTERNAL_H
#define GORMLIN_SHIM_LIFECYCLE_INTERNAL_H
#include "shim_lifecycle.h"
#include "include/capi/cef_cookie_capi.h"

static inline LONG shim_life_atomic_load(LONG* p) {
#if defined(_WIN32)
 return InterlockedCompareExchange(p,0,0);
#else
 return __atomic_load_n(p,__ATOMIC_ACQUIRE);
#endif
}
static inline void shim_life_atomic_store(LONG* p,LONG value) {
#if defined(_WIN32)
 InterlockedExchange(p,value);
#else
 __atomic_store_n(p,value,__ATOMIC_RELEASE);
#endif
}

// Projection storage is part of the exact reservation, not a second capped
// table or a fallible allocation after CEF has already admitted DevTools.
typedef struct {
 uint64_t key;
 int browser_id, opener_browser_id, opener_handle, closing;
 int withheld; /* no close to report: a Secure popup that failed the capture gate was reported refused, a kept one closed */
 cef_browser_t* browser; /* owned until popup BeforeClose projection clears */
 void* frame; /* independent WindowToken owns actual native destruction */
} shim_popup_projection_t;

typedef struct shim_lifecycle_browser {
 struct shim_lifecycle_browser* next;
 struct shim_lifecycle_browser* fallback_next;
 uint64_t epoch, token, profile, close_attempt,join_attempt,window_token,root_window_token;
 int window_bound,root_window_bound,is_shell;
 int handle, kind, browser_id, opener_id, popup_id;
 int created, retired, adopted, closing, declined, presented,close_on_created,popup_capacity_reserved;
 int signout_close_error;
 int forced_close; /* a sign-out's forced profile retirement owns this close: no page may decline it */
 /* forced: the close in progress skips beforeunload (shim_lifecycle_close). */
 int forced;
 uint64_t stop_asked; /* when the close first had a windowless page stop loading (shim_lifecycle_close) */
 /* shim_download_keep.c. leaving: its page gives way to about:blank, closing is set too. kept: off the screen and
  * closed for Go, alive for its download. download_placed: Go was told of its first download. */
 int leaving, kept, download_placed;
 const char* link_policy; /* shim_link_referrer.c: the referrer policy its document came with */
 int attached, showed_nothing; /* shim_download_keep.c: its page has a renderer; its document was read and was empty */
 int download_form; /* shim_download.c: the download on its way answers a form (POST) */
 int operator_close; /* the operator closed this popup's window; read with closing */
 /* Secure DevTools on Windows/Linux is a child of a Gormlin-owned frame. */
 int secure_devtools;
 uintptr_t devtools_frame;
 uint64_t popup_started;
 shim_popup_projection_t popup;
 LONG envelope_released;
 /* shim_webrtc_browser.c: no page has loaded; one is on its way. */
 int rtc_fresh, rtc_navigating;
#if defined(__APPLE__)
 /* A popup's view, owned here from the opener's view callback until
  * on_after_created, which CEF calls next (shim_mac_popup_window_darwin.m). */
 struct _cef_browser_view_t* popup_view;
 int popup_is_devtools;
 int popup_width, popup_height; /* what the page asked for, 0: nothing */
 int popup_x, popup_y, popup_x_set, popup_y_set;
#endif
 cef_browser_t* browser; /* census owner until BeforeClose epilogue */
} shim_lifecycle_browser_t;

extern uint64_t shim_lifecycle_epoch, shim_lifecycle_attempt;
extern int shim_lifecycle_phase, shim_lifecycle_shell_permitted;
extern shim_lifecycle_browser_t* shim_lifecycle_browsers;
extern unsigned int shim_lifecycle_callbacks;
extern void goCefLifecycleWake(unsigned long long epoch);
extern void goCefInitializeEntering(unsigned long long epoch);
extern void goCefLifecycleNativeEntering(unsigned long long epoch,unsigned long long attempt);
extern void goCefLifecycleBrowser(unsigned long long epoch, unsigned long long key,
 int handle, int browser_id, int kind, int opener_id, unsigned long long profile,
 unsigned long long attempt, int state);

int shim_private_popup_admitted(shim_lifecycle_browser_t* opener, cef_browser_t* browser,
 const cef_string_t* url, cef_window_open_disposition_t disposition);
void shim_private_popup_refused(int handle, const cef_string_t* url, const char* cause);
int shim_private_popup_adopt(shim_lifecycle_browser_t* entry, cef_browser_t* browser);
long long shim_private_popup_elapsed(cef_browser_t* browser);
void shim_private_popup_fail_created(shim_lifecycle_browser_t* entry,
 cef_browser_t* browser, const char* cause);
void shim_lifecycle_changed(void);
int shim_page_profile_show_allowed(int handle);
void shim_secure_surface_receipt(char* surface, char* cause, char* effect, uint64_t generation, int browser_id, int native_error);
void shim_lifecycle_native_reservation_failed(void);
void shim_lifecycle_native_reservation_settled(void);
void shim_lifecycle_poll_windows(void);
#if defined(_WIN32) || defined(__linux__)
int shim_devtools_quarantine_ready(void);
void shim_devtools_stop(void);
cef_client_t* shim_devtools_quarantine_client(void);
void shim_devtools_poll(void);
void shim_devtools_prepare(shim_lifecycle_browser_t* entry, shim_lifecycle_browser_t* opener, cef_window_info_t* wi);
void shim_devtools_present(shim_lifecycle_browser_t* entry, uintptr_t child);
void shim_devtools_release(shim_lifecycle_browser_t* entry);
void shim_devtools_reject(shim_lifecycle_browser_t* entry, const char* cause, int error);
uintptr_t shim_devtools_frame_create(shim_lifecycle_browser_t* entry, int* error);
void shim_devtools_child_info(cef_window_info_t* wi, uintptr_t frame);
void shim_devtools_platform_poll(void);
#endif
int shim_lifecycle_command_fenced(cef_browser_t* browser,int command);
int shim_devtools_command(int command);
shim_lifecycle_browser_t* shim_lifecycle_reserve(int handle, int kind,
 uint64_t profile, int opener_id, int popup_id);
shim_lifecycle_browser_t* shim_lifecycle_reserve_native(int kind,uint64_t profile,int opener_id);
shim_lifecycle_browser_t* shim_lifecycle_find(uint64_t token);
shim_lifecycle_browser_t* shim_lifecycle_find_browser(cef_browser_t* browser);
void shim_lifecycle_created(shim_lifecycle_browser_t* entry, cef_browser_t* browser);
void shim_lifecycle_adopted(cef_browser_t* browser, int handle);
void shim_lifecycle_presented(cef_browser_t* browser);
/* Tells Go the browser is closed; it stays in the census until it is. */
void shim_lifecycle_kept(shim_lifecycle_browser_t* entry);
void shim_lifecycle_bind_browser_window(shim_lifecycle_browser_t* entry);
cef_client_t* shim_lifecycle_client_for(cef_client_t* backing,int handle,int kind);
void shim_lifecycle_before_close(cef_browser_t* browser);
void shim_lifecycle_declined(uint64_t key, uint64_t attempt);
/* 1 while a close the operator asked for on the popup's own window is in progress. */
int shim_lifecycle_operator_closing(const shim_lifecycle_browser_t* entry);
void shim_lifecycle_popup_aborted(int opener_id, int popup_id);
int shim_lifecycle_popup_id(cef_browser_t* browser);
uint64_t shim_lifecycle_close_attempt(cef_browser_t* browser);
/* Lifespan hooks on backing borrow browser/frame arguments from this proxy.
 * Replacing popup client/extra-info consumes the old reference at assignment;
 * the proxy consumes unchanged by-ref inputs after the backing hook returns.
 * Other handler callbacks and process-message callbacks consume CEF transfers.
 * The backing client and its lifespan handler are retained independently. */
cef_client_t* shim_lifecycle_client(cef_client_t* backing, shim_lifecycle_browser_t* entry);
#if defined(__APPLE__)
/* The reservation of a browser whose on_after_created is still to come, else NULL. */
shim_lifecycle_browser_t* shim_lifecycle_reservation(cef_browser_t* browser);
#endif
void shim_lifecycle_envelope_released(shim_lifecycle_browser_t* entry);
shim_lifecycle_browser_t* shim_lifecycle_popup_scope_enter(shim_lifecycle_browser_t* entry);
void shim_lifecycle_popup_scope_leave(shim_lifecycle_browser_t* previous);
int shim_lifecycle_popup_capacity_reserve_current(void);
unsigned int shim_lifecycle_popup_capacity_count(void);
uint64_t shim_lifecycle_secure_generation(void);
cef_request_context_t* shim_profile_context_acquire(uint64_t epoch,uint64_t generation);
cef_request_context_t* shim_profile_context_borrow(uint64_t epoch,uint64_t generation);
cef_cookie_manager_t* shim_profile_cookie_manager(uint64_t operation);
void* shim_profile_handler_owner(uint64_t generation);
void shim_profile_handler_ready(void* owner,int success);
void shim_profile_handler_destroyed(void* owner);
int shim_profile_admits_creation(uint64_t generation);
unsigned int shim_profile_application_leases(void);
int shim_home_secure_unregister_exact(cef_request_context_t* context);
cef_request_context_t* shim_context_create_profile(
 const cef_request_context_settings_t* settings,int kind,uint64_t generation);

#endif
