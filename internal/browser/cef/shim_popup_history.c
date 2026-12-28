//go:build windows || darwin || linux

#include "shim_internal.h"

/* Whether a popup ever committed a document of its own. A blank popup
 * (window.open() or window.open('about:blank')) shows the initial empty
 * document or about:blank, and either one carries its opener's origin; the
 * engine's session history then holds nothing but about:blank. Any other
 * address in that history is a document the popup loaded for itself. CEF
 * visits the entries inside the call when it is made on the UI thread. */

typedef struct {
  cef_navigation_entry_visitor_t api;
  int own;
} history_visitor_t;

int shim_url_is_blank(const cef_string_t* url) {
  static const char blank[] = "about:blank";
  const int n = (int)(sizeof(blank) - 1);
  const unsigned short* s;
  if (url == NULL || url->str == NULL || url->length == 0) return 1;
  s = (const unsigned short*)url->str;
  if (!shim_utf16_has_prefix(s, (int)url->length, blank)) return 0;
  return (int)url->length == n || s[n] == '#' || s[n] == '?';
}

static int CEF_CALLBACK visit_entry(cef_navigation_entry_visitor_t* self,
                                    cef_navigation_entry_t* entry, int current,
                                    int index, int total) {
  history_visitor_t* v = (history_visitor_t*)self;
  cef_string_userfree_t url = NULL;
  (void)current; (void)index; (void)total;
  if (entry == NULL) return 1;
  if (entry->get_url != NULL) url = entry->get_url(entry);
  if (!shim_url_is_blank(url)) v->own++;
  if (url != NULL && p_cef_string_userfree_utf16_free != NULL)
    p_cef_string_userfree_utf16_free((void*)url);
  /* CEF's C++ to C wrappers hand temporary refs to callback arguments. */
  entry->base.release(&entry->base);
  return v->own == 0; /* the first document of its own settles it */
}

/* SHIM_POPUP_HISTORY_*: NONE for a browser that is not a popup. CEF UI thread. */
int shim_popup_history(cef_browser_t* browser) {
  if (browser == NULL || browser->is_popup == NULL || !browser->is_popup(browser))
    return SHIM_POPUP_HISTORY_NONE;
  return shim_page_history(browser);
}

int shim_page_history(cef_browser_t* browser) {
  cef_browser_host_t* host;
  history_visitor_t* v;
  int result;
  host = browser->get_host != NULL ? browser->get_host(browser) : NULL;
  if (host == NULL) return SHIM_POPUP_HISTORY_UNREADABLE;
  v = host->get_navigation_entries != NULL
          ? (history_visitor_t*)shim_nav_rc_new(sizeof(cef_navigation_entry_visitor_t),
                                                sizeof(history_visitor_t))
          : NULL;
  if (v == NULL) {
    host->base.release(&host->base);
    return SHIM_POPUP_HISTORY_UNREADABLE;
  }
  v->api.visit = visit_entry;
  v->api.base.add_ref(&v->api.base); /* consumed by the call */
  host->get_navigation_entries(host, &v->api, 0);
  host->base.release(&host->base);
  result = v->own > 0 ? SHIM_POPUP_HISTORY_OWN : SHIM_POPUP_HISTORY_BLANK;
  v->api.base.release(&v->api.base);
  return result;
}
