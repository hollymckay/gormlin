//go:build windows || darwin || linux

#include "shim_internal.h"
#include "shim_fetch_navigation.h"
#include "shim_webrtc.h"
#include "shim_page_canvas_bridge.h"
#include "shim_page_frames.h"
#include "shim_read_render_private.h"

#define READ_ORIGIN_SLOTS 64

extern void shim_read_lifecycle_notice(cef_browser_t*, cef_frame_t*, cef_list_value_t*);
extern void goCefReadRejected(int, const unsigned short*, int);
/* Defined below; the navigation record calls it to retire the reads that
 * belong to a document it is displacing (gormlin_bugs:812). The join declares
 * it in shim_fetch_navigation.h. */
void shim_read_invalidate_fetch(int handle);
extern int shim_input_observe_browser_message(cef_browser_t*, cef_frame_t*,
    cef_process_id_t, cef_process_message_t*);

typedef struct {
  int used;
  int browser_id;
  int operation_len;
  int frame_len;
  ULONGLONG expires_at;
  unsigned short operation[READ_TOKEN_CAP];
  unsigned short frame[READ_FRAME_CAP];
} read_origin_t;

static read_origin_t g_read_origins[READ_ORIGIN_SLOTS];

static void read_origin_reap(void) {
  ULONGLONG now = GetTickCount64();
  int i;
  for (i = 0; i < READ_ORIGIN_SLOTS; i++) {
    if (g_read_origins[i].used && now >= g_read_origins[i].expires_at)
      memset(&g_read_origins[i], 0, sizeof(g_read_origins[i]));
  }
}

static int read_origin_reserve(const unsigned short* operation, int operation_len,
                               int browser_id, const unsigned short* frame,
                               int frame_len) {
  int i;
  read_origin_reap();
  for (i = 0; i < READ_ORIGIN_SLOTS; i++) {
    if (!g_read_origins[i].used) {
      g_read_origins[i].used = 1;
      g_read_origins[i].browser_id = browser_id;
      g_read_origins[i].operation_len = operation_len;
      g_read_origins[i].frame_len = frame_len;
      g_read_origins[i].expires_at = GetTickCount64() + 5000;
      memcpy(g_read_origins[i].operation, operation,
             (size_t)operation_len * sizeof(unsigned short));
      memcpy(g_read_origins[i].frame, frame,
             (size_t)frame_len * sizeof(unsigned short));
      return 1;
    }
  }
  return 0;
}

static void read_origin_drop(const unsigned short* operation, int operation_len) {
  int i;
  for (i = 0; i < READ_ORIGIN_SLOTS; i++) {
    if (g_read_origins[i].used && g_read_origins[i].operation_len == operation_len &&
        memcmp(g_read_origins[i].operation, operation,
               (size_t)operation_len * sizeof(unsigned short)) == 0) {
      memset(&g_read_origins[i], 0, sizeof(g_read_origins[i]));
      return;
    }
  }
}

static int read_origin_match_and_drop(const unsigned short* operation,
                                      int operation_len, int browser_id,
                                      const unsigned short* frame, int frame_len) {
  int i, match = 0;
  read_origin_reap();
  for (i = 0; i < READ_ORIGIN_SLOTS; i++) {
    if (g_read_origins[i].used && g_read_origins[i].operation_len == operation_len &&
        memcmp(g_read_origins[i].operation, operation,
               (size_t)operation_len * sizeof(unsigned short)) == 0) {
      match = g_read_origins[i].browser_id == browser_id &&
              g_read_origins[i].frame_len == frame_len &&
              memcmp(g_read_origins[i].frame, frame,
                     (size_t)frame_len * sizeof(unsigned short)) == 0;
      if (match) memset(&g_read_origins[i], 0, sizeof(g_read_origins[i]));
      return match;
    }
  }
  return 0;
}

/* gormlin_bugs:812: a web_fetch document that is being displaced still has
 * reads in flight, and their results would deliver the document the fetch is
 * moving away from. The navigation record calls this before it lets the
 * replacement proceed, so those origins are gone when the stale results
 * arrive and the existing rejected path answers them. Only the exact native
 * browser's origins are dropped (a bounded scan of the fixed table, no
 * allocation, no slot pointer kept); every other browser's reads are kept as
 * they are. UI thread only, like the rest of this origin table. */
void shim_read_invalidate_fetch(int handle) {
  shim_slot_t* slot = shim_slot_get(handle);
  int browser_id, i;
  if (slot == NULL || slot->retiring) return;
  browser_id = slot->browser_id;
  if (browser_id < 0) return;
  for (i = 0; i < READ_ORIGIN_SLOTS; i++) {
    if (g_read_origins[i].used && g_read_origins[i].browser_id == browser_id)
      memset(&g_read_origins[i], 0, sizeof(g_read_origins[i]));
  }
}

static int browser_frame_matches(cef_frame_t* frame,
                                 const unsigned short* expected, int length) {
  cef_string_userfree_t actual;
  int same = 0;
  if (frame == NULL || frame->get_identifier == NULL) return 0;
  actual = frame->get_identifier(frame);
  if (actual != NULL && actual->length == (size_t)length &&
      (length == 0 || expected != NULL) &&
      (length == 0 || memcmp(actual->str, expected,
                             (size_t)length * sizeof(unsigned short)) == 0))
    same = 1;
  if (actual != NULL && p_cef_string_userfree_utf16_free != NULL)
    p_cef_string_userfree_utf16_free((void*)actual);
  return same;
}

int shim_read_context_eval(int handle, const unsigned short* operation_id,
                           int operation_len, int expected_browser_id,
                           const unsigned short* expected_frame,
                           int expected_frame_len,
                           const unsigned short* expected_renderer,
                           int expected_renderer_len,
                           const unsigned short* expected_context,
                           int expected_context_len,
                           const unsigned short* expression,
                           int expression_len, int bundled_script) {
  cef_browser_t* browser = shim_table_get(handle);
  cef_frame_t* frame;
  cef_process_message_t* message;
  cef_list_value_t* list;
  unsigned short actual_frame[READ_FRAME_CAP];
  int actual_len, browser_id;
  (void)expected_renderer;
  (void)expected_renderer_len;
  (void)expected_context;
  (void)expected_context_len;
  shim_slot_t* slot = shim_slot_get(handle);
  /* A secure page is never read into Gormlin (shim_context_kind.h). */
  if (slot != NULL && slot->context_kind == SHIM_CONTEXT_SECURE) return 1;
  if (browser == NULL || operation_id == NULL || operation_len <= 0 ||
      operation_len > READ_TOKEN_CAP || expression == NULL || expression_len <= 0 ||
      expression_len > (bundled_script ? READ_BUNDLED_SCRIPT_CAP : READ_EXPRESSION_CAP) ||
      (bundled_script && expected_browser_id <= 0)) return 3;
  /* A web_fetch page whose document is displaced, or whose earlier reads are
   * being invalidated for that displacement, is not read here (gormlin_bugs:812):
   * the fetch must not evaluate against the document it is moving away from.
   * The existing unavailable answer makes the caller retry on the document
   * that is there now; no frame is acquired and no origin is reserved. */
  if (shim_fetch_read_blocked(handle)) return 1;
  frame = browser->get_main_frame != NULL ? browser->get_main_frame(browser) : NULL;
  if (frame == NULL) return 1;
  browser_id = browser->get_identifier != NULL ? browser->get_identifier(browser) : -1;
  if (browser_id <= 0) {
    frame->base.release(&frame->base);
    return 1;
  }
  actual_len = 0;
  if (frame->get_identifier != NULL) {
    cef_string_userfree_t value = frame->get_identifier(frame);
    if (value != NULL) {
      if (value->length > READ_FRAME_CAP) {
        if (p_cef_string_userfree_utf16_free != NULL)
          p_cef_string_userfree_utf16_free((void*)value);
        frame->base.release(&frame->base);
        return 1;
      }
      actual_len = (int)value->length;
      if (actual_len != 0) memcpy(actual_frame, value->str,
                                  (size_t)actual_len * sizeof(unsigned short));
      if (p_cef_string_userfree_utf16_free != NULL)
        p_cef_string_userfree_utf16_free((void*)value);
    }
  }
  if (actual_len <= 0) {
    frame->base.release(&frame->base);
    return 1;
  }
  if (expected_browser_id > 0 &&
      (expected_browser_id != browser_id ||
       !browser_frame_matches(frame, expected_frame, expected_frame_len))) {
    frame->base.release(&frame->base);
    return 2;
  }
  if (!read_origin_reserve(operation_id, operation_len, browser_id,
                           actual_frame, actual_len)) {
    frame->base.release(&frame->base);
    return 4;
  }
  message = shim_read_message("gormlin.read.eval.v1", 8);
  if (message == NULL || message->get_argument_list == NULL) {
    read_origin_drop(operation_id, operation_len);
    frame->base.release(&frame->base);
    return 1;
  }
  list = message->get_argument_list(message);
  if (list == NULL) {
    read_origin_drop(operation_id, operation_len);
    message->base.release(&message->base);
    frame->base.release(&frame->base);
    return 1;
  }
  list->set_int(list, 2, expected_browser_id);
  list->set_int(list, 3, expected_browser_id > 0 ? 1 : 0);
  list->set_int(list, 7, bundled_script ? 1 : 0);
  shim_read_set_text(list, 0, operation_id, operation_len);
  shim_read_set_text(list, 1, actual_frame, actual_len);
  shim_read_set_text(list, 4, expected_renderer, expected_renderer_len);
  shim_read_set_text(list, 5, expected_context, expected_context_len);
  shim_read_set_text(list, 6, expression, expression_len);
  list->base.release(&list->base);
  frame->send_process_message(frame, PID_RENDERER, message);
  frame->base.release(&frame->base);
  return 0;
}

static void browser_read_callback(int handle, int native_browser_id,
    cef_frame_t* native_frame, cef_list_value_t* list) {
  unsigned short *op = NULL, *frame = NULL, *renderer = NULL, *context = NULL,
                 *value = NULL, *error = NULL;
  int op_len = 0, frame_len = 0, renderer_len = 0, context_len = 0;
  int value_len = 0, error_len = 0, ok = 0, browser_id = -1;
  int value_rc, value_oversize = 0;
  if (list == NULL || list->get_size(list) < 8 ||
      !shim_read_arg_int(list, 0, &ok) || !shim_read_arg_int(list, 1, &browser_id) ||
      shim_read_arg_text(list, 2, READ_TOKEN_CAP, &op, &op_len) != 0 ||
      shim_read_arg_text(list, 3, READ_FRAME_CAP, &frame, &frame_len) != 0 ||
      shim_read_arg_text(list, 4, READ_TOKEN_CAP, &renderer, &renderer_len) != 0 ||
      shim_read_arg_text(list, 5, READ_TOKEN_CAP, &context, &context_len) != 0) {
    free(op); free(frame); free(renderer); free(context);
    return;
  }
  value_rc = shim_read_arg_text(list, 6, READ_RESULT_CAP, &value, &value_len);
  if (value_rc == -2) {
    static const unsigned short code[] = {'r','e','s','u','l','t','_','t','o','o','_','l','a','r','g','e'};
    error = (unsigned short*)calloc(sizeof(code) / sizeof(code[0]) + 1, sizeof(unsigned short));
    if (error != NULL) {
      memcpy(error, code, sizeof(code));
      error_len = (int)(sizeof(code) / sizeof(code[0]));
    }
    ok = 1;
    value_oversize = 1;
  } else if (value_rc != 0) {
    free(op); free(frame); free(renderer); free(context);
    return;
  }
  if (!value_oversize && shim_read_arg_text(list, 7, READ_TOKEN_CAP, &error,
                                             &error_len) != 0 && ok == 0)
    ok = 1;
  if (browser_id != native_browser_id ||
      !browser_frame_matches(native_frame, frame, frame_len) ||
      !read_origin_match_and_drop(op, op_len, browser_id, frame, frame_len)) {
    goCefReadRejected(native_browser_id, op, op_len);
    free(op); free(frame); free(renderer); free(context); free(value); free(error);
    return;
  }
  /* The origin is consumed: this result was legitimately asked for. If the page
   * has been displaced since, its value belongs to the old document and is not
   * delivered (gormlin_bugs:812) - the caller sees the same rejection a stale
   * origin gets and retries on the document now in place. */
  if (shim_fetch_read_blocked(handle)) {
    goCefReadRejected(native_browser_id, op, op_len);
    free(op); free(frame); free(renderer); free(context); free(value); free(error);
    return;
  }
  if (handle > 0 && browser_id >= 0)
    goCefReadResult(handle, browser_id, op, op_len, ok, frame, frame_len,
                    renderer, renderer_len, context, context_len, value,
                    value_len, error, error_len);
  free(op); free(frame); free(renderer); free(context); free(value); free(error);
}

static int read_client_message_impl(cef_client_t* self, cef_browser_t* browser,
    cef_frame_t* frame, cef_process_id_t source_process,
    cef_process_message_t* message) {
  cef_list_value_t* list;
  int handle;
  (void)self;
  if (shim_page_canvas_browser_message(browser, frame, source_process, message))
    return 1;
  if (shim_rtc_browser_message(browser, frame, source_process, message))
    return 1;
  if (shim_webmcp_browser_message(browser, frame, source_process, message))
    return 1;
  if (shim_shell_browser_message(browser, frame, source_process, message))
    return 1;
  if (shim_ext_browser_message(browser, frame, source_process, message))
    return 1;
  if (shim_context_menu_browser_message(browser, frame, source_process, message))
    return 1;
  if (shim_input_observe_browser_message(browser, frame, source_process, message))
    return 1;
  if (shim_page_frames_browser_message(browser, source_process, message)) return 1;
  if (source_process != PID_RENDERER || browser == NULL || message == NULL ||
      message->get_argument_list == NULL)
    return 0;
  if (shim_read_name_is(message, "gormlin.read.context.v1")) {
    list = message->get_argument_list(message);
    shim_read_lifecycle_notice(browser, frame, list);
    if (list != NULL) list->base.release(&list->base);
    return 1;
  }
  if (!shim_read_name_is(message, "gormlin.read.result.v1")) return 0;
  list = message->get_argument_list(message);
  handle = browser->get_identifier != NULL
               ? shim_table_find_by_browser_id(browser->get_identifier(browser))
               : 0;
  browser_read_callback(handle, browser->get_identifier(browser), frame, list);
  if (list != NULL) list->base.release(&list->base);
  return 1;
}

int CEF_CALLBACK shim_read_client_process_message(cef_client_t* self,
    cef_browser_t* browser, cef_frame_t* frame, cef_process_id_t source,
    cef_process_message_t* message) {
  int handled = read_client_message_impl(self, browser, frame, source, message);
  if (message != NULL) message->base.release(&message->base);
  if (frame != NULL) frame->base.release(&frame->base);
  if (browser != NULL) browser->base.release(&browser->base);
  return handled;
}

void shim_read_install_client(cef_client_t* client) {
  if (client != NULL)
    client->on_process_message_received = shim_read_client_process_message;
}
