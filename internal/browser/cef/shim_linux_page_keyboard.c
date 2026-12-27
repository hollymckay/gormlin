//go:build linux

#include "shim_linux_private.h"
#include "shim_views_private.h"
#include "shim_window_return.h"

/* A page takes the keyboard when the operator presses a pointer button inside
 * it, or when the host focuses it. X never moves focus to a child window by
 * itself, so it is moved here; shim_linux_key_route.c says where keys go for
 * each place X focus can be. */

int shim_linux_pointer_pressed_in_page(int handle) {
  Display* dpy = p_cef_get_xdisplay ? p_cef_get_xdisplay() : NULL;
  shim_linux_native_t* state = shim_linux_native(handle);
  Window root = 0, child = 0;
  int root_x = 0, root_y = 0, x = 0, y = 0;
  unsigned int mask = 0;
  if (!dpy || !state || !state->browser ||
      !XQueryPointer(dpy, state->browser, &root, &child, &root_x, &root_y, &x, &y, &mask))
    return 0;
  return (mask & (Button1Mask | Button2Mask | Button3Mask)) != 0 &&
      x >= 0 && y >= 0 && x < state->width && y < state->height;
}

/* Only from inside the application window: a page never takes the keyboard
 * from another application, and a hidden or dialog-blocked page never takes it. */
void shim_linux_page_takes_keyboard(int handle) {
  Display* dpy = p_cef_get_xdisplay ? p_cef_get_xdisplay() : NULL;
  shim_linux_native_t* state = shim_linux_native(handle);
  Window shell = (Window)(uintptr_t)shim_views_window_handle();
  Window focus = 0;
  XWindowAttributes attributes;
  int revert = 0;
  if (!dpy || !state || !state->browser || !shell) return;
  XGetInputFocus(dpy, &focus, &revert);
  if (shim_linux_focus_is_under(dpy, focus, state->browser)) return;
  if (!state->visible || state->input_off ||
      !shim_linux_focus_is_under(dpy, focus, shell) ||
      !XGetWindowAttributes(dpy, state->browser, &attributes) ||
      attributes.map_state != IsViewable) {
    shim_emit_event(handle, SHIM_EV_KEYBOARD_RETURN, NULL, SHIM_KEYBOARD_PAGE_NOT_TAKEN);
    return;
  }
  XSetInputFocus(dpy, state->browser, RevertToParent, CurrentTime);
  XSync(dpy, False);
  shim_emit_event(handle, SHIM_EV_KEYBOARD_RETURN, NULL, SHIM_KEYBOARD_PAGE_TOOK);
}
