//go:build darwin

#import <AppKit/AppKit.h>
#include "shim_mac_page_window.h"

/* A page NEW_FOREGROUND_TAB / NEW_BACKGROUND_TAB popup keeps window.opener and
 * becomes a Gormlin tab, as on Windows (shim_popup_tab_windows.c). CEF creates
 * the popup browser and its BrowserView; on_after_created adopts the browser
 * into a reserved slot, and the opener view delegate hands the popup view to
 * shim_mac_page_window_for_popup, which gives it its own page window. */

extern void goCefPopupTabAdopted(int handle, int opener_handle, int browser_id, int popup_id,
    int disposition, int matched_by, unsigned short* url, int url_len, long long private_elapsed_ms);
extern void goCefPopupTabFailed(int handle, int opener_handle, int popup_id, int cause,
    char* detail);

#define TAB_PENDING_MAX 16
enum { TAB_SHELL_GONE = 1, TAB_TABLE_FULL = 2, TAB_EXTRA_UNAVAILABLE = 3, TAB_SLOT_FAILED = 4,
       TAB_ABORTED = 5, TAB_UNREQUESTED_UNTRACKED = 6, TAB_OPENER_CLOSED = 7 };
enum { MATCH_OPENER_ORDER = 2 };

typedef struct {
  int handle, opener_id, opener_handle, popup_id, disposition; /* handle 0: free */
} pending_tab_t;

static pending_tab_t g_tabs[TAB_PENDING_MAX];

/* Retained as a compatibility projection only; adoption never uses sequence. */
unsigned long long shim_popup_seq_next(void) { return 0; }
/* Mac popups that are not tabs use CEF's own window; no Gormlin frames exist. */
unsigned long long shim_popup_frame_oldest(int opener_id) { (void)opener_id; return 0; }

static int refuse(int opener_handle, int popup_id, int cause, const char* detail) {
  goCefPopupTabFailed(0, opener_handle, popup_id, cause, (char*)detail);
  return 0;
}

int shim_popup_tab_prepare(int opener_handle, int opener_id, int popup_id, int disposition,
                           cef_window_info_t* wi, cef_dictionary_value_t** extra_info) {
  pending_tab_t* p = NULL;
  (void)wi; /* a Views popup ignores window_info; geometry is the opener stage */
  for (int i = 0; i < TAB_PENDING_MAX && p == NULL; i++)
    if (g_tabs[i].handle == 0) p = &g_tabs[i];
  shim_mac_content_t* opener = shim_mac_content_get(opener_handle);
  if (!g_window) return refuse(opener_handle, popup_id, TAB_SHELL_GONE, "shell_window_missing");
  if (p == NULL) return refuse(opener_handle, popup_id, TAB_TABLE_FULL, "");
  /* As every tab of its kind: a secure popup gets no WebMCP polyfill. */
  int kind = shim_popup_opener_kind(opener_handle);
  cef_dictionary_value_t* extra = extra_info != NULL && shim_kind_is_host_readable(kind)
      ? shim_webmcp_extra_info(WEBMCP_KIND_PAGE) : NULL;
  if (extra == NULL && (extra_info == NULL || kind != SHIM_CONTEXT_SECURE))
    return refuse(opener_handle, popup_id, TAB_EXTRA_UNAVAILABLE, "");
  int handle = shim_table_alloc();
  if (handle == 0) {
    if (extra) extra->base.release(&extra->base);
    return refuse(opener_handle, popup_id, TAB_SLOT_FAILED, shim_creation_error());
  }
  shim_slot_get(handle)->context_kind = kind;
  shim_slot_get(handle)->popup_opener = opener_handle;
  shim_mac_content_t* r = shim_mac_content_reserve(handle);
  if (!r) {
    if (extra) extra->base.release(&extra->base);
    shim_table_free(handle);
    return refuse(opener_handle, popup_id, TAB_SLOT_FAILED, "mac_content_state_unavailable");
  }
  r->width = 800; r->height = 600; /* the stage places it when it is shown */
  if (opener) { r->x = opener->x; r->y = opener->y; r->width = opener->width; r->height = opener->height; }
  if (*extra_info != NULL) (*extra_info)->base.release(&(*extra_info)->base);
  *extra_info = extra; /* CEF takes this reference; NULL for a secure popup */
  memset(p, 0, sizeof(*p));
  p->handle = handle;
  p->opener_id = opener_id;
  p->opener_handle = opener_handle;
  p->popup_id = popup_id;
  p->disposition = disposition;
  shim_mac_page_receipt("popup_tab_prepared", handle, 0, 0, r->x, r->y, r->width, r->height,
                        "reserved_slot_for_tab_popup");
  return 1;
}

static pending_tab_t* exact_pending(int opener_id, int popup_id) {
  if (popup_id < 0) return NULL;
  for (int i = 0; i < TAB_PENDING_MAX; i++)
    if (g_tabs[i].handle != 0 && g_tabs[i].opener_id == opener_id &&
        g_tabs[i].popup_id == popup_id) return &g_tabs[i];
  return NULL;
}

int shim_popup_tab_reserved(int opener_id, int popup_id) {
  return exact_pending(opener_id, popup_id) != NULL;
}

/* Returns 1 when browser is a tab popup: the opener has a pending tab request.
 * It is then in the slot table and its page window follows from the view. */
int shim_popup_tab_adopt(cef_browser_t* browser, int opener_id) {
  static unsigned short url[SHIM_POPUP_URL_CAP];
  int popup_id = shim_lifecycle_popup_id(browser);
  pending_tab_t* p = exact_pending(opener_id, popup_id);
  pending_tab_t t;
  int id = browser->get_identifier(browser), n;
  if (p == NULL) return 0;
  t = *p;
  memset(p, 0, sizeof(*p));
  shim_slot_t* slot = shim_slot_get(t.handle);
  if (slot == NULL || slot->retiring || slot->browser != NULL) {
    goCefPopupTabFailed(t.handle, t.opener_handle, t.popup_id, TAB_UNREQUESTED_UNTRACKED,
                        (char*)"tab_slot_not_available");
    return 0; /* Keep CEF's native default window; its lifecycle entry still owns it. */
  }
  browser->base.add_ref(&browser->base); /* the slot owned ref */
  slot->browser = browser;
  slot->browser_id = id;
  shim_mac_content_t* r = slot->mac_content;
  if (r) r->browser_id = id;
  shim_lifecycle_adopted(browser, t.handle);
  n = t.popup_id >= 0 ? shim_popup_request_take(opener_id, t.popup_id, url) : -1;
  shim_mac_page_receipt("popup_tab_adopted", t.handle, id, 0, r ? r->x : 0, r ? r->y : 0,
                        r ? r->width : 0, r ? r->height : 0, "window_follows_popup_view");
  shim_emit_event(t.handle, SHIM_EV_CREATED, NULL, id);
  goCefPopupTabAdopted(t.handle, t.opener_handle, id, t.popup_id, t.disposition,
                       MATCH_OPENER_ORDER, n > 0 ? url : NULL, n > 0 ? n : 0,
                       shim_private_popup_elapsed(browser));
  return 1;
}

/* Releases reserved tab slots: one popup CEF aborted, or (popup_id < 0) all of
 * a closing opener, for which CEF reports no abort. */
void shim_popup_tab_abort(int opener_id, int popup_id) {
  for (int i = 0; i < TAB_PENDING_MAX; i++) {
    pending_tab_t* p = &g_tabs[i];
    if (p->handle == 0 || p->opener_id != opener_id || (popup_id >= 0 && p->popup_id != popup_id))
      continue;
    goCefPopupTabFailed(p->handle, p->opener_handle, p->popup_id,
                        popup_id >= 0 ? TAB_ABORTED : TAB_OPENER_CLOSED, "");
    shim_table_free(p->handle);
    memset(p, 0, sizeof(*p));
  }
}
