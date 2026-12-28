//go:build windows

#include "shim_internal.h"
#include "shim_secure_capture.h"
#include "shim_popup_frame_lifetime_windows.h"

/* A page's NEW_FOREGROUND_TAB/NEW_BACKGROUND_TAB popup is created by CEF as a Chrome
 * child of the shell, window.opener intact, and adopted into the slot table as a tab. */

extern void goCefPopupTabAdopted(int handle, int opener_handle, int browser_id, int popup_id,
    int disposition, int matched_by, unsigned short* url, int url_len, long long private_elapsed_ms);
extern void goCefPopupTabFailed(int handle, int opener_handle, int popup_id, int cause,
    char* detail);

#define TAB_PENDING_MAX 16
enum { TAB_SHELL_GONE = 1, TAB_TABLE_FULL = 2, TAB_EXTRA_UNAVAILABLE = 3, TAB_SLOT_FAILED = 4,
       TAB_ABORTED = 5, TAB_UNREQUESTED_UNTRACKED = 6, TAB_OPENER_CLOSED = 7,
       TAB_ADOPTION_FAILED = 8 };
enum { MATCH_ROOT_SHELL = 1, MATCH_EXACT_NO_WIDGET = 4 };

typedef struct {
  int handle, opener_id, opener_handle, popup_id, disposition; /* handle 0: free */
  RECT rect; /* opener tab bounds in shell client pixels; empty when unknown */
} pending_tab_t;

static pending_tab_t g_tabs[TAB_PENDING_MAX];
static unsigned long long g_popup_seq;

/* Retained as a compatibility sequence projection, never an ownership key. */
unsigned long long shim_popup_seq_next(void) { return ++g_popup_seq; }

static HWND shell_window(void) {
  HWND shell = (HWND)(ULONG_PTR)shim_views_window_handle();
  return shell != NULL && IsWindow(shell) ? shell : NULL;
}

static HWND browser_window(cef_browser_t* browser) {
  cef_browser_host_t* host = browser != NULL ? browser->get_host(browser) : NULL;
  HWND hwnd;
  if (host == NULL) return NULL;
  hwnd = (HWND)host->get_window_handle(host);
  host->base.release(&host->base);
  return hwnd;
}

static UINT shell_dpi(HWND shell) {
  typedef UINT (WINAPI *get_dpi_t)(HWND);
  get_dpi_t get_dpi = (get_dpi_t)(void*)GetProcAddress(GetModuleHandleW(L"user32.dll"), "GetDpiForWindow");
  UINT dpi = get_dpi != NULL ? get_dpi(shell) : 96;
  return dpi != 0 ? dpi : 96;
}

static int refuse(int opener_handle, int popup_id, int cause, const char* detail) {
  goCefPopupTabFailed(0, opener_handle, popup_id, cause, (char*)detail);
  return 0;
}

int shim_popup_tab_prepare(int opener_handle, int opener_id, int popup_id, int disposition,
                           cef_window_info_t* wi, cef_dictionary_value_t** extra_info) {
  HWND shell = shell_window(), opener = browser_window(shim_table_get(opener_handle));
  pending_tab_t* p = NULL;
  cef_dictionary_value_t* extra;
  RECT r;
  UINT dpi;
  int handle, kind = shim_popup_opener_kind(opener_handle);
  for (int i = 0; i < TAB_PENDING_MAX && p == NULL; i++)
    if (g_tabs[i].handle == 0) p = &g_tabs[i];
  if (shell == NULL) return refuse(opener_handle, popup_id, TAB_SHELL_GONE, "");
  if (p == NULL) return refuse(opener_handle, popup_id, TAB_TABLE_FULL, "");
  /* As every tab of its kind: a secure popup gets no WebMCP polyfill. */
  extra = extra_info != NULL && shim_kind_is_host_readable(kind)
              ? shim_webmcp_extra_info(WEBMCP_KIND_PAGE) : NULL;
  if (extra == NULL && (extra_info == NULL || kind != SHIM_CONTEXT_SECURE))
    return refuse(opener_handle, popup_id, TAB_EXTRA_UNAVAILABLE, "");
  handle = shim_table_alloc();
  if (handle == 0) {
    if (extra != NULL) extra->base.release(&extra->base);
    return refuse(opener_handle, popup_id, TAB_SLOT_FAILED, shim_creation_error());
  }
  shim_slot_get(handle)->context_kind = kind;
  shim_slot_get(handle)->popup_opener = opener_handle;
  if (*extra_info != NULL) (*extra_info)->base.release(&(*extra_info)->base);
  *extra_info = extra; /* CEF takes this reference; NULL for a secure popup */
  SetRectEmpty(&r);
  if (opener != NULL && GetWindowRect(opener, &r)) MapWindowPoints(NULL, shell, (POINT*)&r, 2);
  else GetClientRect(shell, &r); /* the stage places it when it is shown */
  memset(p, 0, sizeof(*p));
  p->handle = handle;
  p->opener_id = opener_id;
  p->opener_handle = opener_handle;
  p->popup_id = popup_id;
  p->disposition = disposition;
  p->rect = r;
  dpi = shell_dpi(shell);
  wi->parent_window = kind == SHIM_CONTEXT_SECURE ? shim_secure_hidden_parent() : shell;
  wi->style = WS_CHILD | WS_CLIPCHILDREN | WS_CLIPSIBLINGS | WS_TABSTOP;
  wi->ex_style = WS_EX_NOACTIVATE; /* CEF shows it unfocused; Gormlin presents and focuses */
  wi->bounds.x = MulDiv(r.left, 96, (int)dpi);
  wi->bounds.y = MulDiv(r.top, 96, (int)dpi);
  wi->bounds.width = MulDiv(r.right - r.left, 96, (int)dpi);
  wi->bounds.height = MulDiv(r.bottom - r.top, 96, (int)dpi);
  wi->runtime_style = CEF_RUNTIME_STYLE_CHROME; /* must match the opener */
  return 1;
}

static pending_tab_t* exact_pending(int opener_id, int popup_id) {
  if (popup_id < 0) return NULL;
  for (int i = 0; i < TAB_PENDING_MAX; i++)
    if (g_tabs[i].handle != 0 && g_tabs[i].opener_id == opener_id &&
        g_tabs[i].popup_id == popup_id) return &g_tabs[i];
  return NULL;
}
int shim_popup_tab_reserved(int opener_id,int popup_id){return exact_pending(opener_id,popup_id)!=NULL;}

static void fail_pending_tab(pending_tab_t* p, int cause, const char* detail) {
  pending_tab_t failed;
  shim_slot_t* slot;
  if (p == NULL) return;
  failed = *p;
  memset(p, 0, sizeof(*p));
  slot = shim_slot_get(failed.handle);
  if (slot != NULL && !slot->retiring && slot->browser == NULL)
    shim_table_free(failed.handle);
  goCefPopupTabFailed(failed.handle, failed.opener_handle, failed.popup_id, cause, (char*)detail);
}

/* Returns 1 when the exact tab reservation was adopted or failed closed. A
 * missing exact match is never allowed to consume a different popup request. */
int shim_popup_tab_adopt(cef_browser_t* browser, int opener_id) {
  static unsigned short url[SHIM_POPUP_URL_CAP];
  HWND hwnd = browser_window(browser), shell = shell_window();
  HWND root = hwnd != NULL ? GetAncestor(hwnd, GA_ROOT) : NULL;
  int popup_id = shim_lifecycle_popup_id(browser);
  pending_tab_t* p = exact_pending(opener_id, popup_id);
  pending_tab_t t;
  int frame_pending = shim_popup_frame_pending(opener_id, popup_id);
  int id = browser->get_identifier(browser), match = MATCH_ROOT_SHELL, n;
  int opener_handle = shim_table_find_by_browser_id(opener_id);
  shim_slot_t* slot;
  if (opener_handle == 0) opener_handle = shim_popup_opener_handle(opener_id);
  shim_lifecycle_browser_t* entry = shim_lifecycle_find_browser(browser);
  if (p && entry && entry->profile) {
    /* CEF may already have shown its child. Its hidden ancestor kept it
     * off screen. Hide the child itself before moving it to the live shell. */
    const char* cause = NULL;
    DWORD error = 0;
    if (!shim_profile_show_allowed(entry->profile)) cause = "secure_signed_out";
    else if (!hwnd || root != shim_secure_hidden_parent() || !shell) cause = "native_parent_mismatch";
    else {
      ShowWindow(hwnd, SW_HIDE);
      if ((GetWindowLongPtrW(hwnd, GWL_STYLE) & WS_VISIBLE) != 0)
        cause = "native_hide_unconfirmed";
      else if (!SetParent(hwnd, shell)) {
        cause = "native_parent_attach_failed";
        error = GetLastError();
      }
    }
    if (cause) {
      shim_secure_surface_receipt("page_window", (char*)cause, "show_refused", entry->profile, id, error);
      fail_pending_tab(p, TAB_ADOPTION_FAILED, cause);
      entry->close_on_created = 1;
      return 1;
    }
    root = shell;
  }
  if (root != NULL && root != shell) {
    if (p == NULL) return 0; /* another exact frame/default window may own this route */
    fail_pending_tab(p, TAB_ADOPTION_FAILED, "exact_popup_window_root_mismatch");
    return 1;
  }
  if (p == NULL) {
    if (root == NULL && frame_pending) return 0; /* exact frame adapter owns this popup */
    goCefPopupTabFailed(0, opener_handle, popup_id, TAB_ADOPTION_FAILED,
                        "no_exact_pending_lifecycle_match");
    return 1;
  }
  if (frame_pending) {
    fail_pending_tab(p, TAB_ADOPTION_FAILED, "duplicate_exact_popup_reservations");
    return 1;
  }
  memset(&t, 0, sizeof(t));
  t = *p;
  memset(p, 0, sizeof(*p));
  if (root == NULL) match = MATCH_EXACT_NO_WIDGET;
  slot = shim_slot_get(t.handle);
  if (slot == NULL || slot->retiring || slot->browser != NULL) {
    goCefPopupTabFailed(t.handle, t.opener_handle, t.popup_id, TAB_UNREQUESTED_UNTRACKED,
                        (char*)(t.handle == 0 ? shim_creation_error() : "tab_slot_not_available"));
    return 1;
  }
  browser->base.add_ref(&browser->base); /* the slot's owned ref */
  slot->browser = browser;
  slot->browser_id = id;
  shim_lifecycle_adopted(browser, t.handle);
  /* Exact stage pixels; a background tab waits behind the active one. */
  if (hwnd != NULL && !IsRectEmpty(&t.rect))
    SetWindowPos(hwnd, t.disposition == CEF_WOD_NEW_BACKGROUND_TAB ? HWND_BOTTOM : HWND_TOP,
                 t.rect.left, t.rect.top, t.rect.right - t.rect.left, t.rect.bottom - t.rect.top,
                 SWP_NOACTIVATE);
  n = t.popup_id >= 0 ? shim_popup_request_take(opener_id, t.popup_id, url) : -1;
  shim_emit_event(t.handle, SHIM_EV_CREATED, NULL, id);
  goCefPopupTabAdopted(t.handle, t.opener_handle, id, t.popup_id, t.disposition, match,
                       n > 0 ? url : NULL, n > 0 ? n : 0, shim_private_popup_elapsed(browser));
  return 1;
}

/* Releases reserved tab slots: one popup CEF aborted, or (popup_id < 0) all of
 * a closing opener's, for which CEF reports no abort. */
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
