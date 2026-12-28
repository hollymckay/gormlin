//go:build windows || darwin || linux

/* CEF reports nothing more of a download once its browser is gone
 * (libcef/browser/download_manager_delegate_impl.cc, OnBrowserDestroyed and
 * OnDownloadUpdated): the file arrived, and its row stayed "in progress". So a
 * tab or popup window that is closed while a download of its runs leaves the
 * screen and Gormlin's lists at once, as if it had closed, and its browser is
 * kept, unseen, until the last update of its last download.
 *
 * What it showed is left first: about:blank takes its place, which stops its
 * sound and scripts and asks its beforeunload question as a close does (Stay
 * keeps the tab). One that never had a page of its own has nothing to leave.
 *
 * Only an ordinary close keeps a browser. A quit closes it for good, kept or
 * not. Secure and Private pages have no downloads. CEF UI thread only. */
#include "shim_internal.h"
#include "shim_download.h"
#include "shim_presentation_trace.h"
#include "include/capi/cef_task_capi.h"
#if defined(__APPLE__)
#include "shim_mac_popup_window.h"
#endif

extern void goCefBrowserKept(int handle, int browser_id, int event);
extern void goCefDownloadPopup(int owner, int browser_id, unsigned long long epoch,
                               unsigned long long browser_key, unsigned long long profile, int kind);
enum { EV_PAGE_LEAVING = 1, EV_KEPT = 2, EV_CLOSING = 3, EV_STILL_ON_SCREEN = 4, EV_CLOSE_FAILED = 5 };

int shim_download_keeps(const shim_lifecycle_browser_t* e) {
  return e != NULL && shim_lifecycle_phase == SHIM_LIFE_RUNNING && e->kind == SHIM_CONTEXT_CONTENT &&
         shim_download_running(e->browser_id);
}

static void keep(shim_lifecycle_browser_t* e) {
  cef_browser_t* browser = e->browser;
  int handle = e->handle, hidden = 1;
  e->closing = 0;
  if (handle > 0) {
    shim_show(handle, 0);
  } else {
    shim_lifecycle_bind_browser_window(e);
    hidden = shim_lifecycle_window_hide(e->root_window_token ? e->root_window_token : e->window_token);
#if defined(__APPLE__)
    shim_mac_popup_hidden(e->browser_id);
#endif
  }
  /* Stop tab lookups now. Only the lifecycle entry keeps the handle for native teardown. */
  if (handle > 0) shim_slot_get(handle)->retiring = SHIM_SLOT_KEPT;
  goCefBrowserKept(handle, e->browser_id, hidden ? EV_KEPT : EV_STILL_ON_SCREEN);
  shim_page_access_browser_kept(browser); /* its questions and popups, and a popup's own close event */
  if (handle > 0) {
    shim_presentation_event(SHIM_PRESENTATION_PAGE_CLOSED, handle);
    shim_emit_event(handle, SHIM_EV_BEFORECLOSE, NULL, 0);
  }
  shim_lifecycle_kept(e);
}

int shim_download_keep(shim_lifecycle_browser_t* e, uint64_t attempt) {
  static const unsigned short blank[] = {'a','b','o','u','t',':','b','l','a','n','k',0};
  if (e->kept) return shim_download_keeps(e);
  if (!shim_download_keeps(e)) return 0;
  int own = !e->initial_target;
  cef_frame_t* frame = own ? e->browser->get_main_frame(e->browser) : NULL;
  if (own && frame == NULL) return 0; /* no page to leave: closed as any other */
  e->close_attempt = e->join_attempt = attempt;
  e->declined = 0;
  if (!own) {
    keep(e);
    return 1;
  }
  e->closing = e->leaving = 1;
  goCefBrowserKept(e->handle, e->browser_id, EV_PAGE_LEAVING);
  cef_string_t url;
  shim_set_str(&url, blank, 11);
  frame->load_url(frame, &url);
  frame->base.release(&frame->base);
  return 1;
}

typedef struct {
  cef_task_t api;
  uint64_t key;
} close_task_t;

static void CEF_CALLBACK close_kept(cef_task_t* self) {
  shim_lifecycle_browser_t* e = shim_lifecycle_find(((close_task_t*)self)->key);
  if (e == NULL || e->retired || shim_download_running(e->browser_id)) return;
  int handle = e->handle, browser_id = e->browser_id;
  if (e->leaving) e->leaving = e->closing = 0; /* a page that never left is closed as any other */
  goCefBrowserKept(handle, browser_id, EV_CLOSING);
  if (shim_lifecycle_close(e->token, e->join_attempt, 0) <= 0)
    goCefBrowserKept(handle, browser_id, EV_CLOSE_FAILED);
}

/* Not from inside CEF's own callback: the close takes the browser away under it. */
static void close_soon(shim_lifecycle_browser_t* e) {
  close_task_t* task = p_cef_post_task != NULL
      ? (close_task_t*)shim_nav_rc_new(sizeof(cef_task_t), sizeof(*task)) : NULL;
  if (task != NULL) {
    task->api.execute = close_kept;
    task->key = e->token;
    if (p_cef_post_task(TID_UI, &task->api)) return; /* CEF adopts the task's reference */
  }
  goCefBrowserKept(e->handle, e->browser_id, EV_CLOSE_FAILED);
}

int shim_download_page_left(cef_browser_t* browser, const cef_string_t* url) {
  shim_lifecycle_browser_t* e = shim_lifecycle_find_browser(browser);
  if (e == NULL) return 0;
  if (e->kept) return 1;
  if (!shim_url_is_blank(url)) e->initial_target = 0;
  if (!e->leaving || !shim_url_is_blank(url)) return 0;
  if (shim_download_keeps(e)) {
    e->leaving = 0;
    keep(e);
  } else {
    close_soon(e);
  }
  return 1;
}

void shim_download_ended(cef_browser_t* browser) {
  shim_lifecycle_browser_t* e = shim_lifecycle_find_browser(browser);
  if (e == NULL || shim_download_running(e->browser_id)) return;
  if (e->kept || (e->leaving && !shim_jsdialog_leave_open(e->browser_id))) close_soon(e);
}

/* Chrome checks IsInitialNavigation (download_ui_controller.cc). CEF tells us
 * the target at creation and reports commits by OnAddressChange. Our own tabs
 * and Shift+click windows start on a host-supplied about:blank before the link.
 * A page that asked for a blank window owns it from the start: it can write a
 * report there without ever navigating. Never inspect that document. */
void shim_download_placed(cef_browser_t* browser) {
  shim_lifecycle_browser_t* e = shim_lifecycle_find_browser(browser);
  if (e == NULL || !e->initial_target || e->download_placed) return;
  e->download_placed = 1;
  goCefDownloadPopup(e->handle > 0 ? e->handle : shim_popup_opener_handle(e->browser_id), e->browser_id,
                     e->epoch, e->token, e->profile, e->kind);
}
