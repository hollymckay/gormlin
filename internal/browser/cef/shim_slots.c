//go:build windows || darwin || linux

#include "shim_internal.h"
#include "shim_download.h"
#include <limits.h>
#if defined(__APPLE__)
#include "shim_presentation_mac.h"
#endif
#if defined(_WIN32)
#include "shim_content_close_windows.h"
#include "shim_browser_watch.h"
#endif

extern void goCefFileScopeRetired(int handle); /* file_navigation.go */

static shim_slot_t* first_slot;
static shim_slot_t* last_slot;
static uint64_t next_handle = 1;
static const char* creation_cause = "none";

const char* shim_creation_error(void) { return creation_cause; }
void shim_creation_begin(void) { creation_cause = "none"; }
int shim_creation_fail(const char* cause) {
  creation_cause = cause;
  return 0;
}

shim_slot_t* shim_slot_get(int handle) {
  if (handle <= 0) return NULL;
  for (shim_slot_t* slot = first_slot; slot; slot = slot->next) {
    if (slot->handle == handle) return slot;
    if (slot->handle > handle) break;
  }
  return NULL;
}

int shim_native_next(int after_handle) {
  for (shim_slot_t* slot = first_slot; slot; slot = slot->next)
    if (!slot->retiring && slot->handle > after_handle) return slot->handle;
  return 0;
}

int shim_table_next(int after_handle) {
  for (shim_slot_t* slot = first_slot; slot; slot = slot->next)
    if (!slot->retiring && !slot->kept && slot->handle > after_handle) return slot->handle;
  return 0;
}

int shim_table_alloc(void) {
  shim_creation_begin();
  if (next_handle > INT32_MAX)
    return shim_creation_fail("native_handle_int32_exhausted");
  shim_slot_t* slot = calloc(1, sizeof(*slot));
  if (!slot) return shim_creation_fail("browser_slot_allocation_failed");
  slot->handle = (int)next_handle++;
  slot->browser_id = -1;
  if (last_slot) last_slot->next = slot;
  else first_slot = slot;
  last_slot = slot;
#if defined(_WIN32)
  if (!shim_owner_reserve(slot->handle)) {
    int handle = slot->handle;
    shim_table_free(handle);
    return shim_creation_fail("browser_owner_state_allocation_failed");
  }
#endif
  return slot->handle;
}

cef_browser_t* shim_table_get(int handle) {
  shim_slot_t* slot = shim_slot_get(handle);
  return slot && !slot->retiring ? slot->browser : NULL;
}

int shim_table_find_by_browser_id(int browser_id) {
  if (browser_id < 0) return 0;
  for (shim_slot_t* slot = first_slot; slot; slot = slot->next)
    if (!slot->retiring && !slot->kept && slot->browser_id == browser_id) return slot->handle;
  return 0;
}

void shim_table_free(int handle) {
  shim_slot_t* slot = shim_slot_get(handle);
  if (!slot || slot->retiring) return;
  slot->retiring = 1;
  /* Keep lookup available to subsystem cleanup, but exclude new operations
   * and browser-ID callbacks before any native release can re-enter CEF. */
#if defined(__APPLE__)
  if (slot->browser) shim_mac_content_before_close(handle);
  else shim_mac_content_forget(handle);
#endif
#if defined(_WIN32)
  /* A page browser's teardown may still post WM_CLOSE to the shell. An asked
   * page's window leaves the shell first, and the last page tab to go lets a
   * quit that waited on the pages close the shell. */
  if (shim_kind_is_page(slot->context_kind) && slot->view == NULL && slot->browser != NULL) {
    shim_page_close_retiring(handle);
    shim_content_close_teardown(handle);
  }
#endif
  shim_views_before_close(handle);
  shim_owner_forget(handle);
  shim_ax_retire(handle);
  shim_page_canvas_retire(slot);
  goCefFileScopeRetired(handle);
  cef_browser_t* browser = slot->browser;
  int browser_id = slot->browser_id;
  shim_download_save_as_forget_browser(browser_id);
  slot->browser = NULL;
  free(slot->owner_state);
  slot->owner_state = NULL;
  free(slot->agent_frame);
  slot->agent_frame = NULL;
  free(slot->fetch_navigation);
  slot->fetch_navigation = NULL;
  /* Cleanup can retire other slots. Find our predecessor afresh afterward. */
  shim_slot_t* previous = NULL;
  for (shim_slot_t* current = first_slot; current != slot; current = current->next)
    previous = current;
  if (previous) previous->next = slot->next;
  else first_slot = slot->next;
  if (last_slot == slot) last_slot = previous;
  free(slot);
#if defined(_WIN32)
  /* The watch keeps this reference until nothing else holds the browser,
   * then frees it and says so (gormlin_bugs:591). */
  shim_browser_watch_closed(handle, browser_id, browser);
#else
  if (browser) browser->base.release(&browser->base);
  (void)browser_id;
#endif
}
