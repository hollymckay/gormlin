//go:build windows || darwin || linux

#include "shim_internal.h"
#include "shim_download.h"

#define EFFECT_ID_CAP 128
#define EFFECT_TEXT_CAP (32 * 1024)
#define EFFECT_CAUSE_CAP 64
#define EFFECT_SLOTS 64
#define EFFECT_TIMEOUT_MS 30000

typedef struct {
  int used;
  int handle;
  int action;
  int operation_len;
  long long frame_id;
  ULONGLONG expires_at;
  unsigned short operation[EFFECT_ID_CAP];
} effect_pending_t;

static effect_pending_t g_pending[EFFECT_SLOTS];

static int effect_id_same(const effect_pending_t* pending,
                          const unsigned short* id, int length) {
  return pending != NULL && pending->used && pending->operation_len == length &&
      memcmp(pending->operation, id,
             (size_t)length * sizeof(unsigned short)) == 0;
}

static int effect_reserve(int handle, long long frame_id, int action,
                          const unsigned short* id, int length) {
  int i, free_slot = -1;
  ULONGLONG now = GetTickCount64();
  for (i = 0; i < EFFECT_SLOTS; i++) {
    if (g_pending[i].used && g_pending[i].expires_at <= now)
      memset(&g_pending[i], 0, sizeof(g_pending[i]));
    if (effect_id_same(&g_pending[i], id, length)) return 0;
    if (!g_pending[i].used && free_slot < 0) free_slot = i;
  }
  if (free_slot < 0) return 0;
  g_pending[free_slot].used = 1;
  g_pending[free_slot].handle = handle;
  g_pending[free_slot].action = action;
  g_pending[free_slot].frame_id = frame_id;
  g_pending[free_slot].operation_len = length;
  g_pending[free_slot].expires_at = now + EFFECT_TIMEOUT_MS;
  memcpy(g_pending[free_slot].operation, id,
         (size_t)length * sizeof(unsigned short));
  return 1;
}

int shim_context_menu_effect_take(int handle, long long frame_id, int action,
    const unsigned short* id, int length) {
  int i;
  for (i = 0; i < EFFECT_SLOTS; i++) {
    effect_pending_t* pending = &g_pending[i];
    if (!effect_id_same(pending, id, length)) continue;
    if (pending->handle != handle || pending->frame_id != frame_id ||
        pending->action != action || pending->expires_at <= GetTickCount64())
      return 0;
    memset(pending, 0, sizeof(*pending));
    return 1;
  }
  return 0;
}

int shim_context_menu_effect_send(cef_frame_t* frame,
    const unsigned short* operation, int operation_len, int action,
    const unsigned short* value, int value_len,
    const unsigned short* outcome, int outcome_len,
    const unsigned short* cause, int cause_len, int png_bytes,
    int width, int height) {
  static const unsigned short empty[] = {0};
  cef_process_message_t* message = NULL;
  cef_list_value_t* args = NULL;
  int sent = 0;
  if (frame == NULL || frame->send_process_message == NULL) return 0;
  message = shim_read_message("gormlin.contextmenu.clipboard.request.v1", 8);
  if (message == NULL || message->get_argument_list == NULL) goto done;
  args = message->get_argument_list(message);
  if (args == NULL || !shim_read_set_text(args, 0, operation, operation_len) ||
      !args->set_int(args, 1, action) ||
      !shim_read_set_text(args, 2, value != NULL ? value : empty, value_len) ||
      !shim_read_set_text(args, 3, outcome != NULL ? outcome : empty, outcome_len) ||
      !shim_read_set_text(args, 4, cause != NULL ? cause : empty, cause_len) ||
      !args->set_int(args, 5, png_bytes) || !args->set_int(args, 6, width) ||
      !args->set_int(args, 7, height)) goto done;
  args->base.release(&args->base);
  args = NULL;
  /* CEF 154: send_process_message returns void and consumes the message. */
  frame->send_process_message(frame, PID_RENDERER, message);
  sent = 1;
  message = NULL;
done:
  if (args != NULL) args->base.release(&args->base);
  if (message != NULL) message->base.release(&message->base);
  return sent;
}

void shim_context_menu_effect_fail(int handle, long long frame_id,
    const unsigned short* operation, int operation_len, int action,
    const unsigned short* cause, int cause_len) {
  const unsigned short* outcome = SHIM_UTF16_LITERAL("failed");
  if (!shim_context_menu_effect_take(handle, frame_id, action, operation,
                                     operation_len)) return;
  goCefContextMenuClipboardResult(handle, operation, operation_len, action,
      outcome, 6, cause, cause_len, 0, 0, 0);
}

int shim_context_menu_clipboard(int handle, long long frame_id,
    const unsigned short* operation_id, int operation_len, int action,
    const unsigned short* value, int value_len) {
  cef_browser_t* browser = shim_table_get(handle);
  cef_frame_t* frame = NULL;
  int sent = 0, result = 1;
  static const unsigned short empty[] = {0};
  if (browser == NULL || operation_id == NULL || operation_len <= 0 ||
      operation_len >= EFFECT_ID_CAP || value == NULL || value_len <= 0 ||
      value_len > EFFECT_TEXT_CAP ||
      (action != SHIM_CONTEXT_CLIPBOARD_IMAGE &&
       action != SHIM_CONTEXT_CLIPBOARD_TEXT)) goto done;
  if (!effect_reserve(handle, frame_id, action, operation_id, operation_len)) {
    result = 3;
    goto done;
  }
  if (action == SHIM_CONTEXT_CLIPBOARD_IMAGE) {
    result = shim_context_menu_image_start(handle, frame_id, operation_id,
        operation_len, value, value_len);
    if (result != 0)
      shim_context_menu_effect_take(handle, frame_id, action, operation_id,
                                    operation_len);
    goto done;
  }
  /* The effect runs in the clicked page's main frame (CEF 154 frame IDs are
   * strings; the menu passes no frame identity). */
  frame = browser->get_main_frame != NULL ? browser->get_main_frame(browser) : NULL;
  sent = shim_context_menu_effect_send(frame, operation_id, operation_len,
      action, value, value_len, empty, 0, empty, 0, 0, 0, 0);
  if (!sent) {
    shim_context_menu_effect_take(handle, frame_id, action, operation_id,
                                  operation_len);
    result = 1;
  } else result = 0;
done:
  if (frame != NULL) frame->base.release(&frame->base);
  return result;
}

int shim_context_menu_start_download(int handle, const unsigned short* url,
                                     int url_len) {
  cef_browser_t* browser = shim_table_get(handle);
  shim_slot_t* slot = shim_slot_get(handle);
  cef_browser_host_t* host;
  cef_string_t target = {0};
  if (browser == NULL || slot == NULL || slot->retiring ||
      url == NULL || url_len <= 0 || url_len > EFFECT_TEXT_CAP ||
      browser->get_host == NULL) goto failed;
  shim_set_str(&target, url, url_len);
  int owner, refusal = shim_download_boundary(browser, &owner);
  if (refusal != SHIM_DOWNLOAD_ALLOWED) {
    shim_download_report_refusal(refusal, owner, SHIM_DOWNLOAD_MENU, NULL, &target);
    return SHIM_CONTEXT_DOWNLOAD_POLICY_REFUSED;
  }
  host = browser->get_host(browser);
  if (host == NULL) goto failed;
  if (host->start_download == NULL) {
    host->base.release(&host->base);
    goto failed;
  }
  shim_download_save_as_mark(browser->get_identifier != NULL ? browser->get_identifier(browser) : 0,
                             url, url_len);
  host->start_download(host, &target);
  host->base.release(&host->base);
  return 0;
failed:
  return 1;
}

static int utf16_matches(const unsigned short* value, int length,
                         const unsigned short* expected, int expected_len) {
  return value != NULL && length == expected_len &&
      memcmp(value, expected, (size_t)length * sizeof(unsigned short)) == 0;
}

int shim_context_menu_browser_message(cef_browser_t* browser,
    cef_frame_t* frame, cef_process_id_t source, cef_process_message_t* message) {
  cef_list_value_t* args = NULL;
  unsigned short *operation = NULL, *outcome = NULL, *cause = NULL;
  int operation_len = 0, outcome_len = 0, cause_len = 0;
  int action = 0, png_bytes = 0, width = 0, height = 0, handle, browser_id;
  const unsigned short* ok = SHIM_UTF16_LITERAL("ok");
  const unsigned short* failed = SHIM_UTF16_LITERAL("failed");
  const unsigned short* unavailable = SHIM_UTF16_LITERAL("image_unavailable");
  const unsigned short* too_large = SHIM_UTF16_LITERAL("image_too_large");
  if (!shim_read_name_is(message, "gormlin.contextmenu.clipboard.result.v1"))
    return 0;
  if (source != PID_RENDERER || browser == NULL || frame == NULL ||
      message->get_argument_list == NULL)
    return 1;
  args = message->get_argument_list(message);
  if (args == NULL || args->get_size(args) < 7 ||
      shim_read_arg_text(args, 0, EFFECT_ID_CAP, &operation, &operation_len) != 0 ||
      shim_read_arg_int(args, 1, &action) != 1 ||
      shim_read_arg_text(args, 2, 32, &outcome, &outcome_len) != 0 ||
      shim_read_arg_text(args, 3, EFFECT_CAUSE_CAP, &cause, &cause_len) != 0 ||
      shim_read_arg_int(args, 4, &png_bytes) != 1 ||
      shim_read_arg_int(args, 5, &width) != 1 ||
      shim_read_arg_int(args, 6, &height) != 1) goto malformed;
  if ((action != SHIM_CONTEXT_CLIPBOARD_IMAGE &&
       action != SHIM_CONTEXT_CLIPBOARD_TEXT) || png_bytes < 0 ||
      png_bytes > 128 * 1024 * 1024 || width < 0 || height < 0) goto malformed;
  if (!utf16_matches(outcome, outcome_len, ok, 2) &&
      !utf16_matches(outcome, outcome_len, failed, 6) &&
      !utf16_matches(outcome, outcome_len, unavailable, 16) &&
      !utf16_matches(outcome, outcome_len, too_large, 15)) goto malformed;
  if (action == SHIM_CONTEXT_CLIPBOARD_TEXT &&
      !utf16_matches(outcome, outcome_len, ok, 2) &&
      !utf16_matches(outcome, outcome_len, failed, 6)) goto malformed;
  browser_id = browser->get_identifier != NULL ? browser->get_identifier(browser) : -1;
  handle = browser_id > 0 ? shim_table_find_by_browser_id(browser_id) : 0;
  if (handle > 0 && frame->is_main != NULL && frame->is_main(frame) &&
      shim_context_menu_effect_take(handle, 0, action, operation, operation_len))
    goCefContextMenuClipboardResult(handle, operation, operation_len, action,
        outcome, outcome_len, cause, cause_len, png_bytes, width, height);
  args->base.release(&args->base);
  free(operation); free(outcome); free(cause);
  return 1;
malformed:
  if (args != NULL) args->base.release(&args->base);
  free(operation); free(outcome); free(cause);
  return 1;
}
