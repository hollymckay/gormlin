//go:build windows || darwin || linux

#include "shim_internal.h"
#include "shim_webrtc.h"

#define POPUP_MAX 16

static int popup_count(void) { return (int)shim_lifecycle_popup_capacity_count(); }

/* CEF creates a popup in its opener's request context; a secure tab's popups
 * are therefore secure. Unknown openers read as content, and the Go adoption
 * readback refuses any tab whose actual context differs. */
int shim_popup_opener_kind(int opener_handle) {
  shim_slot_t* slot = opener_handle != 0 ? shim_slot_get(opener_handle) : NULL;
  return slot != NULL && shim_kind_is_page(slot->context_kind) ? slot->context_kind
                                                                : SHIM_CONTEXT_CONTENT;
}

static int opener_tab_handle(int opener_browser_id) {
  int h = shim_table_find_by_browser_id(opener_browser_id);
  return h != 0 ? h : shim_popup_opener_handle(opener_browser_id);
}

/* A windowed page tab, or a popup already in a Gormlin frame: its popups get
 * a frame too. The shell is Views-hosted, where CEF ignores window_info. */
static int frames_popups(int opener_browser_id) {
  int h = shim_table_find_by_browser_id(opener_browser_id);
  shim_slot_t* slot = h != 0 ? shim_slot_get(h) : NULL;
  if (slot != NULL) return shim_kind_is_page(slot->context_kind) && slot->view == NULL;
  return shim_popup_has_frame(opener_browser_id);
}

/* The kind of page a browser shows: its tab's, or for a window that has none open its own. 0: no page. */
int shim_page_kind(cef_browser_t* browser, int handle) {
  shim_slot_t* slot = handle != 0 ? shim_slot_get(handle) : NULL;
  shim_lifecycle_browser_t* e = handle == 0 && browser != NULL ? shim_lifecycle_find_browser(browser) : NULL;
  int kind = slot != NULL ? slot->context_kind : e != NULL && e->popup.browser != NULL ? e->kind : 0;
  return shim_kind_is_page(kind) && !(handle != 0 && shim_ext_is_control(handle)) ? kind : 0;
}

/* A tab disposition from a page tab, or from a window that shows a page. A window
 * the page gives a size (a sign-in) is a small window, as in every browser. */
static int popup_as_tab(cef_browser_t* browser, int handle, cef_window_open_disposition_t disposition) {
  int kind = shim_page_kind(browser, handle);
  if (kind == 0) return 0;
  return kind == SHIM_CONTEXT_PRIVATE ||
      disposition == CEF_WOD_NEW_FOREGROUND_TAB || disposition == CEF_WOD_NEW_BACKGROUND_TAB;
}

static int CEF_CALLBACK on_before_popup(
    cef_life_span_handler_t* self, cef_browser_t* browser, cef_frame_t* frame,
    int popup_id, const cef_string_t* target_url,
    const cef_string_t* target_frame_name,
    cef_window_open_disposition_t target_disposition, int user_gesture,
    const cef_popup_features_t* features, cef_window_info_t* window_info,
    cef_client_t** client, cef_browser_settings_t* settings,
    cef_dictionary_value_t** extra_info, int* no_javascript_access) {
  int opener = browser != NULL ? browser->get_identifier(browser) : -1;
  int handle = opener_tab_handle(opener);
  int no_js = no_javascript_access != NULL && *no_javascript_access != 0;
  int as_tab = popup_as_tab(browser, handle, target_disposition);
  unsigned int frame_error = 0;
  (void)self; (void)frame; (void)target_frame_name; (void)client;
  /* aux: popup id (20 bits), gesture, no_javascript_access, as_tab, disposition. */
  int aux = (popup_id & 0xfffff) | ((user_gesture ? 1 : 0) << 20) | (no_js << 21) |
            (as_tab << 22) | (((int)target_disposition & 0x3f) << 23);
  /* Another application's link opens no tab or window, whatever the cap:
   * it is offered on the opener's tab like a same-tab link. */
  if ((shim_popup_opener_kind(handle) != SHIM_CONTEXT_PRIVATE &&
       shim_app_link_popup_kept(browser, handle, target_url, user_gesture)) ||
      shim_file_url_refused(browser, target_url, SHIM_FILE_POPUP)) return 1;
  if (!as_tab && (popup_count() >= POPUP_MAX || !shim_lifecycle_popup_capacity_reserve_current())) {
    shim_emit_event(handle, SHIM_EV_POPUP_REFUSED, target_url, popup_count());
    return 1;
  }
  shim_emit_event(handle, SHIM_EV_POPUP_REQUESTED, target_url, aux);
  /* A tab is created at the stage; refusals carry their own receipt. */
  if (as_tab && !shim_popup_tab_prepare(handle, opener, popup_id, (int)target_disposition,
                                        window_info, extra_info))
    return 1;
  /* A popup gets Gormlin's frame when its opener is window-hosted. Views-hosted
   * Secure popups use Chromium's native window with the transient capture gate. */
  int needs_frame = !as_tab && frames_popups(opener);
#if defined(_WIN32)
  shim_lifecycle_browser_t* source = shim_lifecycle_find_browser(browser);
#endif
  if (needs_frame &&
      !shim_popup_frame_prepare(handle, opener, popup_id, features, window_info, &frame_error)) {
#if defined(_WIN32)
    if (source && source->profile)
      shim_secure_surface_receipt("popup_window", "native_frame_unavailable", "creation_refused",
                                  source->profile, opener, (int)frame_error);
#endif
    shim_emit_event(handle, SHIM_EV_POPUP_REFUSED, target_url, -(int)(frame_error & 0x7fffffff) - 1);
    return 1;
  }
  shim_popup_request_note(opener, handle, popup_id, target_url);
  shim_rtc_popup(browser, extra_info);
  if (settings != NULL) settings->background_color = 0xFFFFFFFF; /* web default canvas */
  /* Only a popup adopted as a tab has the address-bar badge; a framed or
   * default popup window keeps Chrome's transient zoom bubble. */
  if (settings != NULL && as_tab) shim_page_no_zoom_bubble(settings);
  return 0;
}

static void CEF_CALLBACK on_before_popup_aborted(
    cef_life_span_handler_t* self, cef_browser_t* browser, int popup_id) {
  int opener = browser != NULL ? browser->get_identifier(browser) : -1;
  (void)self;
  shim_popup_frame_abort(opener, popup_id, 0);
  shim_popup_tab_abort(opener, popup_id);
  shim_popup_request_drop(opener, popup_id, 0);
  shim_emit_event(opener_tab_handle(opener), SHIM_EV_POPUP_ABORTED, NULL, popup_id);
}

void shim_popup_install(cef_life_span_handler_t* lifespan) {
  lifespan->on_before_popup = on_before_popup;
  lifespan->on_before_popup_aborted = on_before_popup_aborted;
}
