//go:build windows || linux

#include "shim_views_private.h"
#include "shim_window_return.h"
#include "shim_hidden_capture.h"
#if defined(__linux__)
#include "shim_linux_private.h"
#endif

/* Coming back to the window (Alt+Tab, a closed popup window or file chooser)
 * gives the keyboard back to the page that had it when the window was left,
 * as every browser does. Chromium's own activation focus goes to the shell
 * view, so the page is focused by the host on its next turn, after that. The
 * page must still be shown; a click that activates the window decides by
 * itself; otherwise the shell takes the keyboard as before. */
static int left_page;

static int page_is_live(int handle) {
  shim_slot_t* slot = handle > 0 ? shim_slot_get(handle) : NULL;
  return slot != NULL && !slot->retiring && slot->browser != NULL &&
      shim_kind_is_page(slot->context_kind);
}

#if defined(_WIN32)
static HWND page_window(int handle) {
  return (HWND)(ULONG_PTR)shim_get_hwnd(handle);
}

/* At deactivation the page's window still holds Win32 focus. */
static int page_holding_keyboard(void) {
  HWND focus = GetFocus();
  int handle;
  if (focus == NULL) return 0;
  for (handle = shim_table_next(0); handle; handle = shim_table_next(handle)) {
    HWND page = page_is_live(handle) ? page_window(handle) : NULL;
    if (page != NULL && (focus == page || IsChild(page, focus))) return handle;
  }
  return 0;
}

static int page_shown(int handle) {
  HWND page = page_is_live(handle) ? page_window(handle) : NULL;
  return page != NULL && IsWindowVisible(page) && !shim_hidden_capture_active(handle);
}

static int pointer_button_down(void) {
  return ((GetAsyncKeyState(VK_LBUTTON) | GetAsyncKeyState(VK_RBUTTON) |
           GetAsyncKeyState(VK_MBUTTON)) & 0x8000) != 0;
}
#else
static int keyboard_page;
void shim_window_return_note_page(int handle) { keyboard_page = handle; }
void shim_window_return_note_shell(void) { keyboard_page = 0; }

static int page_holding_keyboard(void) {
  return page_is_live(keyboard_page) ? keyboard_page : 0;
}

static int page_shown(int handle) {
  shim_linux_native_t* state = page_is_live(handle) ? shim_linux_native(handle) : NULL;
  return state != NULL && state->visible;
}

static int pointer_button_down(void) {
  Display* dpy = p_cef_get_xdisplay ? p_cef_get_xdisplay() : NULL;
  Window root = 0, child = 0;
  int root_x = 0, root_y = 0, x = 0, y = 0;
  unsigned int mask = 0;
  if (dpy == NULL || !XQueryPointer(dpy, DefaultRootWindow(dpy), &root, &child,
                                    &root_x, &root_y, &x, &y, &mask)) return 0;
  return (mask & (Button1Mask | Button2Mask | Button3Mask)) != 0;
}
#endif

void shim_window_return_deactivated(void) {
  int handle = page_holding_keyboard();
  left_page = handle;
  if (handle > 0)
    shim_emit_event(handle, SHIM_EV_KEYBOARD_RETURN, NULL, SHIM_KEYBOARD_LEFT_PAGE);
  else if (g_shell_handle > 0)
    shim_emit_event(g_shell_handle, SHIM_EV_KEYBOARD_RETURN, NULL, SHIM_KEYBOARD_LEFT_SHELL);
}

int shim_window_return_activated(void) {
  int handle = left_page;
  left_page = 0;
  if (handle <= 0) {
    shim_emit_event(g_shell_handle, SHIM_EV_KEYBOARD_RETURN, NULL, SHIM_KEYBOARD_BACK_TO_SHELL);
    return 0;
  }
  if (!page_shown(handle)) {
    shim_emit_event(handle, SHIM_EV_KEYBOARD_RETURN, NULL, SHIM_KEYBOARD_PAGE_GONE);
    return 0;
  }
  if (pointer_button_down()) {
    shim_emit_event(handle, SHIM_EV_KEYBOARD_RETURN, NULL, SHIM_KEYBOARD_BACK_BY_CLICK);
    return 0;
  }
  shim_emit_event(handle, SHIM_EV_KEYBOARD_RETURN, NULL, SHIM_KEYBOARD_BACK_TO_PAGE);
  return 1;
}
