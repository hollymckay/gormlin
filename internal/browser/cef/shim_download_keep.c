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
#include "include/capi/cef_string_visitor_capi.h"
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
  int own = !e->showed_nothing || shim_page_history(e->browser) != SHIM_POPUP_HISTORY_BLANK;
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

static void showed_nothing(shim_lifecycle_browser_t* e) {
  e->showed_nothing = 1;
  goCefDownloadPopup(e->handle > 0 ? e->handle : shim_popup_opener_handle(e->browser_id), e->browser_id,
                     e->epoch, e->token, e->profile, e->kind);
}

static int at(const cef_string_t* s, int i, const char* word) {
  return shim_utf16_has_prefix((const unsigned short*)s->str + i, (int)s->length - i, word);
}

static int after(const cef_string_t* s, int i, const char* word) {
  while (i < (int)s->length && !at(s, i, word)) i++;
  return i < (int)s->length ? i + (int)strlen(word) : (int)s->length;
}

/* Whether a document, as Chromium writes it out, has anything in its body but scripts and styles. */
static int shows(const cef_string_t* source) {
  if (source == NULL || source->str == NULL) return 0;
  int end = (int)source->length, i = after(source, 0, "<body");
  if (i >= end) return after(source, 0, "<frameset") < end;
  i = after(source, i, ">");
  while (i < end) {
    unsigned int c = source->str[i];
    if (c == ' ' || c == '\n' || c == '\r' || c == '\t') i++;
    else if (at(source, i, "<script")) i = after(source, i, "</script>");
    else if (at(source, i, "<style")) i = after(source, i, "</style>");
    else if (at(source, i, "<!--")) i = after(source, i, "-->");
    else return !at(source, i, "</body>");
  }
  return 0;
}

typedef struct {
  cef_string_visitor_t api;
  uint64_t key;
} source_visitor_t;

static void CEF_CALLBACK read_source(cef_string_visitor_t* self, const cef_string_t* source) {
  shim_lifecycle_browser_t* e = shim_lifecycle_find(((source_visitor_t*)self)->key);
  if (e != NULL && !e->retired && e->browser != NULL && !shows(source)) showed_nothing(e);
}

void shim_download_frame_attached(cef_browser_t* browser, cef_frame_t* frame) {
  shim_lifecycle_browser_t* e = browser != NULL ? shim_lifecycle_find_browser(browser) : NULL;
  if (e != NULL && frame != NULL && frame->is_main(frame)) e->attached = 1;
}

/* The address alone does not say that a popup is empty: the page that opened it can have written into its about:blank. */
void shim_download_placed(cef_browser_t* browser) {
  shim_lifecycle_browser_t* e = shim_lifecycle_find_browser(browser);
  if (e == NULL || e->download_placed) return;
  e->download_placed = 1;
  if (shim_page_history(browser) != SHIM_POPUP_HISTORY_BLANK) return;
  cef_frame_t* frame = e->attached ? browser->get_main_frame(browser) : NULL; /* no renderer: nothing was written */
  source_visitor_t* visitor = frame != NULL
      ? (source_visitor_t*)shim_nav_rc_new(sizeof(cef_string_visitor_t), sizeof(*visitor)) : NULL;
  if (visitor != NULL) {
    visitor->api.visit = read_source;
    visitor->key = e->token;
    frame->get_source(frame, &visitor->api); /* CEF adopts the visitor's reference */
  } else {
    showed_nothing(e);
  }
  if (frame != NULL) frame->base.release(&frame->base);
}
