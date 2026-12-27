//go:build windows || darwin || linux

#include "shim_internal.h"
#include "shim_fetch.h"
#include "shim_fetch_navigation.h"
#include "shim_fetch_prefs.h"
#include "shim_site_policy.h"

extern void goCefMainLoadingEnded(int handle);

/* Windowless agent captures use the same navigation fence as visible tabs.
 * The fetch client has its own load handlers and never uses the page client's
 * commit callback. */
static void shim_fetch_capture_navigation(cef_browser_t* browser, cef_frame_t* frame,
                                          cef_request_t* request, int allow_fetch) {
  shim_slot_t* slot;
  int h;
  if (browser == NULL || frame == NULL || !frame->is_main(frame)) return;
  h = shim_table_find_by_browser_id(browser->get_identifier(browser));
  if (h == 0) return;
  slot = shim_slot_get(h);
  if (slot == NULL) return;
  if (slot->context_kind == SHIM_CONTEXT_AGENT) {
    ++slot->document_revision;
  } else if (allow_fetch && slot->context_kind == SHIM_CONTEXT_FETCH) {
    /* A permitted navigation of a fetch page: the replacement document the
     * page itself asked for. The shim keeps only this exact URL copy, never
     * the request. A request or URL that cannot be read is still forwarded
     * (as NULL): the shim must learn that an unattributable navigation
     * happened. */
    cef_string_userfree_t url = request != NULL ? request->get_url(request) : NULL;
    shim_fetch_allowed(h, url);
    if (url != NULL) p_cef_string_userfree_utf16_free((void*)url);
  }
}

void shim_fetch_capture_committed(cef_browser_t* browser, cef_frame_t* frame, int error,
                                  const cef_string_t* failed_url) {
  shim_fetch_capture_navigation(browser, frame, NULL, 0);
  shim_file_frame_committed(browser, frame, error, failed_url);
}

static int CEF_CALLBACK f_before_browse(cef_request_handler_t* self,
    cef_browser_t* browser, cef_frame_t* frame, cef_request_t* request,
    int user_gesture, int is_redirect) {
  (void)self; (void)user_gesture;
  int refused;
  if (is_redirect) shim_main_navigation_started(browser, frame, request, 1);
  refused = shim_site_request_refused(browser, frame, request, is_redirect) ||
            shim_file_navigation_refused(browser, frame, request);
  if (!refused) shim_fetch_capture_navigation(browser, frame, request, 1);
  if (!refused && !is_redirect) shim_main_navigation_started(browser, frame, request, 0);
  if (request) request->base.release(&request->base);
  if (frame) frame->base.release(&frame->base);
  if (browser) browser->base.release(&browser->base);
  return refused;
}

/* The handle of a main-frame fetch page, or 0. The fetch shim is inert for
 * every other context, so nonfetch pages never pay for its URL copies. */
static int capture_fetch_handle(cef_browser_t* browser, cef_frame_t* frame) {
  shim_slot_t* slot;
  int h;
  if (browser == NULL || frame == NULL || !frame->is_main(frame)) return 0;
  h = shim_table_find_by_browser_id(browser->get_identifier(browser));
  if (h == 0) return 0;
  slot = shim_slot_get(h);
  return (slot != NULL && slot->context_kind == SHIM_CONTEXT_FETCH) ? h : 0;
}

static void CEF_CALLBACK f_load_start(cef_load_handler_t* self,
    cef_browser_t* browser, cef_frame_t* frame, cef_transition_type_t transition) {
  int h;
  (void)self; (void)transition;
  h = capture_fetch_handle(browser, frame);
  if (h != 0) {
    /* The fetch browser starts on about:blank; that start is not the page
     * the caller asked for, so the caller filters the placeholder. */
    cef_string_userfree_t url = frame->get_url(frame);
    if (!shim_fetch_placeholder_url(h, url)) shim_fetch_started(h, url);
    if (url != NULL) p_cef_string_userfree_utf16_free((void*)url);
  }
  shim_fetch_capture_committed(browser, frame, 0, NULL);
  if (frame) frame->base.release(&frame->base);
  if (browser) browser->base.release(&browser->base);
}

/* The end of every navigation, also one that brought no document. */
static void CEF_CALLBACK f_loading_state(cef_load_handler_t* self,
    cef_browser_t* browser, int is_loading, int can_go_back, int can_go_forward) {
  (void)self; (void)can_go_back; (void)can_go_forward;
  if (!is_loading && browser != NULL) {
    int h = shim_table_find_by_browser_id(browser->get_identifier(browser));
    shim_fetch_loading_ended(h);
    goCefMainLoadingEnded(h);
  }
  if (browser) browser->base.release(&browser->base);
}

static cef_resource_request_handler_t* CEF_CALLBACK f_resource_request(
    cef_request_handler_t* self, cef_browser_t* browser, cef_frame_t* frame,
    cef_request_t* request, int is_navigation, int is_download,
    const cef_string_t* request_initiator, int* disable_default_handling) {
  (void)self; (void)is_download;
  cef_resource_request_handler_t* handler = NULL;
  if (shim_file_resource_refused(browser, request, is_navigation)) *disable_default_handling = 1;
  else handler = shim_site_handler(browser, frame, is_navigation, request_initiator);
  if (handler == NULL && !*disable_default_handling) handler = shim_file_resource_handler(request);
  if (request) request->base.release(&request->base);
  if (frame) frame->base.release(&frame->base);
  if (browser) browser->base.release(&browser->base);
  return handler; /* NULL: the request context's own handler, if any, is asked next */
}

void shim_fetch_capture_hooks(cef_load_handler_t* load, cef_request_handler_t* request) {
  load->on_load_start = f_load_start;
  load->on_loading_state_change = f_loading_state;
  request->on_before_browse = f_before_browse;
  request->get_resource_request_handler = f_resource_request;
}
