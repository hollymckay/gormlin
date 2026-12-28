#ifndef CEF_SHIM_PAGE_ACCESS_INTERNAL_H
#define CEF_SHIM_PAGE_ACCESS_INTERNAL_H

/* Included at the end of shim_internal.h. */

/* shim_popup.c: page popups tracked against their opener. */
int shim_popup_has_frame(int browser_id);
void shim_popup_install(cef_life_span_handler_t* lifespan);
int shim_popup_after_created(cef_browser_t* browser);
/* Cancels the browser's open permission requests and closes its popups. */
void shim_page_access_browser_closing(cef_browser_t* browser);
/* The same for a browser that is kept for its download; a popup is reported closed (shim_download_keep.c). */
void shim_page_access_browser_kept(cef_browser_t* browser);
void shim_popup_address(cef_browser_t* browser, const cef_string_t* url);
void shim_popup_title(cef_browser_t* browser, const cef_string_t* title);
int shim_popup_tracked(int browser_id);
int shim_popup_opener_handle(int browser_id);
/* The page kind a tab popup of this opener tab runs in: its opener's profile. */
int shim_popup_opener_kind(int opener_handle);
void shim_popup_close_all(void);
/* shim_app_link.c: 1 when a popup's target is another application's link; it
 * is offered on the opener's tab and the popup is not created. */
int shim_app_link_popup_kept(cef_browser_t* opener, int opener_handle,
                             const cef_string_t* target_url, int user_gesture);
/* shim_popup_history.c: SHIM_POPUP_HISTORY_* (shim_page_access.h). */
int shim_popup_history(cef_browser_t* browser);
/* The same of any browser, popup or not: never NONE. */
int shim_page_history(cef_browser_t* browser);
/* about:blank, with or without a query or fragment, or no address at all. */
int shim_url_is_blank(const cef_string_t* url);

/* shim_popup_request.c: an allowed popup's target origin and path until it opens. */
#define SHIM_POPUP_URL_CAP 2048
int shim_popup_request_note(int opener_id, int opener_handle, int popup_id,
                            const cef_string_t* url);
int shim_popup_request_take(int opener_id, int popup_id, unsigned short* out);
void shim_popup_request_drop(int opener_id, int popup_id, int opener_handle);

enum { SHIM_POPUP_FRAME_REFUSED = 0, SHIM_POPUP_FRAME_SHOWN = 1, SHIM_POPUP_FRAME_FENCED = 2 };

/* Popup frames (shim_popup_frame_windows.c); other platforms keep CEF's default.
 * prepare returns 0, cause in *win32_error, when the popup must be refused.
 * adopt sets *popup_id to the matched frame's request (-1 when none) and
 * returns the frame still hidden. show then shows it, or returns 0 when a
 * Secure popup's frame failed the capture gate before or during the show:
 * the frame stays hidden and the caller retires the popup. */
#if defined(_WIN32)
int shim_popup_frame_prepare(int opener_handle, int opener_id, int popup_id,
    const cef_popup_features_t* features, cef_window_info_t* window_info,
    unsigned int* win32_error);
void* shim_popup_frame_adopt(cef_browser_t* browser, int opener_handle, int opener_id,
    int* popup_id);
/* shim_popup_frame_show's answers. FENCED: the frame's profile may not show
 * now (the sign-out show gate); it stays hidden and that profile's forced
 * retirement closes it, so it is neither opened nor a capture refusal. */
int shim_popup_frame_show(void* frame, cef_browser_t* browser, int opener_handle);
void shim_popup_frame_title(void* frame, const cef_string_t* title);
void shim_popup_frame_release(void* frame);
void shim_popup_frame_abort(int opener_id, int popup_id, int opener_handle);
int shim_popup_frame_close_requested(void* frame, int may_request);
#else
static inline int shim_popup_frame_prepare(int opener_handle, int opener_id, int popup_id,
    const cef_popup_features_t* features, cef_window_info_t* window_info,
    unsigned int* win32_error) {
  (void)opener_handle; (void)opener_id; (void)popup_id; (void)features;
  (void)window_info; (void)win32_error;
  return 1;
}
static inline void* shim_popup_frame_adopt(cef_browser_t* b, int h, int o, int* popup_id) {
  (void)b; (void)h; (void)o; (void)popup_id;
  return NULL;
}
static inline int shim_popup_frame_show(void* f, cef_browser_t* b, int h) {
  (void)f; (void)b; (void)h;
  return SHIM_POPUP_FRAME_SHOWN;
}
static inline void shim_popup_frame_title(void* f, const cef_string_t* t) { (void)f; (void)t; }
static inline void shim_popup_frame_release(void* f) { (void)f; }
static inline void shim_popup_frame_abort(int o, int p, int h) { (void)o; (void)p; (void)h; }
#endif

/* Tab-disposition popups adopted as Gormlin tabs (shim_popup_tab_windows.c on
 * Windows and shim_popup_tab_darwin.m on the Mac). */
#if defined(_WIN32) || defined(__APPLE__)
#define SHIM_POPUP_TABS 1
int shim_popup_tab_prepare(int opener_handle, int opener_id, int popup_id, int disposition,
    cef_window_info_t* window_info, cef_dictionary_value_t** extra_info);
int shim_popup_tab_reserved(int opener_id,int popup_id);
int shim_popup_tab_adopt(cef_browser_t* browser, int opener_id);
void shim_popup_tab_abort(int opener_id, int popup_id);
unsigned long long shim_popup_frame_oldest(int opener_id); /* seq, 0 when none */
unsigned long long shim_popup_seq_next(void);
#else
#define SHIM_POPUP_TABS 0
static inline int shim_popup_tab_prepare(int h, int o, int p, int d, cef_window_info_t* w,
    cef_dictionary_value_t** e) {
  (void)h; (void)o; (void)p; (void)d; (void)w; (void)e;
  return 0;
}
static inline int shim_popup_tab_reserved(int o, int p) { (void)o; (void)p; return 0; }
static inline int shim_popup_tab_adopt(cef_browser_t* b, int o) { (void)b; (void)o; return 0; }
static inline void shim_popup_tab_abort(int o, int p) { (void)o; (void)p; }
#endif
#include "shim_page_canvas.h"

/* shim_page_permission.c: deferred web-page permission requests. */
int shim_page_permission_request(cef_browser_t* browser, int handle,
    int popup, int media, uint64_t prompt_id, const cef_string_t* origin,
    uint32_t requested, void* callback);
void shim_page_permission_withdraw_prompt(cef_browser_t* browser,
    uint64_t prompt_id, int result);
void shim_page_permission_browser_closed(int browser_id);
/* shim_jsdialog.c: page JavaScript dialogs held for the shell. */
void shim_jsdialog_browser_closed(int browser_id);
int shim_jsdialog_leave_open(int browser_id); /* the page asks Leave or Stay and has no answer yet */
/* A tab page's beforeunload prompt (Leave this page?) was raised, or the person
 * declined it (Stay). A quit waiting on the pages lets that page be shown while
 * it asks, and a Stay cancels the quit. Per system: shim_page_close_windows.c,
 * shim_linux_lifecycle.c, shim_view_ops_darwin.c. */
void shim_page_close_prompt_raised(int handle);
void shim_page_close_declined(int handle);
/* A main-frame navigation ends the browser's Allow-once grants. */
void shim_page_permission_navigation(int browser_id);

#include "shim_page_permission_target.h"

/* shim_page_permission_sweep.c: libcef string-list exports for preference keys. */
typedef size_t (*fp_string_list_size_t)(cef_string_list_t);
typedef int (*fp_string_list_value_t)(cef_string_list_t, size_t, cef_string_t*);
extern fp_string_list_size_t p_cef_string_list_size;
extern fp_string_list_value_t p_cef_string_list_value;

#endif
