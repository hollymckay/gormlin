//go:build linux

#include "shim_linux_private.h"
#include "shim_views_private.h"
#include "shim_window_return.h"

/* On Linux each page is its own X window, a child of the application window,
 * and the application's own controls (chat box, address bar, panels) are drawn
 * in the application window itself. Two X rules decide where a key goes:
 *  - X focus does not move to a page's window when the page is clicked. A page
 *    that the operator presses, or the host focuses, is given X focus
 *    (shim_linux_page_keyboard.c) and keeps its keys wherever the pointer is.
 *    When the shell asks for the keyboard, X focus goes back to the
 *    application window.
 *  - X gives a key to the window under the pointer when that lies inside the
 *    focus window. With X focus on the application window and the pointer
 *    resting over a page, a key reaches the page; it is handed to the shell
 *    browser instead and the page never sees it.
 * Each change of route is one SHIM_EV_KEYBOARD_RETURN; no key is reported.
 *
 * Known limit: CEF works out a handed-over key's character from its key code
 * on a US layout, so a character that needs another layout or a compose
 * sequence arrives wrong in the shell while the pointer rests over a page. */
static int keys_to_shell; /* the page whose keys go to the shell, 0 when none */
static int agent_key;    /* the agent's own key is being sent: it is for the page, wherever the pointer rests */

void shim_linux_agent_key(int on) { agent_key = on; }

static Display* route_display(void) {
  return p_cef_get_xdisplay ? p_cef_get_xdisplay() : NULL;
}

int shim_linux_page_key_to_shell(int handle, const cef_key_event_t* event) {
  Display* dpy = route_display();
  shim_linux_native_t* state = shim_linux_native(handle);
  Window shell = (Window)(uintptr_t)shim_views_window_handle();
  Window focus = 0;
  int revert = 0;
  cef_browser_t* browser;
  cef_browser_host_t* host;
  if (!dpy || !state || !state->browser || !shell ||
      g_shell_handle <= 0 || event == NULL || agent_key) return 0;
  XGetInputFocus(dpy, &focus, &revert);
  if (shim_linux_focus_is_under(dpy, focus, state->browser) ||
      !shim_linux_focus_is_under(dpy, focus, shell)) {
    if (keys_to_shell == handle) {
      keys_to_shell = 0;
      shim_emit_event(handle, SHIM_EV_KEYBOARD_RETURN, NULL, SHIM_KEYBOARD_PAGE_KEYS_TO_PAGE);
    }
    return 0;
  }
  browser = shim_table_get(g_shell_handle);
  host = browser != NULL ? browser->get_host(browser) : NULL;
  if (host == NULL) return 0;
  host->send_key_event(host, event);
  /* Chromium drops the character and the key-up that follow a key-down taken
   * from a page, so the shell would see a key that types nothing. Both are
   * sent here, in the order Chromium itself produces them, with the key code
   * as it came: CEF works the character out from it. */
  if (event->type == KEYEVENT_RAWKEYDOWN) {
    cef_key_event_t next = *event;
    if (event->character != 0) {
      next.type = KEYEVENT_CHAR;
      host->send_key_event(host, &next);
    }
    next.type = KEYEVENT_KEYUP;
    host->send_key_event(host, &next);
  }
  host->base.release(&host->base);
  if (keys_to_shell != handle) {
    keys_to_shell = handle;
    shim_emit_event(handle, SHIM_EV_KEYBOARD_RETURN, NULL, SHIM_KEYBOARD_PAGE_KEYS_TO_SHELL);
  }
  return 1;
}

void shim_linux_shell_takes_keyboard(void) {
  Display* dpy = route_display();
  Window shell = (Window)(uintptr_t)shim_views_window_handle();
  Window focus = 0;
  int revert = 0, handle;
  shim_window_return_note_shell();
  if (!dpy || !shell) return;
  XGetInputFocus(dpy, &focus, &revert);
  for (handle = shim_table_next(0); handle; handle = shim_table_next(handle)) {
    shim_linux_native_t* state = shim_linux_native(handle);
    if (!state || !state->browser ||
        !shim_linux_focus_is_under(dpy, focus, state->browser)) continue;
    XSetInputFocus(dpy, shell, RevertToParent, CurrentTime);
    XSync(dpy, False);
    shim_emit_event(handle, SHIM_EV_KEYBOARD_RETURN, NULL, SHIM_KEYBOARD_PAGE_RELEASED);
    return;
  }
}
