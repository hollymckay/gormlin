//go:build linux

#include "shim_linux_private.h"
#include "shim_views_private.h"
#include "shim_window_return.h"

/* Which window holds X keyboard focus for a page tab. A click in the page view
 * gives X focus to Chromium's own X window, so set_focus on the shell browser
 * does not reach the shell: keys keep going to the (possibly blocked) page.
 * The release path also blurs the page browser inside CEF. Returns -1 when unavailable, else bit 0 = the page view held X focus on
 * entry, bit 1 = it still does after release (release != 0 moves X focus to
 * the shell's window first). */
int shim_linux_page_focus(int handle, int release) {
  Display* dpy = p_cef_get_xdisplay ? p_cef_get_xdisplay() : NULL;
  shim_linux_native_t* state = shim_linux_native(handle);
  Window focus = 0; int revert = 0, result = 0;
  if (!dpy || !state || !state->browser) return -1;
  XGetInputFocus(dpy, &focus, &revert);
  if (shim_linux_focus_is_under(dpy, focus, state->browser)) result |= 1;
  if (release) {
    /* A click in the page gives that browser CEF focus even while X focus is on the
     * top-level window; the shell's set_focus alone does not take it back. */
    cef_browser_t* page = shim_table_get(handle);
    cef_browser_host_t* host = page != NULL ? page->get_host(page) : NULL;
    if (host != NULL) {
      host->set_focus(host, 0);
      host->base.release(&host->base);
    }
    /* The window then returns the keyboard to the shell, not this page. */
    shim_window_return_note_shell();
  }
  if (result && release) {
    XSetInputFocus(dpy, (Window)(uintptr_t)shim_views_window_handle(), RevertToParent, CurrentTime);
    shim_views_request_focus(g_shell_handle);
    XSync(dpy, False);
    XGetInputFocus(dpy, &focus, &revert);
    if (shim_linux_focus_is_under(dpy, focus, state->browser)) result |= 2;
  }
  return result;
}

/* A mouse press sent into a page makes Chromium raise its own window in that
 * page and give it X focus, before the send returns and without asking
 * on_set_focus. While an agent drives the page both break the cursor's place
 * (shim_linux_owner_ready) and take the keyboard from the chat box. So the
 * cursor goes back on top, and the window that held X focus before the press
 * gets it back: the application window, or another application the operator
 * is typing in. */
int shim_linux_focus_before_click(int handle, Window* held) {
  Display* dpy = p_cef_get_xdisplay ? p_cef_get_xdisplay() : NULL;
  shim_linux_native_t* state = shim_linux_native(handle);
  int revert = 0;
  if (!dpy || !state || !state->browser || !state->active) return 0;
  XGetInputFocus(dpy, held, &revert);
  return !shim_linux_focus_is_under(dpy, *held, state->browser);
}

void shim_linux_focus_after_click(int handle, Window held) {
  Display* dpy = p_cef_get_xdisplay();
  shim_linux_native_t* state = shim_linux_native(handle);
  Window focus = 0; int revert = 0;
  if (!state || !state->browser || !state->active) return;
  XRaiseWindow(dpy, state->cursor);
  XGetInputFocus(dpy, &focus, &revert);
  if (!shim_linux_focus_is_under(dpy, focus, state->browser)) return;
  XSetInputFocus(dpy, held, RevertToParent, CurrentTime);
  XSync(dpy, False);
  shim_window_return_note_shell();
  shim_emit_event(handle, SHIM_EV_KEYBOARD_RETURN, NULL, SHIM_KEYBOARD_PAGE_CLICK_RETURNED);
}

/* X delivers a key to the deepest window under the pointer that is inside the
 * focus window, so with the pointer over the page view keys reach the page, which
 * is blocked in its dialog, not the shell. While a dialog is pending the page
 * view takes no pointer input (an empty input shape, the same way):
 * the pointer is then over the shell and keys follow focus. enabled restores the
 * default input shape. Returns 1 when applied, -1 unavailable. */
int shim_linux_page_input(int handle, int enabled) {
  Display* dpy = p_cef_get_xdisplay ? p_cef_get_xdisplay() : NULL;
  shim_linux_native_t* state = shim_linux_native(handle);
  if (!dpy || !state || !state->browser) return -1;
  state->input_off = !enabled;
  if (!shim_linux_apply_region(state)) return -1;
  return 1;
}
