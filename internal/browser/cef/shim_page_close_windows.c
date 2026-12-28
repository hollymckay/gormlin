//go:build windows

#include "shim_internal.h"
#include "shim_views_private.h"
#include "shim_content_close_windows.h"
#include "shim_page_close_destroy_windows.h"

/* Closing a page tab asks its page first, as Chrome does. close_browser(0) lets
 * CEF run the page's beforeunload, which may ask the person (Leave this page?)
 * through shim_jsdialog.c; Stay keeps the tab and its window exactly as they
 * were. The page window stays in the shell while the page asks.
 *
 * Page tabs are Chrome style, so CEF calls no do_close for them: once a page is
 * ready to be closed (no prompt, Leave, or window.close()) CEF sends WM_CLOSE
 * to the page window's root, which is the shell. The shell hands that WM_CLOSE
 * here first (shim_content_close_absorb_shell): the ready page's window is
 * moved under the close sink and destruction is posted to the owner thread.
 * The WM_CLOSE is absorbed so it never closes the shell. Only the page window's
 * actual WM_NCDESTROY completes its retained native destruction obligation.
 *
 * Quitting asks every page tab the same way before the shell may close: the
 * shell's can_close holds while a page tab lives, the last page tab to close
 * closes the shell again, and Stay on any page cancels the quit. */

extern void goCefPageCloseObservation(int event, int handle, int detail, unsigned int win32_error);

enum {
  EV_ASKED = 1, EV_ASK_NO_BROWSER = 2, EV_READY = 3, EV_DESTROY_POST_FAILED = 4,
  EV_WINDOW_DESTROYED = 5, EV_QUIT_DEFERRED = 6, EV_QUIT_ACCEPTED = 7, EV_QUIT_CANCELLED = 8,
  EV_QUIT_PROMPT = 9, EV_QUIT_RESUME_POSTED = 10, EV_QUIT_RESUME_FAILED = 11, EV_QUIT_RESUMED = 12,
  EV_WATCH_FAILED = 13, EV_CLOSED_BEFORE_READY = 14, EV_DESTROY_PENDING = 15
};

#define WM_PAGE_CLOSE_RESUME_QUIT (WM_APP + 0x52)
#define ASK_TIMER_ID 0x5167
#define ASK_TIMER_MS 100

static int g_quit_pending; /* the shell's close waits on the page tabs */
static int g_quit_authorized; /* the host itself is closing the shell */
static int g_resume_posted;
/* Page tabs asked to close whose page has not agreed yet. CEF's readiness is
 * read for them on a short owner-thread timer as well as when the shell gets
 * WM_CLOSE, so a page that agrees closes whichever way CEF reports it. */
static int g_timer_on;

/* A windowed page tab whose browser is still live (not retiring). */
static int live_page_tab(int handle) {
  shim_slot_t* slot = shim_slot_get(handle);
  return slot != NULL && !slot->retiring && slot->browser != NULL && slot->view == NULL &&
         shim_kind_is_page(slot->context_kind);
}

static int page_tab_count(void) {
  int count = 0;
  for (int handle = shim_native_next(0); handle; handle = shim_native_next(handle))
    if (live_page_tab(handle)) ++count;
  return count;
}

/* The page window, and whether CEF says the page is ready to be closed. */
static HWND page_window(int handle, int* ready) {
  shim_slot_t* slot = shim_slot_get(handle);
  cef_browser_host_t* host;
  HWND hwnd;
  if (ready != NULL) *ready = 0;
  if (slot == NULL || slot->browser == NULL) return NULL;
  host = slot->browser->get_host(slot->browser);
  if (host == NULL) return NULL;
  hwnd = (HWND)host->get_window_handle(host);
  if (ready != NULL) *ready = host->is_ready_to_be_closed(host) != 0;
  host->base.release(&host->base);
  return hwnd;
}

static void watch_asked(void);

/* The page agreed: its exact WindowToken remains owned until WM_NCDESTROY. */
static void finish_page_close(int handle, HWND hwnd, int event, int at_shell_notice) {
  shim_page_close_owner_finish(handle, hwnd, event, at_shell_notice);
  watch_asked();
}

/* Finishes handle's close when CEF says its page is ready to be closed.
 * at_shell_notice: the shell's WM_CLOSE being handled is that page's notice. */
static int finish_if_ready(int handle, uint64_t browser_key, int at_shell_notice) {
  int ready = 0;
  HWND hwnd;
  shim_slot_t* slot = shim_slot_get(handle);
  if (browser_key == 0 || shim_lifecycle_creation_key(handle) != browser_key) return 0;
  shim_lifecycle_browser_t* owner = shim_lifecycle_find(browser_key);
  if (owner != NULL && owner->handle == handle && owner->declined) return 0;
  if (!live_page_tab(handle) || (slot != NULL && slot->close_detached)) {
    if (!shim_page_close_destroy_asked(handle, browser_key)) return 0;
    if (shim_page_close_destroy_handle_pending(handle, browser_key)) return 0;
    shim_page_close_destroy_retry_asked(handle, browser_key);
    return 0;
  }
  /* Chromium calls a page ready 0.5 s after it was asked, also while its question waits for the person. */
  if (slot != NULL && shim_jsdialog_leave_open(slot->browser_id)) return 0;
  hwnd = page_window(handle, &ready);
  if (!ready) return 0;
  if (!shim_page_close_destroy_asked(handle, browser_key) &&
      !shim_page_close_destroy_ask(handle, hwnd)) {
    goCefPageCloseObservation(EV_WATCH_FAILED, handle, SHIM_PAGE_CLOSE_ASK_MAX,
        ERROR_INVALID_WINDOW_HANDLE);
    return 0;
  }
  finish_page_close(handle, hwnd, EV_READY, at_shell_notice);
  return 1;
}

static void watch_asked(void) {
  HWND sink;
  DWORD error;
  if (g_timer_on || !shim_page_close_destroy_any()) return;
  sink = shim_content_close_sink();
  if (sink != NULL) {
    SetLastError(0);
    if (SetTimer(sink, ASK_TIMER_ID, ASK_TIMER_MS, NULL) != 0) {
      g_timer_on = 1;
      return;
    }
    error = GetLastError();
  } else {
    error = GetLastError();
  }
  goCefPageCloseObservation(EV_WATCH_FAILED, 0, 0, error);
}

static void asked_tick(HWND sink) {
  for (int i = 0; i < SHIM_PAGE_CLOSE_ASK_MAX; i++) {
    int handle = 0, close_event = 0;
    uint64_t key = 0;
    if (shim_page_close_destroy_asked_at(i, &handle, &key, &close_event) && close_event == 0)
      (void)finish_if_ready(handle, key, 0);
  }
  shim_page_close_retry_destroy_pending();
  if (shim_page_close_destroy_any()) return;
  KillTimer(sink, ASK_TIMER_ID);
  g_timer_on = 0;
}

/* 1 asked, 0 no such browser, -1 refused (a non-page browser's forced close). */
int shim_close_ask(int handle) {
  cef_browser_t* browser;
  cef_browser_host_t* host;
  HWND hwnd;
  if (shim_views_is_handle(handle)) { /* the shell and other Views browsers keep their close */
    shim_views_request_close(handle);
    return 1;
  }
  if (!live_page_tab(handle)) return shim_close_checked(handle, NULL);
  browser = shim_table_get(handle);
  host = browser != NULL ? browser->get_host(browser) : NULL;
  if (host == NULL) {
    goCefPageCloseObservation(EV_ASK_NO_BROWSER, handle, 0, 0);
    return 0;
  }
  hwnd = (HWND)host->get_window_handle(host);
  if (!shim_page_close_destroy_ask(handle, hwnd)) {
    host->base.release(&host->base);
    goCefPageCloseObservation(EV_WATCH_FAILED, handle, SHIM_PAGE_CLOSE_ASK_MAX,
        ERROR_INVALID_WINDOW_HANDLE);
    return -1;
  }
  shim_lifecycle_browser_t* owner = shim_lifecycle_find(shim_lifecycle_creation_key(handle));
  if (owner != NULL && owner->handle == handle) owner->declined = 0;
  host->close_browser(host, 0);
  host->base.release(&host->base);
  goCefPageCloseObservation(EV_ASKED, handle, g_quit_pending, 0);
  if (finish_if_ready(handle, shim_lifecycle_creation_key(handle), 0)) return 1; /* no beforeunload to run: it closes now */
  watch_asked();
  return 1;
}

int shim_page_close_ready(void) {
  /* WM_CLOSE can also belong to a browser kept after its tab went away. */
  for (int handle = shim_native_next(0); handle; handle = shim_native_next(handle))
    if (finish_if_ready(handle, shim_lifecycle_creation_key(handle), 1)) return handle;
  return 0;
}

static void ask_page_tabs(void) {
  for (int handle = shim_native_next(0); handle; handle = shim_native_next(handle))
    if (live_page_tab(handle)) (void)shim_close_ask(handle);
}

static void resume_quit(void) {
  int detail = 0;
  g_resume_posted = 0;
  if (!g_quit_pending) detail = 1;                 /* Stay cancelled it meanwhile */
  else if (page_tab_count() != 0) detail = 2;      /* a page tab opened meanwhile */
  else if (g_window == NULL || g_window->is_closed(g_window)) detail = 3;
  goCefPageCloseObservation(EV_QUIT_RESUMED, 0, detail, 0);
  if (detail == 2) ask_page_tabs();               /* the quit waits on that one too */
  if (detail == 0) g_window->close(g_window);     /* can_close now finds no page tab */
}

int shim_page_close_message(HWND sink, UINT message, WPARAM wparam, LPARAM lparam) {
  if (shim_page_close_destroy_message(sink, message, wparam, lparam)) return 1;
  if (message == WM_TIMER && wparam == ASK_TIMER_ID) {
    asked_tick(sink);
    return 1;
  }
  if (message == WM_PAGE_CLOSE_RESUME_QUIT) {
    resume_quit();
    return 1;
  }
  return 0;
}

/* The host's own ordered close of the shell (shutdown) asks no page: it closes
 * the pages itself and must not wait on a prompt. */
void shim_quit_authorize(void) { g_quit_authorized = 1; }

int shim_quit_can_close(void) {
  int count = page_tab_count();
  if (count == 0 || g_quit_authorized) {
    goCefPageCloseObservation(EV_QUIT_ACCEPTED, 0, g_quit_authorized ? 2 : g_quit_pending, 0);
    g_quit_pending = 0;
    return 1;
  }
  g_quit_pending = 1;
  goCefPageCloseObservation(EV_QUIT_DEFERRED, 0, count, 0);
  ask_page_tabs();
  return 0;
}

/* A page tab's browser is closing (its slot is retiring, BeforeClose). An asked
 * page that CEF closed before its readiness was seen is detached and scheduled
 * here. Its exact native obligation remains until WM_NCDESTROY. The last page
 * tab to go resumes a waiting quit. */
void shim_page_close_retiring(int handle) {
  shim_slot_t* slot = shim_slot_get(handle);
  uint64_t key = shim_lifecycle_creation_key(handle);
  HWND sink;
  DWORD error;
  if (shim_page_close_destroy_asked(handle, key) && slot != NULL && !slot->close_detached) {
    finish_page_close(handle, page_window(handle, NULL), EV_CLOSED_BEFORE_READY, 0);
  } else if (shim_page_close_destroy_asked(handle, key) &&
             !shim_page_close_destroy_handle_pending(handle, key)) {
    shim_page_close_destroy_retry_asked(handle, key);
  }
  if (!g_quit_pending || g_resume_posted || page_tab_count() != 0) return;
  sink = shim_content_close_sink();
  if (sink != NULL) {
    SetLastError(0);
    if (PostMessageW(sink, WM_PAGE_CLOSE_RESUME_QUIT, 0, 0)) {
      g_resume_posted = 1;
      goCefPageCloseObservation(EV_QUIT_RESUME_POSTED, 0, 0, 0);
      return;
    }
    error = GetLastError();
  } else {
    error = GetLastError();
  }
  g_quit_pending = 0; /* nothing would close the shell: the person can quit again */
  goCefPageCloseObservation(EV_QUIT_RESUME_FAILED, 0, 0, error);
}

void shim_page_close_prompt_raised(int handle) {
  if (g_quit_pending) goCefPageCloseObservation(EV_QUIT_PROMPT, handle, 0, 0);
}

void shim_page_close_declined(int handle) {
  uint64_t key = shim_lifecycle_creation_key(handle);
  shim_lifecycle_browser_t* owner = shim_lifecycle_find(key);
  shim_page_close_destroy_stay(handle, key);
  if (owner != NULL && owner->handle == handle) owner->declined = 1;
  if (!g_quit_pending) return;
  g_quit_pending = 0;
  goCefPageCloseObservation(EV_QUIT_CANCELLED, handle, page_tab_count(), 0);
}
