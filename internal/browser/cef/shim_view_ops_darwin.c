//go:build darwin

#include <string.h>
#include "shim_presentation_mac.h"
#include "shim_views_private.h"

/* Legacy Create is routed to the same owned content embedding; shell creation
 * remains CreateShellWindow, so there is never a second shell browser. */
int shim_create_browser(void* parent, int x, int y, int w, int h,
                        const unsigned short* url, int len) {
  (void)parent;
  return shim_mac_content_create(x, y, w, h, url, len, SHIM_CONTEXT_CONTENT);
}
int shim_create_secure_browser(void* parent, int x, int y, int w, int h,
                               const unsigned short* url, int len) {
  (void)parent;
  return shim_mac_content_create(x, y, w, h, url, len, SHIM_CONTEXT_SECURE);
}
int shim_create_private_page(void* parent, int x, int y, int w, int h,
                             const unsigned short* url, int len) {
  (void)parent;
  return shim_mac_content_create(x, y, w, h, url, len, SHIM_CONTEXT_PRIVATE);
}
int shim_create_shell_browser(void* parent, int x, int y, int w, int h,
                              const unsigned short* url, int len) {
  (void)parent; (void)x; (void)y; (void)w; (void)h; (void)url; (void)len;
  shim_creation_begin();
  return shim_creation_fail("mac_shell_requires_views_window");
}
int shim_set_bounds(int handle, int x, int y, int w, int h,
                    unsigned int* native_error) {
  if (native_error) *native_error = 0;
  if (shim_mac_content_is_handle(handle))
    return shim_mac_content_set_bounds(handle, x, y, w, h);
  return shim_views_set_bounds(handle, x, y, w, h);
}
void shim_show(int handle, int show) {
  if (show && !shim_page_profile_show_allowed(handle)) show = 0;
  if (shim_mac_content_is_handle(handle)) shim_mac_content_show(handle, show);
  else shim_views_show(handle, show);
}
unsigned long long shim_get_hwnd(int handle) {
  cef_browser_t* browser = shim_table_get(handle);
  cef_browser_host_t* host = browser ? browser->get_host(browser) : NULL;
  if (!host) return 0;
  unsigned long long out = (unsigned long long)(uintptr_t)host->get_window_handle(host);
  host->base.release(&host->base);
  return out;
}
/* A Mac page closes through its own Views window (cefclient order); the shell
 * and non-page browsers keep the browser-level close. */
void shim_close(int handle) {
  if (shim_mac_content_is_handle(handle))
    shim_mac_page_window_request_close(handle, "host_close");
  else
    shim_views_request_close(handle);
}
/* A Mac page close already asks (can_close -> try_close_browser). */
int shim_close_ask(int handle) {
  if (!shim_mac_content_is_handle(handle) && shim_table_get(handle) == NULL) return 0;
  shim_close(handle);
  return 1;
}
/* A Mac quit asks the pages through AppKit's terminate path, which shows and
 * cancels on the page prompt itself (shim_mac_app_darwin.m cancelTerminate:). */
void shim_page_close_prompt_raised(int handle) { (void)handle; }
void shim_page_close_declined(int handle) { (void)handle; }

static const char* owner_stage = "none";
/* The refusal names the content record's own failure stage when it recorded one; the boundary word is only the fallback. */
static const char* content_refusal(int handle) {
  shim_mac_content_t* r = shim_mac_content_get(handle);
  if (r && r->failure && strcmp(r->failure, "none") != 0) return r->failure;
  return "content_input_boundary_unavailable";
}
const char* shim_owner_error_stage(void) { return owner_stage; }
unsigned int shim_owner_error_code(void) { return 0; }
int shim_views_input_enabled(int handle) {
  shim_mac_content_t* r = shim_mac_content_get(handle);
  if (r) return shim_mac_content_input_ready(handle) ? 1 : -1;
  if (!shim_views_is_handle(handle)) return -1;
  cef_view_t* view = &shim_slot_get(handle)->view->base;
  return view->is_enabled(view);
}
int shim_views_set_input_enabled(int handle, int enabled) {
  if (shim_mac_content_is_handle(handle)) {
    shim_mac_content_t* r = shim_mac_content_get(handle);
    /* Content owner is changed only with its label through set_owner. */
    return shim_mac_content_input_ready(handle) && !r->owner_active == !!enabled;
  }
  if (!shim_views_is_handle(handle)) return 0;
  cef_view_t* view = &shim_slot_get(handle)->view->base;
  view->set_enabled(view, enabled != 0);
  return view->is_enabled(view) == (enabled != 0);
}
int shim_set_input_owner(int handle, const unsigned short* label, int len) {
  owner_stage = "none";
  if (!shim_mac_content_set_owner(handle, label, len)) {
    owner_stage = content_refusal(handle);
    return 1;
  }
  return 0;
}
int shim_input_ready(int handle) {
  owner_stage = "none";
  if (handle == g_shell_handle && shim_views_is_handle(handle)) return 1;
  if (!shim_mac_content_input_ready(handle)) {
    owner_stage = content_refusal(handle);
    return 0;
  }
  return 1;
}
int shim_owner_refresh(int handle) {
  shim_mac_content_t* r = shim_mac_content_get(handle);
  if (r) shim_mac_content_refresh(r);
  return shim_input_ready(handle);
}
void shim_owner_target(int handle, int x, int y) { shim_mac_content_target(handle, x, y); }
void shim_owner_forget(int handle) {
  shim_mac_content_t* r = shim_mac_content_get(handle);
  if (!r) return;
  r->owner_active = 0;
  free(r->label); r->label = NULL; r->label_len = 0;
  shim_mac_cursor_remove(r);
}
void shim_owner_occlusion(int handle, const shim_occlusion_rect_t* rects, int count) {
  shim_mac_content_set_holes(handle, rects, count);
}
int shim_set_window_occlusions(int handle, const shim_occlusion_rect_t* rects, int count) {
  if (shim_mac_content_is_handle(handle))
    return shim_mac_content_set_holes(handle, rects, count);
  return count == 0 && shim_views_is_handle(handle);
}
