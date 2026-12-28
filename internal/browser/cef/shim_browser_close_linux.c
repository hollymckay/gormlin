//go:build linux

#include "shim_internal.h"
#include "shim_linux_private.h"

/* A Views shell close must reach the CEF-owned top-level window. Intercepting
 * it leaves the BrowserView alive, so BeforeClose never arrives and shutdown
 * attempts to tear down CEF while the view still has observers. Content tabs
 * retain their separate close path: closing one must not close the shell. */
int CEF_CALLBACK shim_on_do_close(cef_life_span_handler_t* self,
                                  cef_browser_t* browser) {
  int handle;
  (void)self;
  if (browser == NULL) return 1;
  /* A kept browser still has its native child until this close. */
  shim_lifecycle_browser_t* entry = shim_lifecycle_find_browser(browser);
  handle = entry ? entry->handle : 0;
  if (handle == 0 && shim_popup_tracked(browser->get_identifier(browser))) return 0;
  if (handle > 0 && shim_views_is_handle(handle) &&
      shim_slot_get(handle)->context_kind == SHIM_CONTEXT_SHELL) return 0;
  /* Let CEF close its native content child. Returning true here would skip
   * CloseHostWindow; destroying the XID ourselves does not retire CEF's
   * browser object or deliver BeforeClose. */
  if (handle > 0 && shim_kind_is_page(shim_slot_get(handle)->context_kind) &&
      shim_linux_native(handle)) return 0;
  return 1;
}
