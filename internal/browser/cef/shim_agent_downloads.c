//go:build windows || darwin || linux

#include "shim_agent_downloads.h"
#include "shim_slot_state.h"

extern int goCefAgentDownloadBefore(unsigned long long epoch, unsigned long long token, int handle, unsigned int id,
    unsigned short* name, int name_len, unsigned short* mime, int mime_len, long long total, int interrupted, void* callback);
extern void goCefAgentDownloadUpdate(unsigned long long epoch, unsigned long long token, int handle, unsigned int id,
    int complete, int stopped, int interrupted, unsigned short* path, int path_len, long long received, long long total,
    void* callback);

static unsigned short* units(const cef_string_t* s) { return s != NULL ? (unsigned short*)s->str : NULL; }
static int length(const cef_string_t* s) { return s != NULL && s->str != NULL ? (int)s->length : 0; }
static void free_string(cef_string_userfree_t s) {
  if (s != NULL && p_cef_string_userfree_utf16_free != NULL) p_cef_string_userfree_utf16_free((void*)s);
}

int shim_agent_download_before(const shim_lifecycle_browser_t* page, cef_download_item_t* item,
    const cef_string_t* name, cef_before_download_callback_t* callback) {
  cef_string_userfree_t mime = item->get_mime_type(item);
  int held = goCefAgentDownloadBefore(page->epoch, page->token, page->handle, item->get_id(item),
      units(name), length(name), units(mime), length(mime), item->get_total_bytes(item),
      item->get_interrupt_reason(item) != 0, callback);
  free_string(mime);
  return held;
}

/* The path is empty until Chromium has given the file the target's name; its temporary name is never reported. */
void shim_agent_download_update(const shim_lifecycle_browser_t* page, cef_download_item_t* item,
    cef_download_item_callback_t* callback) {
  cef_string_userfree_t path = item->get_full_path(item);
  goCefAgentDownloadUpdate(page->epoch, page->token, page->handle, item->get_id(item), item->is_complete(item),
      item->is_canceled(item) || item->is_interrupted(item), item->get_interrupt_reason(item) != 0,
      units(path), length(path), item->get_received_bytes(item), item->get_total_bytes(item), callback);
  free_string(path);
}

/* Sets download.default_directory in the context of a live agent page, never in another; 1 when CEF took it. */
int shim_agent_download_folder(int handle, const unsigned short* dir, int len) {
  static const char pref[] = "download.default_directory";
  unsigned short units_of_pref[sizeof(pref) - 1];
  shim_slot_t* slot = shim_slot_get(handle);
  cef_browser_t* browser;
  cef_browser_host_t* host;
  cef_request_context_t* context;
  cef_value_t* value;
  cef_string_t name, path, error;
  int set = 0;
  if (slot == NULL || slot->retiring || slot->context_kind != SHIM_CONTEXT_AGENT || len <= 0 || p_cef_value_create == NULL)
    return 0;
  browser = shim_table_get(handle);
  host = browser != NULL ? browser->get_host(browser) : NULL;
  if (host == NULL) return 0;
  context = host->get_request_context(host);
  host->base.release(&host->base);
  if (context == NULL) return 0;
  value = context->base.set_preference != NULL ? p_cef_value_create() : NULL;
  if (value != NULL) {
    for (size_t i = 0; i < sizeof(pref) - 1; i++) units_of_pref[i] = (unsigned short)pref[i];
    shim_set_str(&name, units_of_pref, (int)(sizeof(pref) - 1));
    shim_set_str(&path, dir, len);
    value->set_string(value, &path); /* copies */
    memset(&error, 0, sizeof(error));
    set = context->base.set_preference(&context->base, &name, value, &error); /* consumes value */
    if (error.dtor != NULL) error.dtor(error.str);
  }
  context->base.base.release(&context->base.base);
  return set ? 1 : 0;
}

/* The table's three calls on a callback it holds (agent_downloads.go); NULL does nothing. */
void shim_agent_download_continue(void* callback, const unsigned short* path, int len) {
  cef_before_download_callback_t* cb = callback;
  cef_string_t target;
  if (cb == NULL) return;
  shim_set_str(&target, path, len);
  cb->cont(cb, &target, 0); /* copies the path; no dialog */
}

void shim_agent_download_cancel(void* callback) {
  cef_download_item_callback_t* cb = callback;
  if (cb != NULL) cb->cancel(cb);
}

void shim_agent_download_release(void* callback) {
  cef_base_ref_counted_t* base = callback;
  if (base != NULL) base->release(base);
}
