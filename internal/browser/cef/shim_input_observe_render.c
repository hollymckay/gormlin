//go:build windows || darwin || linux

#include "shim_internal.h"
#include "shim_read_render_private.h"
#include <math.h>

/* An event stamped before the arm is an older one. Not on macOS: there CEF
 * stamps a click with the time of the app's last AppKit event (currentEventTimestamp
 * in browser_platform_delegate_native_mac.mm), which is before the arm unless
 * the person happens to move the mouse. */
#if defined(__APPLE__)
#define INPUT_SKIP_OLDER ""
#else
#define INPUT_SKIP_OLDER "   if (stamp(event) < armed.since) return;"
#endif

/* The arm function lives only in the native context slot, and the native ACK
 * callback lives only in the listener closure. Capture built-in accessors
 * before scripts run so a page cannot rewrite the matching fields. Blink's
 * isTrusted is an unforgeable own property on DOM events. */
static const unsigned short* input_observer_factory = SHIM_UTF16_LITERAL(
    "((ack) => {"
    " const uncurry = (fn) => Function.prototype.call.bind(fn);"
    " const own = uncurry(Object.prototype.hasOwnProperty);"
    " const get = (proto, field) => uncurry(Object.getOwnPropertyDescriptor(proto, field).get);"
    " const now = performance.now.bind(performance);"
    " const stamp = get(Event.prototype, 'timeStamp');"
    " const x = get(MouseEvent.prototype, 'clientX');"
    " const y = get(MouseEvent.prototype, 'clientY');"
    " const button = get(MouseEvent.prototype, 'button');"
    " const abs = Math.abs, pow = Math.pow, finite = Number.isFinite;"
    " let armed;"
    " function observe(event, type) {"
    "   if (!armed || !own(event, 'isTrusted') || event.isTrusted !== true) return;"
    "   if (now() - armed.since > 1000) { armed = undefined; return; }"
    INPUT_SKIP_OLDER
    "   const {id, a, b, c, zoom} = armed;"
    /* Blink can quantize client coordinates to whole CSS pixels. */
    "   if (type !== (c === 0 ? 1 : 2) || button(event) !== c ||"
    "       abs(x(event) - a / zoom) >= 1 || abs(y(event) - b / zoom) >= 1) return;"
    "   armed = undefined;"
    "   ack(id);"
    " }"
    " window.addEventListener('click', e => observe(e, 1), true);"
    " window.addEventListener('mouseup', e => observe(e, 2), true);"
    " return (id, kind, a, b, c, level) => {"
    "   const zoom = pow(1.2, level);"
    "   if (!finite(zoom) || zoom <= 0) return false;"
    "   armed = {id, a, b, c, zoom, since: now()};"
    "   return true;"
    " };"
    "})");

enum {
  INPUT_ARMED = 1,
  INPUT_DELIVERED = 2,
  INPUT_OBSERVER_UNAVAILABLE = 3,
  INPUT_STALE_CONTEXT = 4
};

static void send_ack(cef_frame_t* frame, read_context_slot_t* slot,
                     const unsigned short* op, int op_len, int status) {
  cef_process_message_t* message;
  cef_list_value_t* list;
  int built;
  if (frame == NULL || frame->send_process_message == NULL) return;
  message = shim_read_message("gormlin.input.ack.v1", 4);
  if (message == NULL) return;
  list = message->get_argument_list != NULL ? message->get_argument_list(message) : NULL;
  built = list != NULL &&
      shim_read_set_text(list, 0, op, op_len) &&
      shim_read_set_text(list, 1, g_renderer_id, g_renderer_len) &&
      shim_read_set_text(list, 2, slot != NULL ? slot->context_id : NULL,
                         slot != NULL ? slot->context_len : 0) &&
      list->set_int(list, 3, status);
  if (list != NULL) list->base.release(&list->base);
  if (built) frame->send_process_message(frame, PID_BROWSER, message);
  else message->base.release(&message->base);
}

static int CEF_CALLBACK input_ack_execute(cef_v8handler_t* self,
    const cef_string_t* name, cef_v8value_t* object, size_t count,
    cef_v8value_t* const* args, cef_v8value_t** result,
    cef_string_t* exception) {
  cef_v8context_t *current = NULL, *actual = NULL;
  cef_browser_t* browser = NULL;
  cef_frame_t* frame = NULL;
  cef_string_userfree_t operation = NULL;
  read_context_slot_t* slot = NULL;
  unsigned short frame_id[READ_FRAME_CAP];
  int frame_len = 0;
  size_t i;
  (void)self; (void)name; (void)exception;
  if (result != NULL) *result = p_cef_v8value_create_undefined();
  if (count != 1 || args == NULL || args[0] == NULL || !args[0]->is_string(args[0]))
    goto done;
  operation = args[0]->get_string_value(args[0]);
  if (operation == NULL || operation->length == 0 || operation->length > READ_TOKEN_CAP)
    goto done;
  current = p_cef_v8context_get_current_context();
  if (current == NULL) goto done;
  frame = current->get_frame(current);
  browser = current->get_browser(current);
  if (frame == NULL || !frame->is_main(frame) || browser == NULL ||
      !render_get_actual(browser, frame, &actual, &slot, frame_id, &frame_len))
    goto done;
  current->base.add_ref(&current->base); /* is_same consumes the argument */
  if (actual->is_same(actual, current))
    send_ack(frame, slot, operation->str, (int)operation->length, INPUT_DELIVERED);
done:
  if (operation != NULL) p_cef_string_userfree_utf16_free((void*)operation);
  if (actual != NULL) actual->base.release(&actual->base);
  if (frame != NULL) frame->base.release(&frame->base);
  if (browser != NULL) browser->base.release(&browser->base);
  if (current != NULL) current->base.release(&current->base);
  if (object != NULL) object->base.release(&object->base);
  for (i = 0; args != NULL && i < count; i++)
    if (args[i] != NULL) args[i]->base.release(&args[i]->base);
  return 1;
}

void shim_input_observe_install(cef_browser_t* browser, read_context_slot_t* slot) {
  cef_v8context_t* context = slot->context;
  cef_v8handler_t* handler;
  cef_v8value_t *factory = NULL, *callback = NULL, *arm = NULL;
  cef_v8exception_t* exception = NULL;
  cef_string_t code, url, name;
  if (shim_webmcp_browser_kind(browser) != WEBMCP_KIND_PAGE || !context->enter(context))
    return;
  shim_set_str(&code, input_observer_factory, shim_utf16_length(input_observer_factory));
  shim_set_str(&url, SHIM_UTF16_LITERAL("gormlin://input/observer.js"), 27);
  if (!context->eval(context, &code, &url, 1, &factory, &exception) ||
      factory == NULL || !factory->is_function(factory))
    goto done;
  handler = (cef_v8handler_t*)shim_rc_new(sizeof(*handler));
  if (handler == NULL) goto done;
  handler->execute = input_ack_execute;
  shim_set_str(&name, SHIM_UTF16_LITERAL("inputAck"), 8);
  handler->base.add_ref(&handler->base);
  callback = p_cef_v8value_create_function(&name, handler);
  handler->base.release(&handler->base);
  if (callback == NULL) goto done;
  callback->base.add_ref(&callback->base);
  arm = factory->execute_function(factory, NULL, 1, &callback);
  if (arm != NULL && arm->is_function(arm)) {
    slot->input_observer = arm;
    arm = NULL;
  }
done:
  if (arm != NULL) arm->base.release(&arm->base);
  if (callback != NULL) callback->base.release(&callback->base);
  if (factory != NULL) factory->base.release(&factory->base);
  if (exception != NULL) exception->base.release(&exception->base);
  context->exit(context);
}

static int arm_observer(read_context_slot_t* slot, const unsigned short* op,
                        int op_len, const int* spec, double zoom_level) {
  cef_v8context_t* context = slot->context;
  cef_v8value_t *args[6] = {0}, *result = NULL;
  cef_string_t operation;
  int i, armed = 0;
  if (slot->input_observer == NULL || p_cef_v8value_create_double == NULL ||
      !context->enter(context)) return 0;
  shim_set_str(&operation, op, op_len);
  args[0] = p_cef_v8value_create_string(&operation);
  for (i = 1; i < 5; i++) args[i] = p_cef_v8value_create_int(spec[i - 1]);
  args[5] = p_cef_v8value_create_double(zoom_level);
  for (i = 0; i < 6; i++) if (args[i] == NULL) goto done;
  for (i = 0; i < 6; i++) args[i]->base.add_ref(&args[i]->base);
  result = slot->input_observer->execute_function(slot->input_observer, NULL, 6, args);
  armed = result != NULL && result->is_bool(result) && result->get_bool_value(result);
done:
  if (result != NULL) result->base.release(&result->base);
  for (i = 0; i < 6; i++) if (args[i] != NULL) args[i]->base.release(&args[i]->base);
  context->exit(context);
  return armed;
}

int shim_input_observe_render_message(cef_browser_t* browser, cef_frame_t* frame,
    cef_process_id_t source, cef_process_message_t* message) {
  cef_list_value_t* list;
  cef_v8context_t* current = NULL;
  read_context_slot_t* slot = NULL;
  unsigned short *op = NULL, *renderer = NULL, *context = NULL;
  unsigned short frame_id[READ_FRAME_CAP];
  int op_len = 0, renderer_len = 0, context_len = 0, frame_len = 0;
  int status = INPUT_OBSERVER_UNAVAILABLE, spec[4], i;
  double zoom_level;
  if (source != PID_BROWSER || !shim_read_name_is(message, "gormlin.input.arm.v1"))
    return 0;
  list = message->get_argument_list != NULL ? message->get_argument_list(message) : NULL;
  if (list == NULL || list->get_size(list) != 8 || list->get_type(list, 7) != VTYPE_DOUBLE ||
      shim_read_arg_text(list, 0, READ_TOKEN_CAP, &op, &op_len) != 0 || op_len == 0 ||
      shim_read_arg_text(list, 1, READ_TOKEN_CAP, &renderer, &renderer_len) != 0 ||
      shim_read_arg_text(list, 2, READ_TOKEN_CAP, &context, &context_len) != 0)
    goto done;
  for (i = 0; i < 4; i++)
    if (!shim_read_arg_int(list, (size_t)i + 3, &spec[i])) goto done;
  zoom_level = list->get_double(list, 7);
  if (!isfinite(zoom_level)) goto done;
  render_renderer_id();
  if (browser != NULL && frame != NULL && frame->is_main(frame) &&
      render_get_actual(browser, frame, &current, &slot, frame_id, &frame_len)) {
    if ((renderer_len != 0 && (renderer_len != g_renderer_len ||
         memcmp(renderer, g_renderer_id, (size_t)renderer_len * sizeof(*renderer)) != 0)) ||
        (context_len != 0 && (context_len != slot->context_len ||
         memcmp(context, slot->context_id, (size_t)context_len * sizeof(*context)) != 0))) {
      status = INPUT_STALE_CONTEXT;
    } else if (spec[0] == 1 && arm_observer(slot, op, op_len, spec, zoom_level)) {
      status = INPUT_ARMED;
    }
  }
  send_ack(frame, slot, op, op_len, status);
done:
  if (current != NULL) current->base.release(&current->base);
  if (list != NULL) list->base.release(&list->base);
  free(op);
  free(renderer);
  free(context);
  return 1;
}
