//go:build windows || darwin || linux

/* The load handler shared by every page and shell browser: loading state,
 * load start/end/error. CEF hands each callback its own reference to browser
 * and frame (libcef_dll/cpptoc/load_handler_cpptoc.cc wraps them per call), so
 * each callback releases both once, on every exit (gormlin_bugs:591;
 * CALLBACK_REFS.md lists every callback's arguments). */

#include "shim_internal.h"
#include "shim_webrtc.h"
#include "shim_presentation_trace.h"
#include "shim_link_referrer.h"

extern void goCefMainLoadingEnded(int handle);

static void release_load_args(cef_browser_t* browser, cef_frame_t* frame) {
  if (frame != NULL) frame->base.release(&frame->base);
  if (browser != NULL) browser->base.release(&browser->base);
}

/* CEF reports this before OnLoadStart and after LoadError/LoadEnd, including
 * precommit failures and cancellations. Pack the three native booleans into
 * aux so the existing Go event ABI stays bounded and body-free. */
void CEF_CALLBACK shim_on_loading_state_change(cef_load_handler_t* self,
                                               cef_browser_t* browser,
                                               int is_loading,
                                               int can_go_back,
                                               int can_go_forward) {
  (void)self;
  int handle = shim_table_find_by_browser_id(browser->get_identifier(browser));
  if (!is_loading) shim_rtc_loaded(browser);
  if (!is_loading) goCefMainLoadingEnded(handle);
  if (handle != 0) {
    int flags = (is_loading ? 1 : 0) | (can_go_back ? 2 : 0) |
                (can_go_forward ? 4 : 0);
    shim_emit_event(handle, SHIM_EV_LOADING_STATE, NULL, flags);
  }
  release_load_args(browser, NULL);
}

static void CEF_CALLBACK on_load_end(cef_load_handler_t* self,
                                     cef_browser_t* browser, cef_frame_t* frame,
                                     int httpStatusCode) {
  int h;
  (void)self;
  if (frame == NULL || !frame->is_main(frame)) goto done;
  h = shim_table_find_by_browser_id(browser->get_identifier(browser));
  shim_page_canvas_load_end(browser, frame);
  if (h != 0) shim_emit_event(h, SHIM_EV_LOADEND, NULL, httpStatusCode);
  if (h != 0) shim_ext_load_end(browser, frame, h);
done:
  release_load_args(browser, frame);
}

static void CEF_CALLBACK on_load_start(cef_load_handler_t* self,
                                       cef_browser_t* browser, cef_frame_t* frame,
                                       cef_transition_type_t transitionType) {
  int h;
  (void)self;
  shim_file_frame_committed(browser, frame, 0, NULL);
  if (frame) shim_link_policy_page(browser, frame, transitionType);
  if (frame == NULL || !frame->is_main(frame)) goto done;
  shim_page_canvas_apply(browser, frame);
  h = shim_table_find_by_browser_id(browser->get_identifier(browser));
  if (h != 0) shim_emit_event(h, SHIM_EV_LOADSTART, NULL, 0);
  if (h != 0) {
    shim_native_document_commit(h, browser, frame, transitionType);
    shim_presentation_event(SHIM_PRESENTATION_NAVIGATION_COMMIT, h);
  }
done:
  release_load_args(browser, frame);
}

static void CEF_CALLBACK on_load_error(cef_load_handler_t* self,
                                       cef_browser_t* browser,
                                       cef_frame_t* frame,
                                       cef_errorcode_t errorCode,
                                       const cef_string_t* errorText,
                                       const cef_string_t* failedUrl) {
  int h;
  (void)self;
  shim_file_frame_committed(browser, frame, (int)errorCode, failedUrl);
  if (frame == NULL || !frame->is_main(frame)) goto done;
  h = shim_table_find_by_browser_id(browser->get_identifier(browser));
  if (h != 0) shim_ext_load_error(h, (int)errorCode, errorText);
  if (h != 0) shim_emit_event(h, SHIM_EV_LOADERROR, failedUrl, (int)errorCode);
  if (h != 0) shim_native_document_error(h, browser, frame, errorCode,
                                         failedUrl);
done:
  release_load_args(browser, frame);
}

void shim_load_install(cef_load_handler_t* load) {
  load->on_load_end = on_load_end;
  load->on_loading_state_change = shim_on_loading_state_change;
  load->on_load_start = on_load_start;
  load->on_load_error = on_load_error;
}
