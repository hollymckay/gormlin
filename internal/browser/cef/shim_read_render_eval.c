//go:build windows || darwin || linux

#include "shim_internal.h"
#include "shim_webrtc.h"
#include "shim_read_render_private.h"
#include "shim_page_canvas_bridge.h"
#include "shim_page_frames.h"

static int render_message_impl(cef_render_process_handler_t* self,
    cef_browser_t* browser, cef_frame_t* frame, cef_process_id_t source,
    cef_process_message_t* message) {
  cef_list_value_t* list;
  unsigned short *op = NULL, *request_frame = NULL, *expected_renderer = NULL,
                 *expected_context = NULL, *expression = NULL;
  unsigned short actual_frame[READ_FRAME_CAP];
  int op_len = 0, request_frame_len = 0, renderer_len = 0, context_len = 0;
  int expression_len = 0, expected_browser = 0, expected_present = 0;
  int bundled_script = 0;
  int actual_frame_len = 0, bid, result_ok = 0, read_error = 0;
  int reply_frame_len = 0, reply_context_len = 0;
  unsigned short reply_frame[READ_FRAME_CAP];
  unsigned short reply_context[READ_TOKEN_CAP];
  cef_v8context_t* current = NULL;
  read_context_slot_t* slot = NULL;
  const char* error_code = NULL;
  cef_v8value_t* value = NULL;
  cef_v8exception_t* exception = NULL;
  cef_string_t code, empty;
  (void)self;
  if (shim_page_canvas_render_message(browser, frame, source, message)) return 1;
  if (shim_rtc_render_message(browser, frame, source, message)) return 1;
  if (shim_input_observe_render_message(browser, frame, source, message)) return 1;
  if (shim_page_frames_render_message(browser, frame, source, message)) return 1;
  if (shim_webmcp_render_message(browser, frame, source, message)) return 1;
  if (shim_shell_render_message(browser, frame, source, message)) return 1;
  if (shim_ext_render_message(browser, frame, source, message)) return 1;
  if (shim_context_menu_render_message(browser, frame, source, message)) return 1;
  if (source != PID_BROWSER || !shim_read_name_is(message,
      "gormlin.read.eval.v1") || message->get_argument_list == NULL)
    return 0;
  list = message->get_argument_list(message);
  if (list == NULL) return 0;
  if (list->get_size(list) < 8) {
    list->base.release(&list->base);
    return 0;
  }
  if (shim_read_arg_text(list, 0, READ_TOKEN_CAP, &op, &op_len) != 0 ||
      shim_read_arg_text(list, 1, READ_FRAME_CAP, &request_frame,
                         &request_frame_len) != 0 ||
      shim_read_arg_int(list, 2, &expected_browser) == 0 ||
      shim_read_arg_int(list, 3, &expected_present) == 0 ||
      shim_read_arg_int(list, 7, &bundled_script) == 0 ||
      shim_read_arg_text(list, 4, READ_TOKEN_CAP, &expected_renderer,
                         &renderer_len) != 0 ||
      shim_read_arg_text(list, 5, READ_TOKEN_CAP, &expected_context,
                         &context_len) != 0) {
    list->base.release(&list->base);
    free(op); free(request_frame); free(expected_renderer); free(expected_context);
    return 0;
  }
  read_error = shim_read_arg_text(list, 6,
                                  bundled_script ? READ_BUNDLED_SCRIPT_CAP : READ_EXPRESSION_CAP, &expression,
                                  &expression_len);
  list->base.release(&list->base);
  if (read_error != 0 && read_error != -2) {
    free(op); free(request_frame); free(expected_renderer); free(expected_context);
    return 0;
  }
  bid = render_browser_id(browser);
  render_renderer_id();
  if (frame == NULL || frame->is_main == NULL || !frame->is_main(frame) ||
      !render_get_actual(browser, frame, &current, &slot, actual_frame,
                         &actual_frame_len)) {
    error_code = "unavailable";
    goto reply;
  }
  reply_frame_len = slot->frame_len;
  reply_context_len = slot->context_len;
  memcpy(reply_frame, slot->frame_id,
         (size_t)reply_frame_len * sizeof(unsigned short));
  memcpy(reply_context, slot->context_id,
         (size_t)reply_context_len * sizeof(unsigned short));
  if (read_error == -2) {
    error_code = "result_too_large";
    goto reply;
  }
  if (bundled_script && !expected_present) {
    error_code = "invalid_request";
    goto reply;
  }
  if (expected_present && (expected_browser != bid ||
      slot->frame_len != request_frame_len ||
      memcmp(slot->frame_id, request_frame,
             (size_t)request_frame_len * sizeof(unsigned short)) != 0 ||
      renderer_len != g_renderer_len ||
      memcmp(expected_renderer, g_renderer_id,
             (size_t)renderer_len * sizeof(unsigned short)) != 0 ||
      context_len != slot->context_len ||
      memcmp(expected_context, slot->context_id,
             (size_t)context_len * sizeof(unsigned short)) != 0)) {
    error_code = "stale_context";
    goto reply;
  }
  if (current->enter == NULL || !current->enter(current)) {
    error_code = "evaluation_failed";
    goto reply;
  }
  shim_set_str(&code, expression, expression_len);
  memset(&empty, 0, sizeof(empty));
  result_ok = current->eval != NULL && current->eval(current, &code, &empty, 1,
                                                     &value, &exception);
  current->exit(current);
  if (!result_ok) error_code = "evaluation_failed";
  else if (value == NULL || value->is_string == NULL || !value->is_string(value))
    error_code = "result_type";
  else {
    cef_string_userfree_t text = value->get_string_value(value);
    if (text != NULL && text->length > READ_RESULT_CAP)
      error_code = "result_too_large";
    else {
      result_ok = 1;
      render_send_result(frame, op, op_len, 0, bid, reply_frame,
                         reply_frame_len, reply_context, reply_context_len,
                         text != NULL ? (const unsigned short*)text->str : NULL,
                         text != NULL ? (int)text->length : 0,
                         NULL);
    }
    if (p_cef_string_userfree_utf16_free != NULL && text != NULL)
      p_cef_string_userfree_utf16_free((void*)text);
  }
reply:
  if (!result_ok || error_code != NULL)
    render_send_result(frame, op, op_len, 1, bid,
                       reply_frame_len != 0 ? reply_frame : actual_frame,
                       reply_frame_len != 0 ? reply_frame_len : actual_frame_len,
                       reply_context_len != 0 ? reply_context : NULL,
                       reply_context_len,
                       NULL, 0, error_code != NULL ? error_code : "unavailable");
  if (exception != NULL) exception->base.release(&exception->base);
  if (value != NULL) value->base.release(&value->base);
  if (current != NULL) current->base.release(&current->base);
  free(op); free(request_frame); free(expected_renderer); free(expected_context);
  free(expression);
  return 1;
}

int CEF_CALLBACK shim_read_render_message(cef_render_process_handler_t* self,
    cef_browser_t* browser, cef_frame_t* frame, cef_process_id_t source,
    cef_process_message_t* message) {
  int handled = render_message_impl(self, browser, frame, source, message);
  if (message != NULL) message->base.release(&message->base);
  if (frame != NULL) frame->base.release(&frame->base);
  if (browser != NULL) browser->base.release(&browser->base);
  return handled;
}
