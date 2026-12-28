//go:build windows || darwin || linux

#include "shim_internal.h"
#include "shim_link_referrer.h"
#include "shim_utf16.h"
#include "include/capi/cef_task_capi.h"

/* Shift+click on a link: a window of its own, as in every browser. The page has
 * no part in it: the window has no window.opener, and the popup blocker is not
 * asked. It stands in the same window as a page's popup and is tracked like one
 * (shim_popup.c), but it stays when the tab it came from closes. */

#define LINK_WINDOW_W 1000
#define LINK_WINDOW_H 720

#if defined(__APPLE__)
int shim_mac_link_window_create(shim_lifecycle_browser_t* entry, cef_client_t* client,
    const cef_string_t* url, const cef_browser_settings_t* settings,
    cef_dictionary_value_t* extra, cef_request_context_t* context);
#endif

static void refused(int handle, int opener_id, int popup_id, const cef_string_t* url) {
  shim_popup_frame_abort(opener_id, popup_id, 0);
  shim_popup_request_drop(opener_id, popup_id, 0);
  shim_emit_event(handle, SHIM_EV_POPUP_REFUSED, url, (int)shim_lifecycle_popup_capacity_count());
}

static void open_window(shim_lifecycle_browser_t* from, const cef_string_t* url, int ticket) {
  static int count;
  int opener_id = from->browser_id, popup_id = SHIM_LINK_WINDOW_ID | (++count & (SHIM_LINK_WINDOW_ID - 1));
  int handle = shim_table_find_by_browser_id(opener_id);
  if (handle == 0) handle = shim_popup_opener_handle(opener_id);
  cef_request_context_t* context = shim_context_for_kind(from->kind);
  shim_lifecycle_browser_t* e = context
      ? shim_lifecycle_reserve(0, from->kind, from->profile, opener_id, popup_id) : NULL;
  if (e == NULL) { refused(handle, opener_id, popup_id, url); return; }
  uint64_t token = e->token, window = shim_lifecycle_window_reserve(SHIM_WINDOW_POPUP);
  cef_client_t* client = window ? shim_lifecycle_client(shim_client(), e) : NULL;
  if (client == NULL) {
    if (window) shim_lifecycle_window_retire(window);
    shim_lifecycle_envelope_released(e);
    refused(handle, opener_id, popup_id, url);
    return;
  }
#if defined(_WIN32)
  e->root_window_token = window;
#else
  e->window_token = window;
#endif
  shim_lifecycle_window_profile(window, e->profile);
  shim_emit_event(handle, SHIM_EV_POPUP_REQUESTED, url,
                  popup_id | (1 << 20) | ((int)CEF_WOD_NEW_WINDOW << 23));
  shim_popup_request_note(opener_id, handle, popup_id, url);
  cef_dictionary_value_t* extra = shim_kind_is_host_readable(e->kind)
      ? shim_webmcp_extra_info(WEBMCP_KIND_PAGE) : NULL;
  cef_browser_settings_t settings;
  memset(&settings, 0, sizeof(settings));
  settings.size = sizeof(settings);
  settings.background_color = 0xFFFFFFFF; /* web default canvas */
  int made = 0;
  cef_string_t blank; /* the link is loaded once the browser stands, with its referrer */
  shim_set_str(&blank, SHIM_UTF16_LITERAL("about:blank"), 11);
#if defined(__APPLE__)
  e->popup_width = LINK_WINDOW_W;
  e->popup_height = LINK_WINDOW_H;
  context->base.base.add_ref(&context->base.base);
  made = shim_mac_link_window_create(e, client, &blank, &settings, extra, context);
#else
  cef_popup_features_t size;
  cef_window_info_t wi;
  unsigned int error = 0;
  memset(&size, 0, sizeof(size));
  memset(&wi, 0, sizeof(wi));
  wi.size = sizeof(wi);
  size.width = LINK_WINDOW_W;
  size.height = LINK_WINDOW_H;
  size.widthSet = size.heightSet = 1;
  if (shim_popup_frame_prepare(handle, opener_id, popup_id, &size, &wi, &error)) {
    context->base.base.add_ref(&context->base.base);
    cef_browser_t* browser = p_cef_browser_host_create_browser_sync(&wi, client, &blank, &settings, extra, context);
    made = browser != NULL;
    if (browser) browser->base.release(&browser->base);
  } else {
    client->base.release(&client->base);
    if (extra) extra->base.release(&extra->base);
  }
#endif
  if (!made) {
    refused(handle, opener_id, popup_id, url);
    shim_lifecycle_popup_aborted(opener_id, popup_id);
  } else if ((e = shim_lifecycle_find(token)) != NULL && e->browser != NULL) {
    shim_link_referrer_load(e->browser, url, ticket);
  }
}

typedef struct {
  cef_task_t api;
  uint64_t from;
  int length, ticket;
  unsigned short* url;
} link_task_t;

static void CEF_CALLBACK link_window(cef_task_t* self) {
  link_task_t* task = (link_task_t*)self;
  shim_lifecycle_browser_t* from = shim_lifecycle_find(task->from);
  cef_string_t url;
  shim_set_str(&url, task->url, task->length);
  if (from != NULL && !from->retired && shim_lifecycle_admits_creation()) open_window(from, &url, task->ticket);
  free(task->url);
  task->url = NULL;
}

/* 1 when the window will be made, on the next turn: not from inside the click's own callback. */
int shim_link_window_open(cef_browser_t* browser, const cef_string_t* url, int ticket) {
  shim_lifecycle_browser_t* from = shim_lifecycle_find_browser(browser);
  if (from == NULL || url == NULL || url->length == 0 || p_cef_post_task == NULL) return 0;
  link_task_t* task = (link_task_t*)shim_nav_rc_new(sizeof(cef_task_t), sizeof(*task));
  unsigned short* copy = task ? malloc(url->length * sizeof(*copy)) : NULL;
  if (copy == NULL) return 0;
  memcpy(copy, url->str, url->length * sizeof(*copy));
  task->api.execute = link_window;
  task->from = from->token;
  task->length = (int)url->length;
  task->ticket = ticket;
  task->url = copy;
  return p_cef_post_task(TID_UI, &task->api); /* CEF adopts the task's reference */
}