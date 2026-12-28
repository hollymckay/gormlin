//go:build windows || darwin || linux

/* The main-frame navigation's resource request handler (moved from
 * shim_navigation.c): resource start, redirect and completion receipts, plus
 * the site check while an agent drives (shim_site_resource.c). These
 * run on CEF's IO thread. CEF hands each callback its own reference to every
 * ref-counted argument (request_handler / resource_request_handler cpptoc);
 * browser and frame may be NULL for requests no browser owns. Each callback
 * releases every one once, on every exit (gormlin_bugs:591). */
#include "shim_navigation_private.h"
#include "shim_link_referrer.h"

static void release_resource_args(cef_browser_t* browser, cef_frame_t* frame,
    cef_request_t* request, cef_response_t* response) {
  if (response != NULL) response->base.release(&response->base);
  if (request != NULL) request->base.release(&request->base);
  if (frame != NULL) frame->base.release(&frame->base);
  if (browser != NULL) browser->base.release(&browser->base);
}

static void CEF_CALLBACK on_resource_redirect(
    cef_resource_request_handler_t* self, cef_browser_t* browser,
    cef_frame_t* frame, cef_request_t* request, cef_response_t* response,
    cef_string_t* new_url) {
  nav_resource_handler_t* h = (nav_resource_handler_t*)self;
  int trunc = 0;
  h->url_len = copy_string(new_url, h->url, &trunc);
  h->truncated |= trunc;
  if (h->flags & NAV_FLAG_NAVIGATION)
  emit_native(0, SHIM_NAV_RESOURCE_REDIRECT, h->browser_id, h->request_id,
              0, response != NULL && response->get_status != NULL
                    ? response->get_status(response)
                    : 0,
              h->transition, h->flags | NAV_FLAG_REDIRECT, h->frame_id,
              h->frame_len, h->url, h->url_len, h->truncated);
  release_resource_args(browser, frame, request, response);
}

static int CEF_CALLBACK on_resource_response(
    cef_resource_request_handler_t* self, cef_browser_t* browser,
    cef_frame_t* frame, cef_request_t* request, cef_response_t* response) {
  shim_link_policy_note(((shim_site_handler_t*)self)->site.browser_id, frame, request, response);
  release_resource_args(browser, frame, request, response);
  return 0;
}

static void CEF_CALLBACK on_resource_load_complete(
    cef_resource_request_handler_t* self, cef_browser_t* browser,
    cef_frame_t* frame, cef_request_t* request, cef_response_t* response,
    cef_urlrequest_status_t status, int64_t received_content_length) {
  nav_resource_handler_t* h = (nav_resource_handler_t*)self;
  (void)received_content_length;
  if (h->flags & NAV_FLAG_NAVIGATION)
  emit_native(0, SHIM_NAV_RESOURCE_COMPLETE, h->browser_id, h->request_id,
              (int)status,
              response != NULL && response->get_status != NULL
                  ? response->get_status(response)
                  : 0,
              h->transition, h->flags, h->frame_id, h->frame_len, h->url,
              h->url_len, h->truncated);
  release_resource_args(browser, frame, request, response);
}

static cef_resource_request_handler_t* resource_request_handler(
    cef_browser_t* browser, cef_frame_t* frame, cef_request_t* request,
    int is_navigation, const cef_string_t* initiator) {
  nav_resource_handler_t* h;
  int trunc_frame = 0, trunc_url = 0;
  if (request == NULL || browser == NULL) return NULL;
  if (!is_navigation) return shim_site_handler(browser, frame, is_navigation, initiator);
  /* A subframe has its own header but no top-level navigation receipts. */
  if (!frame_is_main(frame)) {
    shim_site_handler_t* sub = (shim_site_handler_t*)shim_nav_rc_new(sizeof(cef_resource_request_handler_t), sizeof(*sub));
    if (!sub) return NULL;
    shim_site_request_init(sub, browser, SHIM_SITE_FRAME, initiator);
    shim_file_serve(&sub->handler);
    sub->handler.on_resource_response = on_resource_response;
    return &sub->handler;
  }
  int bid = browser_id(browser);
  h = (nav_resource_handler_t*)shim_nav_rc_new(
      sizeof(cef_resource_request_handler_t), sizeof(*h));
  if (h == NULL) return NULL;
  shim_site_request_init(&h->base, browser, SHIM_SITE_NAVIGATION, initiator);
  h->browser_id = bid;
  h->request_id = request->get_identifier != NULL
                      ? request->get_identifier(request)
                      : 0;
  h->transition = request->get_transition_type != NULL
                      ? (int)request->get_transition_type(request)
                      : 0;
  h->flags = NAV_FLAG_MAIN_FRAME | NAV_FLAG_NAVIGATION;
  h->frame_len = frame_copy(frame, h->frame_id, &trunc_frame);
  h->url_len = request->get_url != NULL
                   ? copy_userfree(request->get_url(request), h->url,
                                   &trunc_url)
                   : 0;
  h->truncated = trunc_frame || trunc_url;
  shim_file_serve(&h->base.handler);
  h->base.handler.on_resource_redirect = on_resource_redirect;
  h->base.handler.on_resource_load_complete = on_resource_load_complete;
  h->base.handler.on_resource_response = on_resource_response;
  emit_native(0, SHIM_NAV_RESOURCE_START, h->browser_id, h->request_id, 0,
                0, h->transition, h->flags, h->frame_id, h->frame_len, h->url,
                h->url_len, h->truncated);
  return &h->base.handler;
}

cef_resource_request_handler_t* CEF_CALLBACK shim_nav_resource_request_handler(
    cef_request_handler_t* self, cef_browser_t* browser, cef_frame_t* frame,
    cef_request_t* request, int is_navigation, int is_download,
    const cef_string_t* request_initiator, int* disable_default_handling) {
  (void)self, (void)is_download;
  cef_resource_request_handler_t* handler = NULL;
  if (shim_file_resource_refused(browser, request, is_navigation))
    *disable_default_handling = 1; /* and no handler: CEF cancels the request */
  else
    handler = resource_request_handler(browser, frame, request, is_navigation, request_initiator);
  if (handler == NULL && !*disable_default_handling) handler = shim_file_resource_handler(request);
  release_resource_args(browser, frame, request, NULL);
  return handler;
}
