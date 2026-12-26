//go:build windows || darwin || linux

#include "shim_views_private.h"
#include "shim_window_return.h"
#include "shim_presentation_trace.h"
#if defined(__linux__)
#include "shim_linux_private.h"
#endif
#if defined(_WIN32)
#include "shim_content_close_windows.h"
#include "shim_secure_capture.h"
#include "shim_hidden_capture.h"
#endif
#if defined(__APPLE__)
#include "shim_presentation_mac.h"
/* Set only by the ordered Go host Close operation, never by an operator
 * window gesture. Reset when CEF finishes the authorized shell close. */
static int mac_shell_close_authorized;
void shim_mac_views_reset_close(void) { mac_shell_close_authorized = 0; }
#endif

int shim_views_can_close(void) {
  if(!shim_lifecycle_shell_can_close())return 0;
  goCefWindowClosing();return 1;
}
int shim_views_is_handle(int handle) {
  shim_slot_t* slot = shim_slot_get(handle);
  return slot != NULL && !slot->retiring && slot->view != NULL;
}
void shim_views_request_focus(int handle) {
  shim_slot_t* slot = shim_slot_get(handle);
  cef_browser_view_t* view;
  if (!slot || slot->retiring || !slot->view) return;
  view = slot->view;
#if defined(_WIN32)
  if (handle == g_shell_handle && g_window != NULL) {
    HWND window = (HWND)g_window->get_window_handle(g_window);
    /* A hidden windowed content browser can retain the native keyboard
     * focus after creation. Views focus alone does not dislodge that HWND.
     * Move Win32 focus to the CEF-owned window on its UI thread first. */
    if (window != NULL && GetForegroundWindow() == window)
      SetFocus(window);
  }
#endif
  slot = shim_slot_get(handle);
  if (!slot || slot->retiring || slot->view != view) return;
  if (view->base.is_focusable(&view->base))
    view->base.request_focus(&view->base);
}
void shim_views_request_close(int handle) {
  cef_browser_t* browser = shim_table_get(handle);
  cef_browser_host_t* host;
  if (browser == NULL) return;
  host = browser->get_host(browser);
  if (host == NULL) return;
  if(handle==g_shell_handle) {
    if(shim_lifecycle_shell_permitted && g_window)g_window->close(g_window);
    else shim_lifecycle_shell_can_close();
  } else host->close_browser(host,0);
  host->base.release(&host->base);
}

int shim_views_ready(int handle) { return shim_table_get(handle) != NULL; }
int shim_views_set_bounds(int handle, int x, int y, int w, int h) {
#if defined(__linux__)
  if (shim_linux_native(handle)) return shim_linux_set_bounds(handle, x, y, w, h);
#endif
  shim_slot_t* slot = shim_slot_get(handle);
  cef_rect_t bounds = {x, y, w, h};
  if (!slot || slot->retiring || !slot->view || w <= 0 || h <= 0) return 0;
  if (slot->overlay != NULL) {
    slot->overlay->set_bounds(slot->overlay, &bounds);
  } else {
    slot->view->base.set_bounds(&slot->view->base, &bounds);
  }
  return 1;
}

int shim_views_show(int handle, int show) {
#if defined(__linux__)
  if (shim_linux_native(handle)) return shim_linux_show(handle, show);
#endif
  shim_slot_t* slot = shim_slot_get(handle);
  if (!slot || slot->retiring || !slot->view) return 0;
  if (slot->overlay != NULL)
    slot->overlay->set_visible(slot->overlay, show != 0);
  else
    slot->view->base.set_visible(&slot->view->base, show != 0);
  return 1;
}
unsigned long long shim_views_window_handle(void) {
  if (g_window == NULL) return 0;
  return (unsigned long long)(ULONG_PTR)
      g_window->get_window_handle(g_window);
}

int shim_views_window_action(int action) {
  if (g_window == NULL || g_window->is_closed(g_window)) return 0;
  switch (action) {
    case 1: g_window->minimize(g_window); return 1;
#if defined(_WIN32)
    /* Before the window comes back: Secure content is shown only while the
     * window reads back as excluded from capture. */
    case 2: shim_secure_capture_recheck(); g_window->maximize(g_window); return 1;
    case 3: shim_secure_capture_recheck(); g_window->restore(g_window); return 1;
#else
    case 2: g_window->maximize(g_window); return 1;
    case 3: g_window->restore(g_window); return 1;
#endif
    case 4: g_window->close(g_window); return 1;
    default: return 0;
  }
}

int shim_views_window_state(void) {
  int state;
  if (g_window == NULL) return 0;
  state = 1;
  if (g_window->base.base.is_visible(&g_window->base.base)) state |= 2;
  if (g_window->is_minimized(g_window)) state |= 4;
  if (g_window->is_maximized(g_window)) state |= 8;
  if (g_window->is_closed(g_window)) state |= 16;
  return state;
}

int shim_views_window_bounds(int* x, int* y, int* width, int* height) {
  cef_rect_t bounds;
  if (g_window == NULL || x == NULL || y == NULL || width == NULL || height == NULL) return 0;
  bounds = g_window->base.base.get_bounds(&g_window->base.base);
  *x = bounds.x; *y = bounds.y; *width = bounds.width; *height = bounds.height;
  return 1;
}

/* Coming back from another app gives the keyboard back to the page that had
 * it (Windows and Linux, shim_window_return.c); otherwise shell focus is
 * reasserted. */
void CEF_CALLBACK shim_views_window_activation_changed(
    cef_window_delegate_t* self, cef_window_t* window, int active) {
  (void)self; (void)window;
  goCefWindowActivationChanged(active); /* only marks Go waiters pending */
#if !defined(__APPLE__)
  if (!active) {
    shim_window_return_deactivated();
    goto done;
  }
#endif
#if defined(_WIN32)
  /* The operator brought the window back (taskbar, Alt+Tab, restore): check
   * the exclusion again before Secure content stays on screen. */
  shim_secure_capture_recheck();
  /* A page lent to a screenshot while the window was minimized is back before the
   * keyboard and the shell look for it. */
  shim_hidden_capture_end(0);
#endif
  if (!active || g_shell_handle <= 0 ||
      !shim_views_is_handle(g_shell_handle)) goto done;
#if defined(__APPLE__)
  if (shim_mac_content_visible()) goto done;
#endif
  int handle;
  for (handle = shim_table_next(0); handle; handle = shim_table_next(handle)) {
    shim_slot_t* slot = shim_slot_get(handle);
    cef_overlay_controller_t* overlay = slot ? slot->overlay : NULL;
    if (handle != g_shell_handle && overlay && overlay->is_visible(overlay)) goto done;
  }
#if !defined(__APPLE__)
  if (shim_window_return_activated()) goto done;
#endif
  shim_focus(g_shell_handle);
  shim_emit_event(g_shell_handle, SHIM_EV_SHELL_FOCUS_REQUESTED, NULL, 0);
done:
  if (active) shim_presentation_event(SHIM_PRESENTATION_WINDOW_ACTIVATED, 0);
  if (window) window->base.base.base.release(&window->base.base.base);
}

