//go:build windows || darwin || linux

#include "shim_internal.h"
#include "shim_read_render_private.h"
#include "shim_page_frames.h"

/* Renderer side: runs three animation frames of the page and then tells the
 * host. A page that is not shown gets no animation frames, so the third one
 * says Chromium shows this page again and its first new frame, drawn before
 * it, is on its way to the screen. The page's globals stay as they were. */
static const unsigned short* frames_source = SHIM_UTF16_LITERAL(
    "((done) => {"
    " let left = 3;"
    " const frame = () => { if (--left) requestAnimationFrame(frame); else done(); };"
    " requestAnimationFrame(frame);"
    "})");

typedef struct {
  cef_v8handler_t api; /* first: CEF holds this pointer */
  cef_frame_t* frame;  /* owned */
  int length;
  unsigned short request[READ_TOKEN_CAP];
} frames_done_t;

static void frames_done_free(void* self) {
  frames_done_t* done = (frames_done_t*)self;
  if (done->frame != NULL) done->frame->base.release(&done->frame->base);
}

static int CEF_CALLBACK frames_done_execute(cef_v8handler_t* self,
    const cef_string_t* name, cef_v8value_t* object, size_t count,
    cef_v8value_t* const* args, cef_v8value_t** result, cef_string_t* exception) {
  frames_done_t* done = (frames_done_t*)self;
  cef_process_message_t* message = shim_read_message("gormlin.frames.done.v1", 1);
  cef_list_value_t* list = message != NULL ? message->get_argument_list(message) : NULL;
  size_t i;
  (void)name; (void)exception;
  if (list != NULL && shim_read_set_text(list, 0, done->request, done->length)) {
    done->frame->send_process_message(done->frame, PID_BROWSER, message);
    message = NULL; /* handed over */
  }
  if (list != NULL) list->base.release(&list->base);
  if (message != NULL) message->base.release(&message->base);
  if (result != NULL) *result = p_cef_v8value_create_undefined();
  if (object != NULL) object->base.release(&object->base);
  for (i = 0; args != NULL && i < count; i++)
    if (args[i] != NULL) args[i]->base.release(&args[i]->base);
  return 1;
}

static void frames_run(cef_frame_t* frame, cef_v8context_t* context,
                       const unsigned short* request, int length) {
  cef_v8value_t *factory = NULL, *callback = NULL, *returned = NULL;
  cef_v8exception_t* exception = NULL;
  cef_string_t code, url, name;
  frames_done_t* done;
  shim_set_str(&code, frames_source, shim_utf16_length(frames_source));
  shim_set_str(&url, SHIM_UTF16_LITERAL("gormlin://capture/frames.js"), 27);
  if (!context->eval(context, &code, &url, 1, &factory, &exception) ||
      factory == NULL || !factory->is_function(factory)) goto done;
  done = (frames_done_t*)shim_nav_rc_new_dtor(sizeof(done->api), sizeof(*done), frames_done_free);
  if (done == NULL) goto done;
  done->api.execute = frames_done_execute;
  frame->base.add_ref(&frame->base);
  done->frame = frame;
  done->length = length;
  memcpy(done->request, request, (size_t)length * sizeof(*request));
  shim_set_str(&name, SHIM_UTF16_LITERAL("framesDone"), 10);
  callback = p_cef_v8value_create_function(&name, &done->api); /* takes the reference */
  if (callback == NULL) goto done;
  returned = factory->execute_function(factory, NULL, 1, &callback); /* takes callback */
done:
  if (returned != NULL) returned->base.release(&returned->base);
  if (factory != NULL) factory->base.release(&factory->base);
  if (exception != NULL) exception->base.release(&exception->base);
}

int shim_page_frames_render_message(cef_browser_t* browser, cef_frame_t* frame,
    cef_process_id_t source, cef_process_message_t* message) {
  cef_list_value_t* list;
  cef_v8context_t* context;
  unsigned short* request = NULL;
  int length = 0;
  (void)browser;
  if (source != PID_BROWSER || !shim_read_name_is(message, "gormlin.frames.request.v1"))
    return 0;
  list = message->get_argument_list(message);
  context = frame != NULL ? frame->get_v8_context(frame) : NULL;
  if (list != NULL && context != NULL &&
      shim_read_arg_text(list, 0, READ_TOKEN_CAP, &request, &length) == 0 && length > 0 &&
      context->enter(context)) {
    frames_run(frame, context, request, length);
    context->exit(context);
  }
  if (context != NULL) context->base.release(&context->base);
  if (list != NULL) list->base.release(&list->base);
  free(request);
  return 1;
}
