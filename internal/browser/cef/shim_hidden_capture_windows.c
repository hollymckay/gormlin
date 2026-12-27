//go:build windows

#include "shim_internal.h"
#include "shim_secure_capture.h"
#include "shim_hidden_capture.h"
#include <dwmapi.h>

/* Windows Graphics Capture reads top-level windows only, and a hidden child has
 * no pixels. So the page is lent to a stage: a top-level window over the shell,
 * hence at the shell's DPI, cloaked before it is first shown. DWM composes a
 * cloaked window but never puts it on screen, in the taskbar or in Alt+Tab.
 * The stage has no owner and no tool-window or no-activate style, because
 * Windows Graphics Capture refuses such windows (E_INVALIDARG). */
#ifndef DWMWA_CLOAK
#define DWMWA_CLOAK 13
#endif
#ifndef DWMWA_CLOAKED
#define DWMWA_CLOAKED 14
#endif

static const wchar_t k_class[] = L"GormlinHiddenCapture";
static struct {
  int handle; /* 0: no page is lent */
  HWND page, stage, shell, previous;
  POINT at;  /* in the shell's client area */
  LONG_PTR visible; /* the page's own WS_VISIBLE bit, set under a minimized shell */
  HRGN region;      /* the page's window region, NULL for none */
} lent;

static LRESULT CALLBACK stage_proc(HWND hwnd, UINT message, WPARAM wparam, LPARAM lparam) {
  if (message == WM_CLOSE) {
    /* CEF's notice that the page agreed to close goes to the page's root. It
     * belongs to the shell (shim_page_close_windows.c). */
    HWND shell = lent.shell;
    if (lent.handle != 0) shim_hidden_capture_end(lent.handle);
    if (shell != NULL && IsWindow(shell)) PostMessageW(shell, WM_CLOSE, wparam, lparam);
    return 0;
  }
  return DefWindowProcW(hwnd, message, wparam, lparam);
}

static HWND page_window(int handle) {
  shim_slot_t* slot = shim_slot_get(handle);
  if (slot == NULL || slot->retiring || slot->close_detached || slot->browser == NULL ||
      !shim_kind_is_host_readable(slot->context_kind)) return NULL;
  return (HWND)(ULONG_PTR)shim_get_hwnd(handle);
}

static HWND create_stage(HWND shell, int width, int height, shim_hidden_capture_t* out) {
  WNDCLASSW wc;
  WINDOWPLACEMENT placement;
  DWORD cloaked = 0;
  BOOL cloak = TRUE;
  HWND stage;
  HRESULT hr;
  memset(&wc, 0, sizeof(wc));
  wc.lpfnWndProc = stage_proc;
  wc.hInstance = GetModuleHandleW(NULL);
  wc.lpszClassName = k_class;
  out->step = "RegisterClass";
  if (!RegisterClassW(&wc) && GetLastError() != ERROR_CLASS_ALREADY_EXISTS) return NULL;
  /* A minimized shell sits at -32000: use where it will come back. */
  memset(&placement, 0, sizeof(placement));
  placement.length = sizeof(placement);
  out->step = "GetWindowPlacement";
  if (!GetWindowPlacement(shell, &placement)) return NULL;
  if (!IsIconic(shell)) GetWindowRect(shell, &placement.rcNormalPosition);
  out->step = "CreateWindow";
  stage = CreateWindowExW(0, k_class, L"", WS_POPUP | WS_CLIPCHILDREN,
      placement.rcNormalPosition.left, placement.rcNormalPosition.top, width, height,
      NULL, NULL, wc.hInstance, NULL);
  if (stage == NULL) return NULL;
  out->step = "cloak";
  hr = DwmSetWindowAttribute(stage, DWMWA_CLOAK, &cloak, sizeof(cloak));
  if (SUCCEEDED(hr)) {
    SetWindowPos(stage, HWND_BOTTOM, 0, 0, 0, 0, SWP_NOMOVE | SWP_NOSIZE | SWP_NOACTIVATE | SWP_SHOWWINDOW);
    hr = DwmGetWindowAttribute(stage, DWMWA_CLOAKED, &cloaked, sizeof(cloaked));
  }
  if (FAILED(hr) || cloaked == 0) { /* never lend a page to a window that shows */
    DestroyWindow(stage);
    SetLastError(FAILED(hr) ? (DWORD)hr : ERROR_INVALID_STATE);
    return NULL;
  }
  return stage;
}

int shim_hidden_capture_begin(int handle, int probe, shim_hidden_capture_t* out) {
  RECT rect;
  HWND page, shell;
  memset(out, 0, sizeof(*out));
  if (shim_secure_capture_handle(handle)) return SHIM_HIDDEN_CAPTURE_SECURE;
  page = page_window(handle);
  shell = (HWND)(ULONG_PTR)shim_views_window_handle();
  out->step = "page_window";
  if (page == NULL || shell == NULL || GetParent(page) != shell || !GetClientRect(page, &rect) ||
      rect.right <= 0 || rect.bottom <= 0) return SHIM_HIDDEN_CAPTURE_UNAVAILABLE;
  if (IsWindowVisible(page) && !IsIconic(shell)) return SHIM_HIDDEN_CAPTURE_NOT_HIDDEN;
  if (probe) return SHIM_HIDDEN_CAPTURE_STARTED;
  out->width = rect.right;
  out->height = rect.bottom;
  SetLastError(0);
  lent.stage = create_stage(shell, rect.right, rect.bottom, out);
  if (lent.stage == NULL) {
    out->native_error = GetLastError();
    return SHIM_HIDDEN_CAPTURE_UNAVAILABLE;
  }
  GetWindowRect(page, &rect);
  lent.at.x = rect.left;
  lent.at.y = rect.top;
  ScreenToClient(shell, &lent.at);
  lent.previous = GetWindow(page, GW_HWNDPREV);
  lent.visible = GetWindowLongPtrW(page, GWL_STYLE) & WS_VISIBLE;
  lent.region = CreateRectRgn(0, 0, 0, 0);
  if (lent.region != NULL && GetWindowRgn(page, lent.region) == ERROR) {
    DeleteObject(lent.region); /* the page has none */
    lent.region = NULL;
  }
  out->step = "SetParent(stage)";
  if (SetParent(page, lent.stage) == NULL) {
    out->native_error = GetLastError();
    if (lent.region != NULL) DeleteObject(lent.region);
    DestroyWindow(lent.stage);
    memset(&lent, 0, sizeof(lent));
    return SHIM_HIDDEN_CAPTURE_UNAVAILABLE;
  }
  lent.handle = handle;
  lent.page = page;
  lent.shell = shell;
  if (lent.region != NULL) SetWindowRgn(page, NULL, FALSE);
  SetWindowPos(page, HWND_TOP, 0, 0, 0, 0, SWP_NOSIZE | SWP_NOACTIVATE | SWP_SHOWWINDOW);
  out->stage = (unsigned long long)(ULONG_PTR)lent.stage;
  return SHIM_HIDDEN_CAPTURE_STARTED;
}

int shim_hidden_capture_active(int handle) {
  return lent.handle != 0 && (handle == 0 || handle == lent.handle);
}

int shim_hidden_capture_end(int handle) {
  char* failed = NULL;
  int result = SHIM_HIDDEN_CAPTURE_ALREADY_BACK;
  HWND parent;
  if (!shim_hidden_capture_active(handle)) return result;
  parent = IsWindow(lent.page) && IsWindow(lent.shell) ? GetParent(lent.page) : NULL;
  /* Under the shell already after a return that failed later on. Anywhere else
   * it is being closed (shim_content_close_windows.c) and not ours any more. */
  if (parent != NULL && (parent == lent.stage || parent == lent.shell)) {
    ShowWindow(lent.page, SW_HIDE); /* never shown under the shell on the way back */
    SetLastError(0);
    if (SetParent(lent.page, lent.shell) == NULL || GetParent(lent.page) != lent.shell)
      failed = "SetParent(shell)";
    else if (lent.region != NULL && !SetWindowRgn(lent.page, lent.region, FALSE))
      failed = "SetWindowRgn(shell)";
    else {
      lent.region = NULL; /* Windows owns it now */
      if (lent.previous == NULL || !IsWindow(lent.previous) || GetParent(lent.previous) != lent.shell)
        lent.previous = HWND_TOP;
      if (!SetWindowPos(lent.page, lent.previous, lent.at.x, lent.at.y, 0, 0,
                        SWP_NOSIZE | SWP_NOACTIVATE | SWP_NOOWNERZORDER))
        failed = "SetWindowPos(shell)";
    }
    if (failed != NULL) {
      goCefHiddenCaptureStuck(failed, GetLastError());
      return SHIM_HIDDEN_CAPTURE_RETURN_FAILED; /* the stage lives on: destroying it could destroy the page */
    }
    /* Shown again only in its own place and shape. */
    if (lent.visible) ShowWindow(lent.page, SW_SHOWNA);
    result = SHIM_HIDDEN_CAPTURE_RETURNED;
  }
  if (lent.region != NULL) DeleteObject(lent.region);
  if (IsWindow(lent.stage)) DestroyWindow(lent.stage);
  memset(&lent, 0, sizeof(lent));
  return result;
}
