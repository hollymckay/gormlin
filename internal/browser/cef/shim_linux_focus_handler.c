//go:build linux

#include "shim_linux_private.h"
#include "shim_window_return.h"
#include "shim_page_activation.h"
#include "include/capi/cef_focus_handler_capi.h"

/* Linux learns which page last gained keyboard focus from CEF, because X focus
 * has already moved to the other window by the time the application window is
 * told it was deactivated (shim_window_return.c). A page that gained focus by
 * a pointer press inside it also takes X focus from the application window
 * (shim_linux_key_route.c); every other focus callback keeps CEF's default. */
static cef_focus_handler_t* focus_handler;

/* CEF asks for focus for every navigation it starts, and a page can ask too.
 * Allowed, CEF gives X focus to its own window inside the page view and the
 * chat box loses the keyboard. While an agent drives the page such a request
 * is refused, unless the operator's own pointer button is down in the page. */
static int CEF_CALLBACK focus_set(cef_focus_handler_t* self,
                                  cef_browser_t* browser, cef_focus_source_t source) {
  int handle;
  (void)self; (void)source;
  if (browser == NULL) return 0;
  handle = shim_table_find_by_browser_id(browser->get_identifier(browser));
  browser->base.release(&browser->base); /* as focus_got below */
  if (handle <= 0 || !shim_linux_owner_active(handle) ||
      shim_linux_pointer_pressed_in_page(handle)) return 0;
  shim_emit_event(handle, SHIM_EV_KEYBOARD_RETURN, NULL, SHIM_KEYBOARD_PAGE_REFUSED);
  return 1;
}

static void CEF_CALLBACK focus_got(cef_focus_handler_t* self,
                                   cef_browser_t* browser) {
  int handle;
  shim_slot_t* slot;
  (void)self;
  if (browser == NULL) return;
  handle = shim_table_find_by_browser_id(browser->get_identifier(browser));
  /* CEF handed this callback its own browser reference (focus_handler
   * cpptoc); the lookup above was its last use (gormlin_bugs:591). */
  browser->base.release(&browser->base);
  slot = handle > 0 ? shim_slot_get(handle) : NULL;
  if (slot != NULL && !slot->retiring && shim_kind_is_page(slot->context_kind)) {
    shim_window_return_note_page(handle);
    /* Chromium also focuses a page when a key reaches it only because the
     * pointer rests over it; that is not the operator choosing the page. */
    if (shim_linux_pointer_pressed_in_page(handle)) {
      shim_linux_page_takes_keyboard(handle);
      /* The shell's own fields see no blur; it is told the operator moved. */
      shim_emit_event(handle, SHIM_EV_PAGE_ACTIVATED, NULL,
                      SHIM_PAGE_ACTIVATED_POINTER_DOWN);
    }
  }
}

static cef_focus_handler_t* CEF_CALLBACK get_focus(cef_client_t* client) {
  (void)client;
  focus_handler->base.add_ref(&focus_handler->base);
  return focus_handler;
}

void shim_linux_focus_install_client(cef_client_t* client) {
  if (focus_handler == NULL) {
    focus_handler = shim_rc_new(sizeof(*focus_handler));
    if (focus_handler == NULL) return;
    focus_handler->on_set_focus = focus_set;
    focus_handler->on_got_focus = focus_got;
  }
  client->get_focus_handler = get_focus;
}
