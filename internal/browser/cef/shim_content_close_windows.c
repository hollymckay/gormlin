//go:build windows

#include "shim_internal.h"
#include "shim_content_close_windows.h"
#include "shim_hidden_capture.h"

/* A closing page posts WM_CLOSE to its root: the sink for Gormlin's own (detached)
 * closes, else the shell. There it is either CEF's notice that a page tab the
 * person closed is ready to go (shim_page_close_windows.c finishes that page),
 * or a teardown's, which one fenced expectation per teardown absorbs. */

extern void goCefContentCloseDetached(int handle, int outcome, unsigned int win32_error);
extern void goCefContentCloseExpectation(int event, int target, int handle, unsigned int seq,
                                         int origin, unsigned int win32_error);

enum { TARGET_SINK = 1, TARGET_SHELL = 2 };
enum { ORIGIN_BEFORE_CLOSE = 2, ORIGIN_LIVE_TEARDOWN = 3, ORIGIN_LEFT_SHELL = 4 };
enum { EV_ABSORBED = 1, EV_RETIRED = 2, EV_PASSED = 3, EV_TABLE_FULL = 5,
       EV_FENCE_FAILED = 6, EV_TARGET_GONE = 7, EV_DETACHED_CLOSE = 8 };

#define EXPECT_MAX 32

typedef struct {
  int handle, target, origin, consumed, fenced;
  unsigned int seq; /* 0: free slot */
} expect_t;

static expect_t g_expect[EXPECT_MAX];
static unsigned int g_seq;
static HWND g_sink;
static UINT g_fence_msg;
static int g_operator_close;

static void report(int event, int target, const expect_t* e, unsigned int win32_error) {
  goCefContentCloseExpectation(event, target, e != NULL ? e->handle : 0, e != NULL ? e->seq : 0,
                               e != NULL ? e->origin : 0, win32_error);
}

static expect_t* expect_for_handle(int handle) {
  for (int i = 0; i < EXPECT_MAX; i++)
    if (g_expect[i].seq != 0 && g_expect[i].handle == handle) return &g_expect[i];
  return NULL;
}

static expect_t* expect_add(int handle, int target, int origin) {
  for (int i = 0; i < EXPECT_MAX; i++) {
    expect_t* e = &g_expect[i];
    if (e->seq != 0) continue;
    memset(e, 0, sizeof(*e));
    if (++g_seq == 0) g_seq = 1;
    e->seq = g_seq;
    e->handle = handle;
    e->target = target;
    e->origin = origin;
    return e;
  }
  expect_t full = {handle, target, origin, 0, 0, 0};
  report(EV_TABLE_FULL, target, &full, 0);
  return NULL;
}

/* The oldest shell expectation that no WM_CLOSE has consumed yet. */
static expect_t* expect_oldest(void) {
  expect_t* best = NULL;
  for (int i = 0; i < EXPECT_MAX; i++) {
    expect_t* e = &g_expect[i];
    if (e->seq == 0 || e->consumed) continue;
    if (best == NULL || e->seq < best->seq) best = e;
  }
  return best;
}

static UINT fence_message(void) {
  if (g_fence_msg == 0) g_fence_msg = RegisterWindowMessageW(L"GormlinPageCloseFence");
  return g_fence_msg;
}

int shim_content_close_fence(UINT message, WPARAM wparam) {
  if (g_fence_msg == 0 || message != g_fence_msg) return 0;
  for (int i = 0; i < EXPECT_MAX; i++) {
    expect_t* e = &g_expect[i];
    if (e->seq == 0 || e->seq != (unsigned int)wparam || !e->fenced) continue;
    if (!e->consumed) report(EV_RETIRED, e->target, e, 0);
    memset(e, 0, sizeof(*e));
    break;
  }
  return 1;
}

/* Only detached pages are ever rooted here, so every WM_CLOSE is theirs. */
static LRESULT CALLBACK sink_proc(HWND hwnd, UINT message, WPARAM wparam, LPARAM lparam) {
  if (shim_page_close_message(hwnd, message, wparam, lparam)) return 0; /* shim_page_close_windows.c */
  if (message == WM_CLOSE) {
    report(EV_DETACHED_CLOSE, TARGET_SINK, NULL, 0);
    return 0; /* the sink lives until CEF shuts down */
  }
  return DefWindowProcW(hwnd, message, wparam, lparam);
}

static HWND close_sink(void) {
  static const wchar_t k_class[] = L"GormlinContentCloseSink";
  HINSTANCE instance = GetModuleHandleW(NULL);
  WNDCLASSEXW wc;
  if (g_sink != NULL && IsWindow(g_sink)) return g_sink;
  memset(&wc, 0, sizeof(wc));
  wc.cbSize = sizeof(wc);
  wc.lpfnWndProc = sink_proc;
  wc.hInstance = instance;
  wc.lpszClassName = k_class;
  if (!RegisterClassExW(&wc) && GetLastError() != ERROR_CLASS_ALREADY_EXISTS) return NULL;
  g_sink = CreateWindowExW(WS_EX_TOOLWINDOW | WS_EX_NOACTIVATE, k_class, L"", WS_POPUP,
                           0, 0, 0, 0, NULL, NULL, instance, NULL);
  return g_sink;
}

/* Moves the content HWND under the sink and marks the slot detached. Returns 0
 * (with the cause) when it is still rooted at the shell, so no close is issued. */
static int detach(int handle, HWND hwnd, unsigned int* win32_error) {
  shim_slot_t* slot = shim_slot_get(handle);
  HWND sink, focus;
  int was_visible;
  unsigned int err;
  shim_hidden_capture_end(handle);
  if (hwnd == NULL || !IsWindow(hwnd)) {
    goCefContentCloseDetached(handle, 2, 0);
    return 1;
  }
  sink = close_sink();
  if (sink == NULL) {
    err = GetLastError();
    if (win32_error != NULL) *win32_error = err;
    goCefContentCloseDetached(handle, -1, err);
    return 0;
  }
  if (GetAncestor(hwnd, GA_ROOT) != sink) {
    focus = GetFocus();
    if (focus != NULL && (focus == hwnd || IsChild(hwnd, focus)))
      SetFocus(GetAncestor(hwnd, GA_ROOT));
    was_visible = IsWindowVisible(hwnd) != 0;
    ShowWindow(hwnd, SW_HIDE);
    SetLastError(0);
    SetParent(hwnd, sink);
    if (GetAncestor(hwnd, GA_ROOT) != sink) {
      err = GetLastError();
      if (win32_error != NULL) *win32_error = err;
      if (was_visible) ShowWindow(hwnd, SW_SHOWNA);
      goCefContentCloseDetached(handle, -2, err);
      return 0;
    }
    goCefContentCloseDetached(handle, 1, 0);
  }
  if (slot != NULL) slot->close_detached = 1; /* its teardown WM_CLOSE goes to the sink */
  return 1;
}

HWND shim_content_close_sink(void) { return close_sink(); }
int shim_content_close_detach(int handle, HWND hwnd, unsigned int* win32_error) {
  return detach(handle, hwnd, win32_error);
}

/* The forced close (no beforeunload): teardown, shutdown and creation cleanup.
 * A tab the person closes is asked first instead (shim_close_ask). */
int shim_close_checked(int handle, unsigned int* win32_error) {
  shim_slot_t* slot;
  cef_browser_t* br;
  cef_browser_host_t* host;
  HWND hwnd;
  int page;
  if (win32_error != NULL) *win32_error = 0;
  if (shim_views_is_handle(handle)) {
    shim_views_request_close(handle);
    return 1;
  }
  br = shim_table_get(handle);
  if (br == NULL) {
    shim_owner_forget(handle);
    return 0;
  }
  slot = shim_slot_get(handle);
  page = slot != NULL && shim_kind_is_page(slot->context_kind);
  host = br->get_host(br);
  if (host == NULL) {
    shim_owner_forget(handle);
    return 0;
  }
  hwnd = (HWND)host->get_window_handle(host);
  if (page && !detach(handle, hwnd, win32_error)) {
    host->base.release(&host->base);
    return -1;
  }
  shim_owner_forget(handle);
  /* close_browser alone never completed for an embedded WS_CHILD browser:
   * the client destroys the window, on this owner thread, after the forced close. */
  host->close_browser(host, 1);
  if (hwnd != NULL) DestroyWindow(hwnd);
  host->base.release(&host->base);
  return 1;
}

void shim_close(int handle) { (void)shim_close_checked(handle, NULL); }

void shim_content_close_operator(int entering) {
  g_operator_close += entering ? 1 : -1;
  if (g_operator_close < 0) g_operator_close = 0;
}

int shim_content_close_by_operator(void) { return g_operator_close > 0; }

/* Any WM_CLOSE a page already queued at the shell is absorbed by one
 * expectation; a fence posted now arrives after it and retires the rest. */
static void fence_queued_close(int handle, int origin) {
  expect_t* e;
  HWND target;
  e = expect_for_handle(handle);
  if (e == NULL) e = expect_add(handle, TARGET_SHELL, origin);
  if (e == NULL) return;
  target = (HWND)(ULONG_PTR)shim_views_window_handle();
  e->fenced = 1;
  if (target == NULL || !IsWindow(target)) { /* the window it would reach is gone (shutdown) */
    report(EV_TARGET_GONE, e->target, e, 0);
    memset(e, 0, sizeof(*e));
    return;
  }
  SetLastError(0);
  if (fence_message() == 0 || !PostMessageW(target, g_fence_msg, (WPARAM)e->seq, 0)) {
    report(EV_FENCE_FAILED, e->target, e, GetLastError());
    memset(e, 0, sizeof(*e));
  }
}

/* BeforeClose of a windowed page still rooted at the shell. */
void shim_content_close_teardown(int handle) {
  shim_slot_t* slot = shim_slot_get(handle);
  if (slot != NULL && slot->close_detached) return; /* the sink absorbs its WM_CLOSE */
  fence_queued_close(handle, ORIGIN_BEFORE_CLOSE);
}

/* A page window that agreed to close was taken off the shell other than at
 * the shell's WM_CLOSE: a close notice CEF queued at the shell before the move
 * is absorbed too. */
void shim_content_close_left_shell(int handle) { fence_queued_close(handle, ORIGIN_LEFT_SHELL); }

/* A live page browser Gormlin did not detach whose window is gone or no longer
 * under the shell is mid-teardown and has no expectation yet. */
static int content_tearing_down(HWND shell) {
  for (int handle = shim_native_next(0); handle; handle = shim_native_next(handle)) {
    shim_slot_t* slot = shim_slot_get(handle);
    cef_browser_host_t* host;
    HWND hwnd;
    if (slot == NULL || !shim_kind_is_page(slot->context_kind) || slot->view != NULL || slot->browser == NULL ||
        slot->close_detached || expect_for_handle(handle) != NULL)
      continue;
    host = slot->browser->get_host(slot->browser);
    if (host == NULL) return handle;
    hwnd = (HWND)host->get_window_handle(host);
    host->base.release(&host->base);
    if (hwnd == NULL || !IsWindow(hwnd) || GetAncestor(hwnd, GA_ROOT) != shell) return handle;
  }
  return 0;
}

int shim_content_close_absorb_shell(HWND shell) {
  expect_t* e;
  int handle;
  shim_hidden_capture_end(0); /* a lent page is not one being torn down */
  if (g_operator_close > 0) return 0;
  /* CEF's close notice for a page tab that is ready to be closed (it agreed,
   * after its beforeunload if any): that page is closed, never the shell. */
  if (shim_page_close_ready() != 0) return 1;
  e = expect_oldest();
  if (e == NULL && (handle = content_tearing_down(shell)) != 0)
    e = expect_add(handle, TARGET_SHELL, ORIGIN_LIVE_TEARDOWN);
  if (e == NULL) {
    report(EV_PASSED, TARGET_SHELL, NULL, 0);
    return 0;
  }
  e->consumed = 1;
  report(EV_ABSORBED, TARGET_SHELL, e, 0);
  return 1;
}

void shim_content_close_sink_release(void) {
  if (g_sink != NULL && IsWindow(g_sink)) DestroyWindow(g_sink);
  g_sink = NULL;
  memset(g_expect, 0, sizeof(g_expect));
}
