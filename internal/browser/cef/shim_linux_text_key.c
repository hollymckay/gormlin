//go:build linux

#include "shim_linux_private.h"
#include "shim_window_return.h"

/* One key or character event for a page, sent with the text it stands for.
 * The older send_key_event drops that text on X11: CEF works the character out
 * again from the Windows key code on a US layout, so 'a' (0x61, keypad 1) typed
 * "1". send_keyboard_event forwards key and text to the renderer as given.
 * CEF ignores an event it finds invalid, or one sent while the page has no view. */
int shim_linux_text_event(int handle, int type, int windows_key_code, int modifiers,
                          unsigned int dom_code, unsigned int character,
                          const unsigned short* units, int len) {
  cef_browser_t* browser = shim_table_get(handle);
  cef_browser_host_t* host = browser != NULL ? browser->get_host(browser) : NULL;
  cef_keyboard_input_event_t event;
  if (host == NULL) return 0;
  memset(&event, 0, sizeof(event));
  event.size = sizeof(event);
  event.type = (cef_key_event_type_t)type;
  event.modifiers = (uint32_t)modifiers;
  event.dom_code = dom_code;
  event.dom_key = CEF_DOM_KEY_UNICODE_FLAG | character;
  event.windows_key_code = windows_key_code;
  for (int i = 0; i < len && i < 3; i++)
    event.text[i] = event.unmodified_text[i] = units[i];
  shim_linux_agent_key(1); /* the agent's text is for the page, not the chat box (shim_linux_key_route.c) */
  host->send_keyboard_event(host, &event);
  shim_linux_agent_key(0);
  host->base.release(&host->base);
  return 1;
}