//go:build windows

#include "shim_internal.h"
#include "shim_secure.h"
#include "shim_popup_frame_lifetime_windows.h"
#include "shim_secure_capture.h"

/* A page popup's plain window: the popup is a Chrome child of this frame (as tabs
 * are of the shell), sized from window.open features, instead of Chrome's UI window. */

extern void goCefPopupWindowPlaced(int opener_handle, int popup_id, int x, int y,
    int outer_w, int outer_h, int client_w, int client_h, int dpi, int features);
extern void goCefPopupWindowClose(int opener_handle, int browser_id, int outcome);

#define FRAME_DEFAULT_W 900
#define FRAME_DEFAULT_H 700
#define FRAME_FIT_TRIES 100

static const wchar_t k_frame_class[] = L"GormlinPopupFrame";

static UINT window_dpi(HWND hwnd) {
  typedef UINT (WINAPI *get_dpi_t)(HWND);
  get_dpi_t get_dpi = (get_dpi_t)(void*)GetProcAddress(GetModuleHandleW(L"user32.dll"), "GetDpiForWindow");
  UINT dpi = get_dpi != NULL && hwnd != NULL ? get_dpi(hwnd) : 96;
  return dpi != 0 ? dpi : 96;
}

static void outer_for_client(RECT* r, DWORD style, UINT dpi) {
  typedef BOOL (WINAPI *adjust_t)(LPRECT, DWORD, BOOL, DWORD, UINT);
  adjust_t adjust = (adjust_t)(void*)GetProcAddress(GetModuleHandleW(L"user32.dll"), "AdjustWindowRectExForDpi");
  if (adjust != NULL) adjust(r, style, FALSE, 0, dpi);
  else AdjustWindowRectEx(r, style, FALSE, 0);
}

/* The popup browser's widget is the frame's only child; it fills the client. */
int shim_popup_frame_fit_child(HWND frame) {
  RECT client;
  HWND child = GetWindow(frame, GW_CHILD);
  if (child == NULL || !GetClientRect(frame, &client)) return 0;
  SetWindowPos(child, NULL, 0, 0, client.right, client.bottom, SWP_NOZORDER | SWP_NOACTIVATE);
  return 1;
}

static void destroy_native_frame(HWND frame) {
  if (DestroyWindow(frame)) return;
  popup_frame_data_t* data = shim_popup_frame_data(frame);
  if (data != NULL) {
    shim_popup_frame_data_destroy_pending(data);
    goCefPopupWindowClose(data->opener_handle, data->browser_id, 5);
  }
}

int shim_resize_message(HWND hwnd, UINT message, WPARAM wparam);

static LRESULT CALLBACK frame_proc(HWND hwnd, UINT message, WPARAM wparam, LPARAM lparam) {
  if (message == WM_NCCREATE) {
    CREATESTRUCTW* create = (CREATESTRUCTW*)lparam;
    popup_frame_data_t* data = create != NULL ? (popup_frame_data_t*)create->lpCreateParams : NULL;
    if (data == NULL) return FALSE;
    shim_popup_frame_data_attach(hwnd, data);
    if (data->pending_index >= 0 && data->pending_index < FRAME_PENDING_MAX &&
        g_frames[data->pending_index].window_token == data->window_token)
      g_frames[data->pending_index].frame = hwnd;
    return DefWindowProcW(hwnd, message, wparam, lparam);
  }
  {
    /* A secure popup's frame is gated again before it comes back on screen. */
    popup_frame_data_t* gate = shim_popup_frame_data(hwnd);
    if (gate != NULL && gate->profile && !gate->showing && gate->browser_id > 0 &&
        !shim_profile_show_allowed(gate->profile) &&
        shim_secure_capture_showing_message(hwnd, message, wparam, lparam)) {
      HWND child = GetWindow(hwnd, GW_CHILD);
      if (child) ShowWindow(child, SW_HIDE);
      if (message == WM_WINDOWPOSCHANGING) ((WINDOWPOS*)lparam)->flags &= ~SWP_SHOWWINDOW;
      shim_secure_surface_receipt("popup_window", "secure_signed_out", "show_refused", gate->profile, gate->browser_id, 0);
      return 0;
    }
    if (gate != NULL && gate->profile && !gate->showing &&
        shim_secure_capture_popup_frame_message(hwnd, gate->opener_handle, gate->browser_id,
                                                message, wparam, lparam)) {
      /* The initial show is checked in shim_popup_frame_show. */
      shim_popup_frame_withhold(gate, 1);
      shim_popup_capture_lost(gate->browser_id);
    } else if (gate != NULL && gate->withheld &&
               shim_secure_capture_showing_message(hwnd, message, wparam, lparam)) {
      shim_popup_frame_withhold(gate, 0); /* its close failed, and the gate passed now */
    }
  }
  /* Dragging or sizing this native frame runs Windows' modal loop; keep CEF serviced. */
  if (shim_resize_message(hwnd, message, wparam)) return 0;
  switch (message) {
    case WM_SIZE:
      shim_popup_frame_fit_child(hwnd);
      return 0;
    case WM_TIMER:
      if (wparam == FRAME_FIT_TIMER) {
        LONG_PTR tries = GetWindowLongPtrW(hwnd, GWLP_USERDATA) + 1;
        SetWindowLongPtrW(hwnd, GWLP_USERDATA, tries);
        if (shim_popup_frame_fit_child(hwnd) || tries >= FRAME_FIT_TRIES) KillTimer(hwnd, FRAME_FIT_TIMER);
        return 0;
      }
      break;
    case WM_SETFOCUS: {
      HWND child = GetWindow(hwnd, GW_CHILD);
      if (child != NULL) SetFocus(child);
      return 0;
    }
    case WM_CLOSE:
      /* No child: CEF is already tearing the popup down; its BeforeClose releases us. */
      if (!shim_popup_frame_close_requested(hwnd, GetWindow(hwnd, GW_CHILD) != NULL))
        destroy_native_frame(hwnd);
      return 0;
    case WM_POPUP_FRAME_DESTROY:
      shim_popup_frame_data_destroy_message(shim_popup_frame_data(hwnd));
      destroy_native_frame(hwnd);
      return 0;
    case WM_NCDESTROY: {
      popup_frame_data_t* data = shim_popup_frame_data(hwnd);
      shim_popup_frame_forget(hwnd);
      LRESULT result = DefWindowProcW(hwnd, message, wparam, lparam);
      shim_popup_frame_data_retire(hwnd, data);
      return result;
    }
  }
  return DefWindowProcW(hwnd, message, wparam, lparam);
}

static int register_frame_class(HINSTANCE instance) {
  WNDCLASSEXW wc;
  memset(&wc, 0, sizeof(wc));
  wc.cbSize = sizeof(wc);
  wc.cbWndExtra = sizeof(void*);
  wc.lpfnWndProc = frame_proc;
  wc.hInstance = instance;
  wc.hIcon = LoadIconW(instance, MAKEINTRESOURCEW(1)); /* tools/icons/gormlin.rc */
  wc.hCursor = LoadCursorW(NULL, (LPCWSTR)IDC_ARROW);
  wc.hbrBackground = (HBRUSH)(COLOR_WINDOW + 1);
  wc.lpszClassName = k_frame_class;
  return RegisterClassExW(&wc) != 0 || GetLastError() == ERROR_CLASS_ALREADY_EXISTS;
}

int shim_popup_frame_prepare(int opener_handle, int opener_id, int popup_id,
    const cef_popup_features_t* f, cef_window_info_t* window_info, unsigned int* win32_error) {
  HINSTANCE instance = GetModuleHandleW(NULL);
  HWND owner = (HWND)(ULONG_PTR)shim_views_window_handle();
  const DWORD style = WS_OVERLAPPEDWINDOW | WS_CLIPCHILDREN;
  UINT dpi = window_dpi(owner);
  RECT outer, anchor, client;
  MONITORINFO mi;
  pending_frame_t* slot = NULL;
  int has_w = f != NULL && f->widthSet && f->width > 0, has_h = f != NULL && f->heightSet && f->height > 0;
  int has_x = f != NULL && f->xSet, has_y = f != NULL && f->ySet;
  int x, y, w, h;
  *win32_error = 0;
  for (int i = 0; i < FRAME_PENDING_MAX && slot == NULL; i++)
    if (g_frames[i].window_token == 0) slot = &g_frames[i];
  if (slot == NULL) {
    *win32_error = ERROR_NO_MORE_ITEMS;
    return 0;
  }
  /* window.open's width and height are the content size, in DIPs. */
  outer.left = outer.top = 0;
  outer.right = MulDiv(has_w ? f->width : FRAME_DEFAULT_W, (int)dpi, 96);
  outer.bottom = MulDiv(has_h ? f->height : FRAME_DEFAULT_H, (int)dpi, 96);
  outer_for_client(&outer, style, dpi);
  w = outer.right - outer.left;
  h = outer.bottom - outer.top;
  if (owner == NULL || !GetWindowRect(owner, &anchor)) SystemParametersInfoW(SPI_GETWORKAREA, 0, &anchor, 0);
  x = has_x ? MulDiv(f->x, (int)dpi, 96) : anchor.left + (anchor.right - anchor.left - w) / 2;
  y = has_y ? MulDiv(f->y, (int)dpi, 96) : anchor.top + (anchor.bottom - anchor.top - h) / 2;
  RECT want = {x, y, x + w, y + h};
  mi.cbSize = sizeof(mi);
  if (GetMonitorInfoW(MonitorFromRect(&want, MONITOR_DEFAULTTONEAREST), &mi)) {
    RECT wa = mi.rcWork;
    if (w > wa.right - wa.left) w = wa.right - wa.left;
    if (h > wa.bottom - wa.top) h = wa.bottom - wa.top;
    if (x + w > wa.right) x = wa.right - w;
    if (y + h > wa.bottom) y = wa.bottom - h;
    if (x < wa.left) x = wa.left;
    if (y < wa.top) y = wa.top;
  }
  if (!register_frame_class(instance)) {
    *win32_error = GetLastError();
    return 0;
  }
  uint64_t window_token = shim_lifecycle_window_reserve(SHIM_WINDOW_POPUP);
  if (window_token == 0) {
    *win32_error = ERROR_ACCESS_DENIED;
    return 0;
  }
  uint64_t profile = shim_profile_for_browser(shim_lifecycle_browser_key(opener_handle));
  shim_lifecycle_window_profile(window_token, profile);
  popup_frame_data_t* data = shim_popup_frame_data_create(window_token,
      (int)(slot - g_frames), opener_handle, popup_id);
  if (data == NULL) {
    shim_lifecycle_window_retire(window_token);
    *win32_error = ERROR_NOT_ENOUGH_MEMORY;
    return 0;
  }
  data->profile = profile;
  memset(slot, 0, sizeof(*slot));
  slot->opener_id = opener_id;
  slot->opener_handle = opener_handle;
  slot->popup_id = popup_id;
  slot->seq = shim_popup_seq_next();
  slot->window_token = window_token;
  /* An owned window never goes behind its owner; a link's own window can. */
  int own = popup_id > 0 && (popup_id & SHIM_LINK_WINDOW_ID) != 0;
  HWND frame = CreateWindowExW(0, k_frame_class, L"", style, x, y, w, h, own ? NULL : owner, NULL, instance, data);
  DWORD create_error = frame == NULL ? GetLastError() : 0;
  if (frame == NULL || !IsWindow(frame)) {
    shim_popup_frame_data_release(data);
    shim_lifecycle_window_retire(window_token); /* also covers failure before WM_NCCREATE */
    shim_popup_frame_forget_token(window_token);
    *win32_error = create_error != 0 ? create_error : ERROR_INVALID_WINDOW_HANDLE;
    return 0;
  }
  if (slot->window_token != window_token || slot->frame != frame) {
    shim_popup_frame_release(frame);
    shim_popup_frame_data_release(data);
    *win32_error = ERROR_CANCELLED;
    return 0;
  }
  shim_popup_frame_data_release(data);
  GetClientRect(frame, &client);
  window_info->parent_window = frame;
  window_info->style = WS_CHILD | WS_VISIBLE | WS_CLIPCHILDREN | WS_CLIPSIBLINGS | WS_TABSTOP;
  window_info->ex_style = 0;
  window_info->bounds.x = 0;
  window_info->bounds.y = 0;
  window_info->bounds.width = client.right;
  window_info->bounds.height = client.bottom;
  window_info->runtime_style = CEF_RUNTIME_STYLE_CHROME; /* must match the opener */
  goCefPopupWindowPlaced(opener_handle, popup_id, x, y, w, h, client.right, client.bottom,
                         (int)dpi, (has_w && has_h ? 1 : 0) | (has_x && has_y ? 2 : 0));
  return 1;
}
