//go:build linux

#include "shim_linux_private.h"
#include "shim_lifecycle_internal.h"

/* What a page opens as a tab (target=_blank, window.open without a size) keeps
 * window.opener and is a Gormlin tab, as on Windows and the Mac (shim_popup_tab_windows.c). CEF makes
 * the popup a child window of the shell at the opener's place. Its X window is
 * there only after on_after_created, so shim_linux_popup_attach takes it at the
 * first use of the tab. */

extern void goCefPopupTabAdopted(int handle, int opener_handle, int browser_id, int popup_id,
    int disposition, int matched_by, unsigned short* url, int url_len, long long private_elapsed_ms);
extern void goCefPopupTabFailed(int handle, int opener_handle, int popup_id, int cause,
    char* detail);

#define TAB_PENDING_MAX 16
enum { TAB_SHELL_GONE = 1, TAB_TABLE_FULL = 2, TAB_EXTRA_UNAVAILABLE = 3, TAB_SLOT_FAILED = 4,
       TAB_ABORTED = 5, TAB_UNREQUESTED_UNTRACKED = 6, TAB_OPENER_CLOSED = 7, TAB_ADOPTION_FAILED = 8 };
enum { MATCH_OPENER_ORDER = 2 };

typedef struct {
  int handle, opener_id, opener_handle, popup_id, disposition; /* handle 0: free */
} pending_tab_t;

static pending_tab_t g_tabs[TAB_PENDING_MAX];

static int refuse(int opener_handle, int popup_id, int cause, const char* detail) {
  goCefPopupTabFailed(0, opener_handle, popup_id, cause, (char*)detail);
  return 0;
}

int shim_popup_tab_prepare(int opener_handle, int opener_id, int popup_id, int disposition,
                           cef_window_info_t* wi, cef_dictionary_value_t** extra_info) {
  Window shell = (Window)(uintptr_t)shim_views_window_handle();
  shim_linux_native_t* opener = shim_linux_native(opener_handle);
  pending_tab_t* p = NULL;
  for (int i = 0; i < TAB_PENDING_MAX && p == NULL; i++)
    if (g_tabs[i].handle == 0) p = &g_tabs[i];
  if (!shell) return refuse(opener_handle, popup_id, TAB_SHELL_GONE, "");
  if (p == NULL) return refuse(opener_handle, popup_id, TAB_TABLE_FULL, "");
  /* As every tab of its kind: a secure popup gets no WebMCP polyfill. */
  int kind = shim_popup_opener_kind(opener_handle);
  cef_dictionary_value_t* extra = extra_info != NULL && shim_kind_is_host_readable(kind)
      ? shim_webmcp_extra_info(WEBMCP_KIND_PAGE) : NULL;
  if (extra == NULL && (extra_info == NULL || kind != SHIM_CONTEXT_SECURE))
    return refuse(opener_handle, popup_id, TAB_EXTRA_UNAVAILABLE, "");
  int handle = shim_table_alloc();
  shim_slot_t* slot = handle ? shim_slot_get(handle) : NULL;
  shim_linux_native_t* state = slot ? calloc(1, sizeof(*state)) : NULL;
  if (state == NULL) {
    if (extra) extra->base.release(&extra->base);
    if (handle) shim_table_free(handle);
    return refuse(opener_handle, popup_id, TAB_SLOT_FAILED, shim_creation_error());
  }
  slot->context_kind = kind;
  slot->popup_opener = opener_handle;
  slot->owner_state = state;
  state->handle = handle;
  state->width = 800; state->height = 600; /* the stage places it when it is shown */
  if (opener) {
    state->x = opener->x; state->y = opener->y;
    state->width = opener->width; state->height = opener->height;
  }
  state->geometry_revision = 1;
  if (*extra_info != NULL) (*extra_info)->base.release(&(*extra_info)->base);
  *extra_info = extra; /* CEF takes this reference; NULL for a secure popup */
  wi->parent_window = (cef_window_handle_t)shell;
  wi->bounds.x = state->x; wi->bounds.y = state->y;
  wi->bounds.width = state->width; wi->bounds.height = state->height;
  wi->runtime_style = CEF_RUNTIME_STYLE_CHROME; /* must match the opener */
  *p = (pending_tab_t){handle, opener_id, opener_handle, popup_id, disposition};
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

/* Returns 1 when browser is a tab popup: the opener has a pending tab request. */
int shim_popup_tab_adopt(cef_browser_t* browser, int opener_id) {
  static unsigned short url[SHIM_POPUP_URL_CAP];
  pending_tab_t* p = exact_pending(opener_id, shim_lifecycle_popup_id(browser));
  if (p == NULL) return 0;
  pending_tab_t t = *p;
  int id = browser->get_identifier(browser);
  memset(p, 0, sizeof(*p));
  shim_slot_t* slot = shim_slot_get(t.handle);
  if (slot == NULL || slot->retiring || slot->browser != NULL) {
    goCefPopupTabFailed(t.handle, t.opener_handle, t.popup_id, TAB_UNREQUESTED_UNTRACKED,
                        (char*)"tab_slot_not_available");
    return 0;
  }
  browser->base.add_ref(&browser->base); /* the slot's owned ref */
  slot->browser = browser;
  slot->browser_id = id;
  shim_lifecycle_adopted(browser, t.handle);
  int n = shim_popup_request_take(opener_id, t.popup_id, url);
  shim_emit_event(t.handle, SHIM_EV_CREATED, NULL, id);
  goCefPopupTabAdopted(t.handle, t.opener_handle, id, t.popup_id, t.disposition,
                       MATCH_OPENER_ORDER, n > 0 ? url : NULL, n > 0 ? n : 0,
                       shim_private_popup_elapsed(browser));
  return 1;
}

/* Takes the popup's X window once CEF has made it, off the screen until the
 * tab is shown. */
void shim_linux_popup_attach(shim_slot_t* slot, shim_linux_native_t* state) {
  shim_lifecycle_browser_t* entry = slot->browser ? shim_lifecycle_find_browser(slot->browser) : NULL;
  Display* display = p_cef_get_xdisplay ? p_cef_get_xdisplay() : NULL;
  if (!display || !entry || entry->popup_id < 0 || !entry->window_token) return; /* popup_id < 0: no page opened it */
  shim_lifecycle_bind_browser_window(entry);
  if (!entry->window_bound) return;
  cef_browser_host_t* host = slot->browser->get_host(slot->browser);
  state->browser = host ? (Window)host->get_window_handle(host) : 0;
  if (host) host->base.release(&host->base);
  if (!state->browser) return;
  Window root = 0, parent = 0, *children = NULL;
  unsigned int count = 0;
  int read = XQueryTree(display, state->browser, &root, &parent, &children, &count) != 0;
  if (children) XFree(children);
  if (!read || parent != (Window)(uintptr_t)shim_views_window_handle())
    goCefPopupTabFailed(state->handle, slot->popup_opener, entry->popup_id, TAB_ADOPTION_FAILED,
                        (char*)"popup_window_not_inside_the_shell");
  if (!state->visible) XUnmapWindow(display, state->browser);
  XMoveResizeWindow(display, state->browser, shim_linux_browser_x(state), state->y,
                    (unsigned int)state->width, (unsigned int)state->height);
  (void)shim_linux_apply_region(state);
  XSync(display, False);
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