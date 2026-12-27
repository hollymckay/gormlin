//go:build windows || darwin || linux

#include "shim_internal.h"
#include "shim_read_render_private.h"
#include "shim_page_frames.h"

extern void goCefPageFrames(int handle, const unsigned short* request, int length);

int shim_page_frames_request(int handle, const unsigned short* request, int length) {
  shim_slot_t* slot = shim_slot_get(handle);
  cef_browser_t* browser = shim_table_get(handle);
  cef_frame_t* frame;
  cef_process_message_t* message;
  cef_list_value_t* list;
  int sent = 0;
  if (slot == NULL || browser == NULL || !shim_kind_is_host_readable(slot->context_kind)) return 0;
  frame = browser->get_main_frame(browser);
  message = frame != NULL ? shim_read_message("gormlin.frames.request.v1", 1) : NULL;
  list = message != NULL ? message->get_argument_list(message) : NULL;
  if (list != NULL && shim_read_set_text(list, 0, request, length)) {
    list->base.release(&list->base);
    list = NULL;
    frame->send_process_message(frame, PID_RENDERER, message);
    message = NULL; /* handed over */
    sent = 1;
  }
  if (list != NULL) list->base.release(&list->base);
  if (message != NULL) message->base.release(&message->base);
  if (frame != NULL) frame->base.release(&frame->base);
  return sent;
}

int shim_page_frames_browser_message(cef_browser_t* browser, cef_process_id_t source,
    cef_process_message_t* message) {
  cef_list_value_t* list;
  unsigned short* request = NULL;
  int length = 0;
  if (source != PID_RENDERER || !shim_read_name_is(message, "gormlin.frames.done.v1")) return 0;
  list = message->get_argument_list(message);
  if (browser != NULL && list != NULL &&
      shim_read_arg_text(list, 0, READ_TOKEN_CAP, &request, &length) == 0)
    goCefPageFrames(shim_table_find_by_browser_id(browser->get_identifier(browser)), request, length);
  if (list != NULL) list->base.release(&list->base);
  free(request);
  return 1;
}
