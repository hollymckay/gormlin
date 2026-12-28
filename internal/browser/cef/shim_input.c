//go:build windows || darwin || linux

/* Host-API input injection, navigation, and read-only JS evaluation. This
 * file is the entire injection surface of the shim: cef_browser_host_t->
 * send_mouse_move_event / send_mouse_click_event / send_mouse_wheel_event
 * (Windows/Linux; macOS wheel: shim_content_wheel_darwin.m) /
 * send_key_event, plus frame load_url and execute_java_script. Nothing here
 * opens a DevTools socket, dispatches DOM events, or calls SendInput/
 * SetCursorPos; CDP is never a product path.
 *
 * Grown from the trusted-input spike's actions (single g_browser,
 * shim_click/shim_key_tap combo helpers) into a handle-addressed, full-
 * surface shape: separate move/click/wheel, and a shim_key_event that takes
 * CEF's real key-event fields instead of synthesizing a canned down+char+up
 * sequence, so the Go host can drive down/char/up independently. */

#include "shim_internal.h"
#include "shim_link_referrer.h"
#if defined(__APPLE__)
#include "shim_presentation_mac.h"
#include "shim_views_private.h"
#elif defined(__linux__)
#include "shim_linux_private.h"
#include "shim_views_private.h"
#include "shim_window_return.h"
#endif

/* get_host returns an add-ref'd host (CEF convention for this getter, unlike
 * the client-interface getters in shim_handlers.c); callers must release. */
static cef_browser_host_t* acquire_host(int handle) {
  cef_browser_t* br = shim_table_get(handle);
  if (br == NULL) return NULL;
  return br->get_host(br);
}

static void release_ref(cef_base_ref_counted_t* b) {
  if (b != NULL) b->release(b);
}

int shim_focus(int handle) {
  cef_browser_host_t* h = acquire_host(handle);
  if (h == NULL) return 0;
#if defined(__APPLE__)
  shim_mac_content_t* content = shim_mac_content_get(handle);
  if (content && content->owner_active) { release_ref(&h->base); return 1; }
  /* Typing needs the page window key; the shell command needs the shell key. */
  if (content) shim_mac_page_window_make_key(handle);
  else if (handle == g_shell_handle) shim_mac_shell_reclaim_key();
#elif defined(__linux__)
  if (shim_linux_owner_active(handle)) { release_ref(&h->base); return 1; }
  /* Like the Mac key window: the shell needs X focus back from a page. */
  if (handle == g_shell_handle) shim_linux_shell_takes_keyboard();
#else
  /* An agent's click must not pull the keyboard out of the chat box, as on
   * Mac and Linux: the agent's input goes to CEF without physical focus. */
  if (shim_owner_active(handle)) { release_ref(&h->base); return 1; }
#endif
  shim_views_request_focus(handle);
  h->set_focus(h, 1);
#if defined(__linux__)
  /* A page that already had focus inside Chromium gets no focus callback. */
  if (handle != g_shell_handle) shim_linux_page_takes_keyboard(handle);
#endif
  release_ref(&h->base);
  return 1;
}

int shim_mouse_move(int handle, int x, int y, int modifiers) {
  shim_owner_target(handle, x, y);
  cef_browser_host_t* h = acquire_host(handle);
  if (h == NULL) return 0;
  cef_mouse_event_t m;
  memset(&m, 0, sizeof(m));
  m.x = x;
  m.y = y;
  m.modifiers = (uint32_t)modifiers;
  h->send_mouse_move_event(h, &m, 0);
  release_ref(&h->base);
  return 1;
}

int shim_mouse_click(int handle, int x, int y, int button, int up,
                       int click_count, int modifiers) {
  shim_owner_target(handle, x, y);
  cef_browser_host_t* h = acquire_host(handle);
  if (h == NULL) return 0;
  cef_mouse_event_t m;
  memset(&m, 0, sizeof(m));
  m.x = x;
  m.y = y;
  m.modifiers = (uint32_t)modifiers;
#if defined(__linux__)
  Window held = 0;
  int keep = shim_linux_focus_before_click(handle, &held);
#endif
#if defined(__APPLE__)
  shim_mac_agent_click_begin();
#endif
  h->send_mouse_click_event(h, &m, (cef_mouse_button_type_t)button, up,
                            click_count);
#if defined(__APPLE__)
  shim_mac_agent_click_end();
#endif
#if defined(__linux__)
  if (keep) shim_linux_focus_after_click(handle, held);
#endif
  release_ref(&h->base);
  return 1;
}

/* macOS must never reach CEF's send_mouse_wheel_event for windowed content:
 * CefBrowserPlatformDelegateNativeMac hands the wheel to Chromium's MOUSE
 * route, which CHECK-crashes on a hidden tab (render_widget_host_impl.cc:1631,
 * 154.0.8037.98). Darwin goes through Chromium's own Cocoa wheel entry
 * instead (shim_content_wheel_darwin.m). Windows/Linux are unchanged. */
int shim_mouse_wheel(int handle, int x, int y, int delta_x, int delta_y,
                     shim_wheel_report_t* out) {
  shim_owner_target(handle, x, y);
#if defined(__APPLE__)
  return shim_mac_content_wheel(handle, x, y, delta_x, delta_y, out);
#else
  if (out) {
    memset(out, 0, sizeof(*out));
    out->mechanism = SHIM_WHEEL_MECH_CEF_HOST;
    out->detail = "none";
  }
  cef_browser_host_t* h = acquire_host(handle);
  if (h == NULL) return SHIM_WHEEL_OK; /* Existing Windows/Linux no-op. */
  cef_mouse_event_t m;
  memset(&m, 0, sizeof(m));
  m.x = x;
  m.y = y;
  h->send_mouse_wheel_event(h, &m, delta_x, delta_y);
  release_ref(&h->base);
  return SHIM_WHEEL_OK;
#endif
}

/* windows_key_code/native_key_code are passed through as CEF defines them:
 * native_key_code must already carry the WM_KEYDOWN/WM_KEYUP lParam layout
 * (repeat count in bits 0-15, scan code in bits 16-23, plus the extended/
 * context/previous-state/transition bits — bit 30 set for KEYUP per the
 * Win32 convention CEF's Windows backend expects) so that the page's
 * KeyboardEvent.code has a chance to populate. The Go caller is
 * expected to build that value from MapVirtualKeyW(vk, MAPVK_VK_TO_VSC),
 * shifted into bits 16-23, exactly as documented in cef_shim.h; this shim
 * does not recompute it, so a caller-supplied 0 will reproduce the known
 * e.code-empty caveat rather than silently "fixing" it.
 *
 * Not for a macOS page: CEF drops send_key_event there with no error. Mac
 * keys go through shim_mac_content_key (shim_content_key_darwin.m). */
int shim_key_event(int handle, int type, int windows_key_code,
                     int native_key_code, int modifiers,
                     unsigned short character,
                     unsigned short unmodified_character) {
  cef_browser_host_t* h = acquire_host(handle);
  if (h == NULL) return 0;
  cef_key_event_t e;
  memset(&e, 0, sizeof(e));
  e.size = sizeof(e);
  e.type = (cef_key_event_type_t)type;
  e.windows_key_code = windows_key_code;
  e.native_key_code = native_key_code;
  e.modifiers = (uint32_t)modifiers;
  e.character = character;
  e.unmodified_character = unmodified_character;
#if defined(__linux__)
  shim_linux_agent_key(1);
#endif
  h->send_key_event(h, &e);
#if defined(__linux__)
  shim_linux_agent_key(0);
#endif
  release_ref(&h->base);
  return 1;
}

int shim_load_url(int handle, const unsigned short* url, int len) {
  cef_browser_t* br = shim_table_get(handle);
  if (br == NULL || url == NULL || len <= 0) return 0;
  cef_frame_t* f = br->get_main_frame(br);
  if (f == NULL) return 0;
  cef_string_t u;
  shim_set_str(&u, url, len);
  f->load_url(f, &u);
  release_ref(&f->base);
  return 1;
}

int shim_load_link(int handle, const unsigned short* url, int len, int ticket) {
  cef_browser_t* br = shim_table_get(handle);
  if (br == NULL || url == NULL || len <= 0) return 0;
  cef_string_t u;
  shim_set_str(&u, url, len);
  return shim_link_referrer_load(br, &u, ticket);
}

int shim_go_back(int handle) {
  cef_browser_t* br = shim_table_get(handle);
  if (br == NULL || !br->can_go_back(br)) return 0;
  br->go_back(br);
  return 1;
}

int shim_go_forward(int handle) {
  cef_browser_t* br = shim_table_get(handle);
  if (br == NULL || !br->can_go_forward(br)) return 0;
  br->go_forward(br);
  return 1;
}

void shim_reload(int handle) {
  cef_browser_t* br = shim_table_get(handle);
  if (br != NULL) br->reload(br);
}

void shim_stop_load(int handle) {
  cef_browser_t* br = shim_table_get(handle);
  if (br != NULL) br->stop_load(br);
}

int shim_can_go_back(int handle) {
  cef_browser_t* br = shim_table_get(handle);
  return br != NULL && br->can_go_back(br);
}

int shim_can_go_forward(int handle) {
  cef_browser_t* br = shim_table_get(handle);
  return br != NULL && br->can_go_forward(br);
}

/* Measurement/read only — see shim.h: this never dispatches input and must
 * not be used to synthesize clicks/keys/values. Results
 * come back to Go via console.log + SHIM_EV_CONSOLE, not a return value. */
void shim_eval_js(int handle, const unsigned short* code, int len) {
  cef_browser_t* br = shim_table_get(handle);
  if (br == NULL) return;
  cef_frame_t* f = br->get_main_frame(br);
  if (f == NULL) return;
  cef_string_t c;
  shim_set_str(&c, code, len);
  f->execute_java_script(f, &c, NULL, 0);
  release_ref(&f->base);
}
