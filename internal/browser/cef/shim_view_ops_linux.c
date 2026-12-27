//go:build linux

#include "shim_linux_private.h"
#include "shim_views_private.h"

int shim_create_browser(void* parent, int x, int y, int w, int h,
                        const unsigned short* url, int len) {
  if ((Window)(uintptr_t)parent != (Window)(uintptr_t)shim_views_window_handle()) {
    shim_creation_begin();
    return shim_creation_fail("content_child_parent_not_cef_shell");
  }
  return shim_linux_create_content(x, y, w, h, url, len, SHIM_CONTEXT_CONTENT);
}
int shim_create_secure_browser(void* parent, int x, int y, int w, int h,
                               const unsigned short* url, int len) {
  if ((Window)(uintptr_t)parent != (Window)(uintptr_t)shim_views_window_handle()) {
    shim_creation_begin();
    return shim_creation_fail("content_child_parent_not_cef_shell");
  }
  return shim_linux_create_content(x, y, w, h, url, len, SHIM_CONTEXT_SECURE);
}
int shim_create_private_page(void* parent, int x, int y, int w, int h,
                             const unsigned short* url, int len) {
  if ((Window)(uintptr_t)parent != (Window)(uintptr_t)shim_views_window_handle()) {
    shim_creation_begin();
    return shim_creation_fail("content_child_parent_not_cef_shell");
  }
  return shim_linux_create_content(x, y, w, h, url, len, SHIM_CONTEXT_PRIVATE);
}
int shim_create_shell_browser(void* parent, int x, int y, int w, int h,
                              const unsigned short* url, int len) {
  (void)parent; (void)x; (void)y; (void)w; (void)h; (void)url; (void)len;
  shim_creation_begin();
  return shim_creation_fail("linux_shell_requires_views_window");
}
int shim_set_bounds(int handle, int x, int y, int w, int h, unsigned int* error) {
  if (error) *error = 0;
  if (shim_linux_native(handle)) return shim_linux_set_bounds(handle, x, y, w, h);
  return shim_views_set_bounds(handle, x, y, w, h);
}
void shim_show(int handle, int show) {
  (void)shim_views_show(handle, show && shim_page_profile_show_allowed(handle));
}
/* The shell has no CEF-owned child window of its own: its native window is the
 * Views window, which is what a whole-app capture asks for. A page answers with
 * its own X child, and a closed or retiring handle with 0. */
unsigned long long shim_get_hwnd(int handle) {
  shim_linux_native_t* state;
  if (handle > 0 && handle == g_shell_handle && shim_views_is_handle(handle))
    return shim_views_window_handle();
  state = shim_linux_native(handle);
  return state ? (unsigned long long)state->browser : 0;
}
void shim_close(int handle) { shim_views_request_close(handle); }
/* A page tab is asked: close_browser(0) runs its beforeunload, which may ask
 * the person (Leave this page?); Stay keeps it. Once it agrees CEF closes its
 * X child as it does for the forced close, and BeforeClose follows. The shell
 * and other browsers keep the forced close. */
int shim_close_ask(int handle) {
  cef_browser_t* browser = shim_table_get(handle);
  cef_browser_host_t* host;
  if (browser == NULL) return 0;
  if (!shim_linux_native(handle)) {
    shim_views_request_close(handle);
    return 1;
  }
  host = browser->get_host(browser);
  if (host == NULL) return 0;
  host->close_browser(host, 0);
  host->base.release(&host->base);
  return 1;
}

int shim_views_input_enabled(int handle) {
  if (!shim_views_is_handle(handle)) return -1;
  cef_view_t* view = &shim_slot_get(handle)->view->base;
  return view->is_enabled(view);
}
int shim_views_set_input_enabled(int handle, int enabled) {
  if (!shim_views_is_handle(handle)) return 0;
  cef_view_t* view = &shim_slot_get(handle)->view->base;
  view->set_enabled(view, enabled != 0);
  return view->is_enabled(view) == (enabled != 0);
}
int shim_owner_reserve(int handle) {
  shim_slot_t* slot = shim_slot_get(handle);
  if (!slot || slot->retiring) return 0;
  if (slot->owner_state) return 1;
  slot->owner_state = calloc(1, sizeof(shim_linux_native_t));
  if (slot->owner_state)
    ((shim_linux_native_t*)slot->owner_state)->handle = handle;
  return slot->owner_state != NULL;
}
int shim_set_input_owner(int handle, const unsigned short* label, int len) {
  return shim_linux_owner_set(handle, label, len);
}
int shim_input_ready(int handle) {
  shim_linux_native_t* state = shim_linux_native(handle);
  return state && state->browser && (!state->active || shim_linux_owner_ready(handle));
}
int shim_owner_refresh(int handle) {
  shim_linux_native_t* state = shim_linux_native(handle);
  return state && (!state->active || shim_linux_owner_ready(handle));
}
void shim_owner_target(int handle, int x, int y) { shim_linux_owner_target(handle, x, y); }
void shim_owner_forget(int handle) { shim_linux_owner_forget(handle); }
void shim_owner_occlusion(int handle, const shim_occlusion_rect_t* rects, int count) {
  (void)shim_linux_set_occlusions(handle, rects, count);
}
int shim_set_window_occlusions(int handle, const shim_occlusion_rect_t* rects, int count) {
  if (shim_linux_native(handle)) return shim_linux_set_occlusions(handle, rects, count);
  return shim_views_is_handle(handle) && count == 0 && rects == NULL;
}
int shim_owner_readback(int handle, shim_owner_readback_t* out) {
  if (shim_linux_native(handle)) return shim_linux_owner_readback(handle, out);
  return 0;
}
