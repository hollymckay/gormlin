//go:build windows || darwin || linux

#include "shim_internal.h"

extern int goCefPrivatePopupPolicy(int, unsigned short*, int);
extern void goCefPrivatePopupOutcome(int, unsigned short*, int, char*);

static int in_private_session(cef_browser_t* browser) {
  cef_request_context_t* expected = shim_private_context();
  if (!expected) return 0;
  cef_browser_host_t* host = browser->get_host(browser);
  cef_request_context_t* actual = host ? host->get_request_context(host) : NULL;
  if (host) host->base.release(&host->base);
  if (!actual) return 0;
  expected->base.base.add_ref(&expected->base.base);
  int isolated = actual->is_same(actual, expected) &&
                 !shim_context_shares_other(actual, SHIM_CONTEXT_PRIVATE);
  if (isolated) {
    cef_string_userfree_t path = actual->get_cache_path(actual);
    isolated = !path || !path->length;
    if (path) p_cef_string_userfree_utf16_free(path);
  }
  actual->base.base.release(&actual->base.base);
  return isolated;
}

void shim_private_popup_refused(int handle, const cef_string_t* url, const char* cause) {
  goCefPrivatePopupOutcome(handle, url ? (unsigned short*)url->str : NULL,
                           url ? (int)url->length : 0, (char*)cause);
}

int shim_private_popup_admitted(shim_lifecycle_browser_t* opener,
    cef_browser_t* browser, const cef_string_t* url, cef_window_open_disposition_t disposition) {
  if (goCefPrivatePopupPolicy(opener->handle, url ? (unsigned short*)url->str : NULL,
                             url ? (int)url->length : 0)) return 0;
  if (!in_private_session(browser)) {
    shim_private_popup_refused(opener->handle, url, "private_context_unavailable");
    return 0;
  }
  if (!opener->handle || shim_table_find_by_browser_id(opener->browser_id) != opener->handle ||
      shim_popup_opener_kind(opener->handle) != SHIM_CONTEXT_PRIVATE ||
      (disposition != CEF_WOD_NEW_FOREGROUND_TAB && disposition != CEF_WOD_NEW_BACKGROUND_TAB &&
       disposition != CEF_WOD_NEW_POPUP && disposition != CEF_WOD_NEW_WINDOW)) {
    shim_private_popup_refused(opener->handle, url, "private_tab_route_unavailable");
    return 0;
  }
  /* Chromium creates this WebContents using the opener's BrowserContext.
   * Allow CEF's creation only with that exact context and a reserved tab. */
  return 1;
}

void shim_private_popup_fail_created(shim_lifecycle_browser_t* entry,
                                    cef_browser_t* browser, const char* cause) {
  shim_private_popup_refused(entry->popup.opener_handle, NULL, cause);
  entry->close_on_created = 0; /* The forced close below replaces the ordinary close. */
  /* This browser never had a published tab. Do not let an unowned window
   * survive or give its document a beforeunload veto. */
  cef_browser_host_t* host = browser->get_host(browser);
  if (host) {
    host->close_browser(host, 1);
    host->base.release(&host->base);
  }
}

int shim_private_popup_adopt(shim_lifecycle_browser_t* entry, cef_browser_t* browser) {
  if (entry->close_on_created || !in_private_session(browser)) {
    shim_popup_tab_abort(entry->opener_id, entry->popup_id);
    shim_popup_request_drop(entry->opener_id, entry->popup_id, 0);
    shim_private_popup_fail_created(entry, browser, entry->close_on_created
        ? "opener_closed_before_creation" : "private_context_unavailable");
    return 1;
  }
  if (!shim_popup_tab_adopt(browser, entry->opener_id) || !entry->adopted) {
    shim_popup_request_drop(entry->opener_id, entry->popup_id, 0);
    shim_private_popup_fail_created(entry, browser, "popup_adoption_failed");
  }
  return 1;
}

long long shim_private_popup_elapsed(cef_browser_t* browser) {
  shim_lifecycle_browser_t* entry = shim_lifecycle_find_browser(browser);
  return entry && entry->kind == SHIM_CONTEXT_PRIVATE && entry->popup_id >= 0
      ? (long long)(GetTickCount64() - entry->popup_started) : -1;
}
