//go:build windows || darwin || linux

#include "shim_internal.h"
#include "shim_download.h"
#include "include/cef_command_ids.h"
#if defined(__APPLE__)
#include "shim_mac_key_route.h"
#endif

#if defined(__linux__)
#include "shim_window_return.h"
enum { NATIVE_INPUT_BROWSER_KEY_PRE = 2, NATIVE_INPUT_BROWSER_KEY_POST = 3 };
extern void shim_native_input_observe(int handle, int phase);
#endif

/* The browser-shortcut modifier: Command on macOS, Ctrl elsewhere. The key
 * list below is the one C-side table for every OS; the Go table in
 * cmd/gormlin/browserkeyboard.go decides what each chord means. */
#if defined(__APPLE__)
#define GORMLIN_PRIMARY_MOD EVENTFLAG_COMMAND_DOWN
#define GORMLIN_NOT_PRIMARY_MODS (EVENTFLAG_CONTROL_DOWN | EVENTFLAG_ALT_DOWN | EVENTFLAG_ALTGR_DOWN)
#else
#define GORMLIN_PRIMARY_MOD EVENTFLAG_CONTROL_DOWN
#define GORMLIN_NOT_PRIMARY_MODS (EVENTFLAG_ALT_DOWN | EVENTFLAG_COMMAND_DOWN | EVENTFLAG_ALTGR_DOWN)
#endif

/* Modifiers that keep F6 with the page; Shift (and Ctrl off macOS) leave it
 * a focus-zone key. */
#if defined(__APPLE__)
#define GORMLIN_F6_EXCLUDED_MODS (EVENTFLAG_COMMAND_DOWN | EVENTFLAG_CONTROL_DOWN | \
                                  EVENTFLAG_ALT_DOWN | EVENTFLAG_ALTGR_DOWN)
#else
#define GORMLIN_F6_EXCLUDED_MODS (EVENTFLAG_COMMAND_DOWN | EVENTFLAG_ALT_DOWN | EVENTFLAG_ALTGR_DOWN)
#endif

static cef_keyboard_handler_t* g_keyboard = NULL;

static int pre_key_event(cef_browser_t* browser, const cef_key_event_t* event,
                         int* is_keyboard_shortcut) {
  if (browser == NULL || event == NULL) return 0;
  int trace_handle = shim_table_find_by_browser_id(browser->get_identifier(browser));
  if (trace_handle != 0) shim_focus_trace_key(trace_handle, 3);
#if defined(__linux__)
  if (trace_handle != 0)
    shim_native_input_observe(trace_handle, NATIVE_INPUT_BROWSER_KEY_PRE);
  /* A key that reached a page only because the pointer rests over it belongs
   * to the application's controls (shim_linux_key_route.c). */
  if (trace_handle != 0 && shim_linux_page_key_to_shell(trace_handle, event)) return 1;
#endif
  if (event->type != KEYEVENT_RAWKEYDOWN) return 0;
  int save_mods = event->modifiers & (GORMLIN_PRIMARY_MOD | GORMLIN_NOT_PRIMARY_MODS | EVENTFLAG_SHIFT_DOWN);
  if ((event->windows_key_code & 0xffff) == 0x53 && save_mods == GORMLIN_PRIMARY_MOD &&
      shim_download_gate_save_page(browser, IDC_SAVE_PAGE)) {
    if (is_keyboard_shortcut != NULL) *is_keyboard_shortcut = 1;
    return 1;
  }
#if !defined(__APPLE__)
  /* Chrome-on-Windows shortcuts without Ctrl: Alt+Left/Right history, F5
   * reload, and Esc (observed only, the page still receives it). Browser
   * contexts only, so the shell and its chat composer never lose a key. */
  if (trace_handle != 0 && shim_kind_is_page(shim_slot_get(trace_handle)->context_kind)) {
    int k = event->windows_key_code & 0xffff;
    int mods = event->modifiers & (EVENTFLAG_SHIFT_DOWN | EVENTFLAG_CONTROL_DOWN |
                                   EVENTFLAG_ALT_DOWN | EVENTFLAG_COMMAND_DOWN |
                                   EVENTFLAG_ALTGR_DOWN);
    int packed = k | ((event->modifiers & 0xffff) << 16);
    if ((mods == EVENTFLAG_ALT_DOWN && (k == 0x25 || k == 0x27)) ||
        (k == 0x74 && (mods == 0 || mods == EVENTFLAG_CONTROL_DOWN ||
                       mods == EVENTFLAG_SHIFT_DOWN))) {
      if (is_keyboard_shortcut != NULL) *is_keyboard_shortcut = 1;
      goCefEvent(trace_handle, SHIM_EV_KEYBOARD, NULL, 0, packed);
      return 1;
    }
    if (k == 0x1b && mods == 0) {
      goCefEvent(trace_handle, SHIM_EV_KEYBOARD, NULL, 0, packed);
      return 0;
    }
  }
#endif
  /* F6 / Shift+F6 in a page leave it for the shell's focus zones on every OS,
   * and Ctrl+F6 / Ctrl+Shift+F6 do the same on Windows and Linux. On macOS
   * Control+F6 stays with the page: the host's macOS chord table takes
   * Command chords only. The shell's own view keeps F6 for its DOM listener. */
  if (event->windows_key_code == 0x75 && !(event->modifiers & GORMLIN_F6_EXCLUDED_MODS)) {
    int h = shim_table_find_by_browser_id(browser->get_identifier(browser));
    if (!h || !shim_kind_is_page(shim_slot_get(h)->context_kind)) return 0;
    if (is_keyboard_shortcut) *is_keyboard_shortcut = 1;
    goCefEvent(h, SHIM_EV_KEYBOARD, NULL, 0, 0x75 | ((event->modifiers & 0xffff) << 16));
    return 1;
  }
  if ((event->modifiers & GORMLIN_PRIMARY_MOD) == 0) return 0;
#if defined(__APPLE__)
  /* Last native chance for Command-Q when the page has focus; the AppKit
   * local monitor and sendEvent: routes normally act first. */
  if (shim_mac_key_route_cef_quit(event->windows_key_code, event->modifiers)) {
    if (is_keyboard_shortcut != NULL) *is_keyboard_shortcut = 1;
    return 1;
  }
#endif
  if ((event->modifiers & GORMLIN_NOT_PRIMARY_MODS) != 0) return 0;
  int key = event->windows_key_code & 0xffff;
  int shift = (event->modifiers & EVENTFLAG_SHIFT_DOWN) != 0;
  int h = trace_handle;
  if (h == 0) return 0;
  int zoom_key = key == 0xbb || key == 0x6b || key == 0xbd || key == 0x6d || key == 0x30 || key == 0x60;
  if (zoom_key && shim_kind_is_page(shim_slot_get(h)->context_kind)) {
    if (is_keyboard_shortcut != NULL) *is_keyboard_shortcut = 1;
    int packed = key | ((event->modifiers & 0xffff) << 16);
    goCefEvent(h, SHIM_EV_KEYBOARD, NULL, 0, packed);
    return 1;
  }
  /* Tab, PageUp/PageDown, R: Ctrl and Ctrl+Shift. 1-9, D, H, J: Ctrl only.
   * O (the bookmarks list) and N (a new secure tab, never Chrome's incognito
   * window): Ctrl+Shift only. */
  if (shim_kind_is_page(shim_slot_get(h)->context_kind) &&
      (key == 0x09 || key == 0x21 || key == 0x22 || key == 0x52 ||
       (shift && (key == 0x4f || key == 0x4e)) ||
       (!shift && ((key >= 0x31 && key <= 0x39) || key == 0x44 ||
                   key == 0x48 || key == 0x4a)))) {
    if (is_keyboard_shortcut != NULL) *is_keyboard_shortcut = 1;
    goCefEvent(h, SHIM_EV_KEYBOARD, NULL, 0, key | ((event->modifiers & 0xffff) << 16));
    return 1;
  }
  if (key != 0x4c && key != 0x54 && key != 0x57) return 0;
  /* The shell's own view keeps L/T/W: the frontend's DOM listener owns them
   * there (answer-first Ctrl+W, address-field focus) and the host fan-out
   * does not route shell events, so swallowing them here lost the key. */
  if (!shim_kind_is_page(shim_slot_get(h)->context_kind)) return 0;
  if ((key == 0x57 || key == 0x4c) && shift) return 0;
  if (is_keyboard_shortcut != NULL) *is_keyboard_shortcut = 1;
  int packed = key | ((event->modifiers & 0xffff) << 16);
  goCefEvent(h, SHIM_EV_KEYBOARD, NULL, 0, packed);
  return 1;
}

/* CEF hands this callback its own browser reference (keyboard_handler
 * cpptoc); it is released once, after every exit of pre_key_event
 * (gormlin_bugs:591). */
static int CEF_CALLBACK on_pre_key_event(cef_keyboard_handler_t* self,
                                         cef_browser_t* browser,
                                         const cef_key_event_t* event,
                                         cef_event_handle_t os_event,
                                         int* is_keyboard_shortcut) {
  (void)self;
  (void)os_event;
  int handled = pre_key_event(browser, event, is_keyboard_shortcut);
  if (browser != NULL) browser->base.release(&browser->base);
  return handled;
}

/* View page source: Ctrl+U on Windows and Linux, Command+Option+U on macOS.
 * It is taken in on_key_event, after the page left the key unhandled, as
 * Chrome does, so a web editor keeps Ctrl+U for underline. Go's shortcut table
 * (cmd/gormlin/browser_context_tab.go) opens the source in a Gormlin tab. */
static int view_source_chord(const cef_key_event_t* event) {
  int mods = event->modifiers & (EVENTFLAG_SHIFT_DOWN | EVENTFLAG_CONTROL_DOWN |
                                 EVENTFLAG_ALT_DOWN | EVENTFLAG_COMMAND_DOWN |
                                 EVENTFLAG_ALTGR_DOWN);
#if defined(__APPLE__)
  int chord = EVENTFLAG_COMMAND_DOWN | EVENTFLAG_ALT_DOWN;
#else
  int chord = EVENTFLAG_CONTROL_DOWN;
#endif
  return event->type == KEYEVENT_RAWKEYDOWN &&
         (event->windows_key_code & 0xffff) == 0x55 && mods == chord;
}

/* The shell's search and Find in page: Ctrl+K and Ctrl+F on Windows and Linux,
 * Command+K and Command+F on macOS. Like view source they are taken only after
 * the page left the key unhandled, so a site with its own Ctrl+K (a command
 * palette) or its own find (Google Docs, a code editor) keeps it. */
static int search_or_find_chord(const cef_key_event_t* event) {
  int mods = event->modifiers & (EVENTFLAG_SHIFT_DOWN | EVENTFLAG_CONTROL_DOWN |
                                 EVENTFLAG_ALT_DOWN | EVENTFLAG_COMMAND_DOWN |
                                 EVENTFLAG_ALTGR_DOWN);
  int key = event->windows_key_code & 0xffff;
  return event->type == KEYEVENT_RAWKEYDOWN &&
         (key == 0x4b || key == 0x46) && mods == GORMLIN_PRIMARY_MOD;
}

static int CEF_CALLBACK on_key_event(cef_keyboard_handler_t* self,
    cef_browser_t* browser, const cef_key_event_t* event, cef_event_handle_t os_event) {
  (void)self; (void)os_event;
  if (!browser) return 0;
  int h = shim_table_find_by_browser_id(browser->get_identifier(browser));
  /* CEF handed this callback its own browser reference (keyboard_handler
   * cpptoc); the lookup above was its last use (gormlin_bugs:591). */
  browser->base.release(&browser->base);
  if (!event) return 0;
  if (h != 0) shim_focus_trace_key(h, 4);
#if defined(__linux__)
  if (h != 0) shim_native_input_observe(h, NATIVE_INPUT_BROWSER_KEY_POST);
#endif
  if (h != 0 && (view_source_chord(event) || search_or_find_chord(event)) && shim_slot_get(h) != NULL &&
      shim_kind_is_page(shim_slot_get(h)->context_kind)) {
    goCefEvent(h, SHIM_EV_KEYBOARD, NULL, 0,
               (event->windows_key_code & 0xffff) | ((event->modifiers & 0xffff) << 16));
    return 1;
  }
#if defined(__APPLE__)
  if (event->type != KEYEVENT_RAWKEYDOWN ||
      event->windows_key_code != 0x1b ||
      (event->modifiers & (EVENTFLAG_COMMAND_DOWN | EVENTFLAG_CONTROL_DOWN | EVENTFLAG_ALT_DOWN))) return 0;
  if (!h || !shim_kind_is_page(shim_slot_get(h)->context_kind)) return 0;
  goCefEvent(h, SHIM_EV_KEYBOARD, NULL, 0, 0x1b);
  return 1;
#endif
  return 0;
}

void shim_keyboard_init(void) {
  g_keyboard = (cef_keyboard_handler_t*)shim_rc_new(sizeof(cef_keyboard_handler_t));
  if (g_keyboard != NULL) g_keyboard->on_pre_key_event = on_pre_key_event;
  if (g_keyboard != NULL) g_keyboard->on_key_event = on_key_event;
}

/* The same packed key event, raised by Chrome's command layer instead of the
 * page's key event; Go logs the tag as the zoom source. */
void shim_emit_chrome_command_key(int handle, int packed) {
  static const unsigned short tag[] = {'c', 'h', 'r', 'o', 'm', 'e', '_', 'c', 'o', 'm', 'm', 'a', 'n', 'd'};
  cef_string_t source;
  shim_set_str(&source, tag, (int)(sizeof(tag) / sizeof(tag[0])));
  shim_emit_event(handle, SHIM_EV_KEYBOARD, &source, packed);
}

void shim_keyboard_install(cef_client_t* client) {
  client->get_keyboard_handler = shim_get_keyboard_handler;
#if !defined(__APPLE__)
  shim_zoom_command_install(client); /* macOS: shim_mac_command_darwin.m */
#endif
}

cef_keyboard_handler_t* CEF_CALLBACK shim_get_keyboard_handler(cef_client_t* self) {
  (void)self;
  if (g_keyboard == NULL) return NULL;
  g_keyboard->base.add_ref(&g_keyboard->base);
  return g_keyboard;
}
