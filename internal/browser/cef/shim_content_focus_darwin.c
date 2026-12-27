//go:build darwin

#include "shim_presentation_mac.h"
#include "include/capi/cef_focus_handler_capi.h"

static cef_focus_handler_t* focus_handler;
/* Set only while the host injects an agent click (UI thread, synchronous). */
static int agent_click;
void shim_mac_agent_click_begin(void) { agent_click = 1; }
void shim_mac_agent_click_end(void) { agent_click = 0; }

/* CEF hands each focus callback its own browser reference (focus_handler
 * cpptoc); the handle lookup is its last use (gormlin_bugs:591). */
static int focus_handle(cef_browser_t* browser) {
  int handle = shim_table_find_by_browser_id(browser->get_identifier(browser));
  browser->base.release(&browser->base);
  return handle;
}

static int CEF_CALLBACK set_focus(cef_focus_handler_t* self,
    cef_browser_t* browser, cef_focus_source_t source) {
  (void)self; (void)source;
  int handle = focus_handle(browser);
  shim_mac_content_t* r = shim_mac_content_get(handle);
  /* Do not move AppKit's first responder from a shell popup/composer because
   * the agent clicks; the person's own click may take focus. */
  return r && r->owner_active && agent_click;
}

static void CEF_CALLBACK take_focus(cef_focus_handler_t* self,
    cef_browser_t* browser, int next) {
  (void)self;
  int handle = focus_handle(browser);
  if (!shim_mac_content_is_handle(handle)) return;
  /* Key zero identifies CEF native traversal, not a synthesized F6 key.
   * Existing wire carries direction in the Shift modifier bit. */
  int modifiers = next ? 0 : EVENTFLAG_SHIFT_DOWN;
  shim_emit_event(handle, SHIM_EV_KEYBOARD, NULL, modifiers << 16);
}

static cef_focus_handler_t* CEF_CALLBACK get_focus(cef_client_t* client) {
  (void)client;
  focus_handler->base.add_ref(&focus_handler->base);
  return focus_handler;
}

void shim_mac_content_focus_install(cef_client_t* client) {
  if (!focus_handler) {
    focus_handler = shim_rc_new(sizeof(*focus_handler));
    if (!focus_handler) return;
    focus_handler->on_set_focus = set_focus;
    focus_handler->on_take_focus = take_focus;
  }
  client->get_focus_handler = get_focus;
  shim_mac_command_install(client); /* Chrome accelerators, shim_mac_command_darwin.m */
}
