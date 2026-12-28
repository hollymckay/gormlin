/* Model the CEF callback inputs without a browser process or network.
 * Linked against the production callback, attachment and menu code. */
#include "shim_internal.h"
#include "shim_attachment_download.h"
#include "shim_context_menu_filter.h"
#include "shim_download.h"
#include "include/cef_command_ids.h"
#include <stdio.h>

static unsigned short raw_url[] = { 'h','t','t','p','s',':','/','/','t','e','s','t',0 };
static unsigned short other_raw[] = { 'h','t','t','p','s',':','/','/','o','t','h','e','r',0 };
static cef_string_t url, other_url;
static cef_browser_t browser;
static cef_browser_host_t host;
static cef_request_context_t actual, ordinary, shell, private_profile;
static cef_request_context_t* configured_context;
static shim_lifecycle_browser_t popup;
static shim_slot_t slot;
static int browser_id = 11, slot_id, owner_id, popup_pending;
static unsigned int item_id;
static int last_dialog = -1, target_len;
static int refusals, starts, continued, cancelled, reports, save_menu_items, targets, last_owner, failures;
static int last_stage, last_refusal;

static void check(int ok, const char* message) {
  if (!ok) { fprintf(stderr, "FAIL: %s\n", message); failures++; }
}
static void CEF_CALLBACK keep(cef_base_ref_counted_t* ref) { (void)ref; }
static int CEF_CALLBACK drop(cef_base_ref_counted_t* ref) { (void)ref; return 0; }
static int CEF_CALLBACK identify(cef_browser_t* self) { (void)self; return browser_id; }
static int CEF_CALLBACK same(cef_request_context_t* self, cef_request_context_t* other) {
  return self == other;
}
static cef_string_t cached_name;
static cef_string_userfree_t CEF_CALLBACK cache_path(cef_request_context_t* self) {
  return self == &ordinary || self == &shell ? &cached_name : NULL;
}
static cef_browser_host_t* CEF_CALLBACK get_host(cef_browser_t* self) {
  (void)self; return &host;
}
static cef_request_context_t* CEF_CALLBACK get_context(cef_browser_host_t* self) {
  (void)self; return configured_context;
}
static void CEF_CALLBACK start(cef_browser_host_t* self, const cef_string_t* target) {
  (void)self; (void)target; starts++;
}
static void CEF_CALLBACK continuation(cef_before_download_callback_t* self,
                                      const cef_string_t* path, int dialog) {
  (void)self; (void)path; last_dialog = dialog; continued++;
}
static void CEF_CALLBACK cancel(cef_download_item_callback_t* self) { (void)self; cancelled++; }
static unsigned int CEF_CALLBACK get_id(cef_download_item_t* it) { (void)it; return item_id; }
static cef_string_userfree_t CEF_CALLBACK original_url(cef_download_item_t* it) {
  return item_id == 20 ? &other_url : &url;
}
static int CEF_CALLBACK valid(cef_download_item_t* it) { (void)it; return 1; }
static cef_string_userfree_t CEF_CALLBACK source_url(cef_context_menu_params_t* p) {
  (void)p; return &url;
}
static int CEF_CALLBACK add_menu(cef_menu_model_t* model, int id, const cef_string_t* label) {
  (void)model; (void)label;
  if (id == MENU_ID_USER_FIRST + 7) save_menu_items++;
  return 1;
}
static void free_string(void* p) { (void)p; }
fp_string_userfree_free_t p_cef_string_userfree_utf16_free = free_string;

void shim_set_str(cef_string_t* str, const unsigned short* value, int length) {
  str->str = (cef_char_t*)value;
  str->length = (size_t)length;
  str->dtor = NULL;
}
int shim_table_find_by_browser_id(int id) { return id == browser_id && slot_id ? 1 : id == owner_id ? 2 : 0; }
int shim_popup_opener_handle(int id) { (void)id; return 0; }
void shim_download_placed(cef_browser_t* b) { (void)b; }
void shim_download_ended(cef_browser_t* b) { (void)b; }
shim_slot_t* shim_slot_get(int handle) { return handle == 1 || handle == 2 ? &slot : NULL; }
cef_browser_t* shim_table_get(int handle) { return handle == 1 ? &browser : NULL; }
shim_lifecycle_browser_t* shim_lifecycle_find_browser(cef_browser_t* b) {
  return b != NULL && popup_pending ? &popup : NULL;
}
int shim_secure_browser(cef_browser_t* b) { (void)b; return 0; }
cef_request_context_t* shim_context_for_kind(int kind) {
  if (kind == SHIM_CONTEXT_PRIVATE) return &private_profile;
  if (kind == SHIM_CONTEXT_CONTENT) return &ordinary;
  if (kind == SHIM_CONTEXT_SHELL) return &shell;
  return NULL;
}
int goCefOwnedObjectDownloadIntent(unsigned short* raw, int len) {
  (void)raw; (void)len; return 1;
}
void goCefOwnedAttachmentDownloadIssued(int handle, const unsigned short* s, int n) {
  (void)handle; (void)s; (void)n;
}
void goCefDownloadRefused(int handle, int stage, int refusal) {
  last_owner = handle; last_stage = stage; last_refusal = refusal; refusals++;
}
void goCefSecureDownloadRefused(int handle, int stage, unsigned short* raw, int len) {
  (void)handle; (void)stage; (void)raw; (void)len; refusals++;
}
int goCefDownloadTarget(int handle, unsigned int id, unsigned short* name, int name_len,
                        unsigned short* out, int cap) {
  (void)handle; (void)id; (void)name; (void)name_len; (void)cap;
  targets++;
  if (target_len > 0) { out[0] = 'a'; return 1; }
  return -1;
}
void goCefDownloadEvent(int handle, unsigned int id, long long received, long long total, int state,
    int reason, int cancellable, int paused, unsigned short* name, int name_len, unsigned short* path, int path_len) {
  (void)handle; (void)id; (void)received; (void)total; (void)state; (void)reason;
  (void)cancellable; (void)paused; (void)name; (void)name_len; (void)path; (void)path_len;
  reports++;
}

int main(void) {
  shim_set_str(&url, raw_url, 12);
  shim_set_str(&other_url, other_raw, 13);
  cached_name = url;
  browser.base.release = drop;
  browser.get_identifier = identify;
  browser.get_host = get_host;
  host.base.release = drop;
  host.get_request_context = get_context;
  host.start_download = start;
  ordinary.base.base.add_ref = keep; ordinary.base.base.release = drop;
  ordinary.is_same = same; ordinary.get_cache_path = cache_path;
  private_profile = shell = actual = ordinary;
  cef_download_handler_t hooks = {0};
  shim_download_install(&hooks);
  cef_download_item_t item = {0};
  item.base.release = drop;
  item.get_id = get_id;
  item.get_original_url = original_url;
  item.is_valid = valid;
  cef_before_download_callback_t before = {0};
  before.base.release = drop; before.cont = continuation;
  cef_download_item_callback_t update = {0};
  update.base.add_ref = keep; update.base.release = drop; update.cancel = cancel;
  cef_context_menu_params_t params = {0};
  params.get_source_url = source_url;
  cef_menu_model_t model = {0};
  model.add_item = add_menu;
  shim_context_menu_policy_t menu = {0};
  menu.has_image = 1;

  slot_id = 1; slot.context_kind = SHIM_CONTEXT_PRIVATE;
  configured_context = &private_profile;
  check(hooks.can_download(&hooks, &browser, &url, NULL) == 0 && refusals == 1,
      "Private attachment does not pass the initial download gate");
  item_id = 12;
  check(hooks.on_before_download(&hooks, &browser, &item, &url, &before) == 1 &&
      continued == 0 && targets == 0 && refusals == 2 && last_stage == 2,
      "Private response attachment without initial callback has no destination");
  hooks.on_download_updated(&hooks, &browser, &item, &update);
  check(cancelled == 1 && reports == 0 && refusals == 2,
      "Private update cancels without a history row or second refusal");
  check(shim_try_start_owned_attachment_download(1, &browser, raw_url, 12) == 1 &&
      starts == 0 && refusals == 3 && last_stage == 5,
      "owned attachment never starts from Private");
  shim_context_menu_add_gormlin_items(&params, &model, SHIM_CONTEXT_PRIVATE, &menu);
  check(save_menu_items == 0, "Private image menu omits Save image");
  check(shim_context_menu_start_download(1, raw_url, 12) == 2 && starts == 0 &&
      refusals == 4 && last_stage == 4,
      "a stale Private menu command refuses rather than calling StartDownload");

  slot_id = 0; owner_id = 6; popup.opener_id = owner_id;
  popup.kind = SHIM_CONTEXT_PRIVATE; popup_pending = 1;
  configured_context = &ordinary; /* a pending window's mode also wins over conflicting context */
  item_id = 13;
  check(hooks.on_before_download(&hooks, &browser, &item, &url, &before) == 1 &&
      continued == 0 && refusals == 5 && last_owner == 2,
      "unadopted Private popup attachment has no target and notices its opener");

  popup_pending = 0; owner_id = 0;
  configured_context = &actual; /* an off-the-record context never adopted into the tab table */
  item_id = 14;
  hooks.on_download_updated(&hooks, &browser, &item, &update);
  check(cancelled == 2 && refusals == 6 && last_owner == 0 && last_refusal == 1,
      "unclassified off-the-record popup update is cancelled and noticed");
  configured_context = NULL; item_id = 15;
  check(hooks.on_before_download(&hooks, &browser, &item, &url, &before) == 1 &&
      continued == 0 && refusals == 7 && last_refusal == 3,
      "unclassified ingress with no request context fails closed");

  configured_context = &ordinary; slot_id = 1; slot.context_kind = SHIM_CONTEXT_CONTENT;
  check(hooks.on_before_download(&hooks, &browser, &item, &url, &before) == 1 &&
      continued == 0 && refusals == 7,
      "late context qualification cannot restart an already refused item");
  refusals = starts = continued = cancelled = reports = save_menu_items = targets = 0;
  item_id = 16; target_len = 1;
  check(hooks.can_download(&hooks, &browser, &url, NULL) == 1,
      "ordinary downloads remain enabled");
  check(hooks.on_before_download(&hooks, &browser, &item, &url, &before) == 1 &&
      continued == 1 && targets == 1,
      "ordinary download receives a destination");
  check(last_dialog == 0, "an ordinary download saves without a dialog");
  hooks.on_download_updated(&hooks, NULL, &item, &update);
  check(cancelled == 0 && refusals == 0, "ordinary download survives its tab closing");
  item_id = 19;
  check(shim_context_menu_start_download(1, raw_url, 12) == 0 && starts == 1,
      "Save image as starts the download");
  item_id = 20; /* an ordinary download meanwhile keeps saving silently */
  check(hooks.on_before_download(&hooks, &browser, &item, &url, &before) == 1 && last_dialog == 0,
      "Save image as does not turn another download into a dialog");
  item_id = 19;
  check(hooks.on_before_download(&hooks, &browser, &item, &url, &before) == 1 && last_dialog == 1,
      "the Save image as download opens the Save As dialog");
  check(hooks.on_before_download(&hooks, &browser, &item, &url, &before) == 1 && last_dialog == 0,
      "the Save As mark is spent after one download");
  check(shim_context_menu_start_download(1, raw_url, 12) == 0, "Save image as starts again");
  shim_download_save_as_forget_browser(browser_id);
  check(hooks.on_before_download(&hooks, &browser, &item, &url, &before) == 1 && last_dialog == 0,
      "a closed browser leaves no Save As mark");
  target_len = 0; item_id = 16;
  continued = targets = 1; starts = 0; /* the checks below count from the ordinary download above */
  shim_context_menu_add_gormlin_items(&params, &model, SHIM_CONTEXT_CONTENT, &menu);
  check(save_menu_items == 1, "ordinary menu still has Save image");
#ifdef CEF_SHIM_DOWNLOAD_POLICY_H
  cef_download_handler_t native = {0};
  shim_download_install_gate(&native);
  item_id = 17;
  check(native.on_before_download(&native, &browser, &item, &url, &before) == 0 &&
      continued == 1 && targets == 1, "ordinary native Chrome keeps its own download UI");
  configured_context = &actual; slot_id = 0; item_id = 18;
  check(native.on_before_download(&native, &browser, &item, &url, &before) == 1 &&
      continued == 1 && targets == 1 && refusals == 1,
      "native Chrome off-the-record before adoption cannot fall back to native Save As");
#endif
  shim_download_release_callbacks(0);
  if (failures == 0) puts("Private download boundary fixtures passed");
  configured_context = &private_profile; slot_id = 1; slot.context_kind = SHIM_CONTEXT_PRIVATE;
  int prior = refusals;
  check(shim_download_gate_save_page(&browser, IDC_SAVE_PAGE) == 1 &&
      refusals == prior + 1 && last_stage == SHIM_DOWNLOAD_SAVE_PAGE && last_owner == 1 &&
      last_refusal == SHIM_DOWNLOAD_PRIVATE, "Private Save Page command refuses before Chromium opens its save dialog");
  check(shim_download_gate_save_page(&browser, IDC_PRINT) == 0 && refusals == prior + 1,
      "unrelated Chrome commands are unchanged");
  configured_context = &ordinary; slot.context_kind = SHIM_CONTEXT_CONTENT;
  check(shim_download_gate_save_page(&browser, IDC_SAVE_PAGE) == 0 && refusals == prior + 1,
      "ordinary Save Page uses normal Chromium behavior");
  configured_context = &private_profile; slot_id = 0;
  check(shim_download_gate_save_page(&browser, IDC_SAVE_PAGE) == 1 &&
      refusals == prior + 2 && last_owner == 0, "a not-yet-adopted Private browser cannot Save Page");
  return failures != 0;
}
