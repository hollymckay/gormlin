//go:build linux

#include "shim_linux_private.h"
#include "shim_linux_lifecycle_windows.h"
#include <limits.h>

shim_linux_native_t* shim_linux_native(int handle) {
  shim_slot_t* slot = shim_slot_get(handle);
  shim_linux_native_t* state = slot && !slot->retiring ? (shim_linux_native_t*)slot->owner_state : NULL;
  if (state && !state->browser && slot->popup_opener) shim_linux_popup_attach(slot, state);
  return state;
}

static int parent_is_shell(Display* display, Window parent) {
  XWindowAttributes attributes;
  return display && parent &&
      parent == (Window)(uintptr_t)shim_views_window_handle() &&
      XGetWindowAttributes(display, parent, &attributes) != 0;
}

int shim_linux_create_content(int x, int y, int w, int h,
                              const unsigned short* url, int url_len, int kind) {
  Display* display = p_cef_get_xdisplay ? p_cef_get_xdisplay() : NULL;
  Window parent = (Window)(uintptr_t)shim_views_window_handle();
  cef_request_context_t* context =
      shim_kind_is_page(kind) ? shim_context_for_kind(kind) : NULL;
  cef_window_info_t window_info;
  cef_browser_settings_t browser_settings;
  cef_string_t target;
  cef_client_t* client;
  cef_dictionary_value_t* extra;
  cef_browser_t* browser;
  shim_slot_t* slot;
  shim_lifecycle_browser_t* entry;
  uint64_t profile = kind == SHIM_CONTEXT_SECURE
      ? shim_lifecycle_secure_generation() : 0;
  uint64_t window_token;
  int handle;
  shim_creation_begin();
  int shape_event = 0, shape_error = 0, shape_major = 0, shape_minor = 0;
  if (!display || !XShapeQueryExtension(display, &shape_event, &shape_error) ||
      !XShapeQueryVersion(display, &shape_major, &shape_minor) ||
      shape_major < 1 || (shape_major == 1 && shape_minor < 1))
    return shim_creation_fail("x11_shape_input_unavailable");
  if (!parent_is_shell(display, parent) || context == NULL ||
      x < SHRT_MIN || y < SHRT_MIN || x > SHRT_MAX || y > SHRT_MAX ||
      w <= 0 || h <= 0 || w > USHRT_MAX || h > USHRT_MAX ||
      !p_cef_browser_host_create_browser_sync)
    return shim_creation_fail("linux_content_child_parent_unavailable");
  handle = shim_table_alloc();
  if (handle == 0) return 0;
  slot = shim_slot_get(handle);
  slot->context_kind = kind;
  entry = shim_lifecycle_reserve(handle, kind, profile, 0, -1);
  if (!entry) {
    shim_table_free(handle);
    return shim_creation_fail("lifecycle_reservation_failed");
  }
  slot->owner_state = calloc(1, sizeof(shim_linux_native_t));
  if (!slot->owner_state) {
    shim_lifecycle_envelope_released(entry);
    shim_table_free(handle);
    return shim_creation_fail("linux_content_native_state_allocation_failed");
  }
  shim_linux_native_t* state = (shim_linux_native_t*)slot->owner_state;
  state->handle = handle;
  state->x = x; state->y = y; state->width = w; state->height = h;
  state->visible = 0; state->geometry_revision = 1;
  shim_client_init();
  /* A secure page gets no WebMCP polyfill: nothing in it reaches Gormlin. */
  extra = shim_kind_is_host_readable(kind) ? shim_webmcp_extra_or_fail(WEBMCP_KIND_PAGE, handle) : NULL;
  if (extra == NULL && kind != SHIM_CONTEXT_SECURE) {
    shim_lifecycle_envelope_released(entry);
    shim_table_free(handle);
    return 0;
  }
  memset(&window_info, 0, sizeof(window_info));
  window_info.size = sizeof(window_info);
  window_info.parent_window = (cef_window_handle_t)parent;
  window_info.bounds.x = x; window_info.bounds.y = y;
  window_info.bounds.width = w; window_info.bounds.height = h;
  memset(&browser_settings, 0, sizeof(browser_settings));
  browser_settings.size = sizeof(browser_settings);
  shim_page_no_zoom_bubble(&browser_settings);
  shim_set_str(&target, url, url_len);
  client = shim_lifecycle_client(shim_client(), entry);
  if (!client) {
    shim_lifecycle_envelope_released(entry);
    shim_table_free(handle);
    return shim_creation_fail("lifecycle_client_allocation_failed");
  }
  window_token = shim_lifecycle_window_reserve(SHIM_WINDOW_PAGE);
  if (!window_token) {
    shim_lifecycle_envelope_released(entry);
    shim_table_free(handle);
    return shim_creation_fail("lifecycle_window_reservation_failed");
  }
  shim_lifecycle_window_profile(window_token, profile);
  context->base.base.add_ref(&context->base.base);
  int previous_pending = g_pending_handle;
  g_pending_handle = handle;
  browser = p_cef_browser_host_create_browser_sync(
      &window_info, client, &target, &browser_settings, extra, context);
  g_pending_handle = previous_pending;
  if (!browser) {
    /* A failed synchronous create returned no browser and made no child XID. */
    shim_lifecycle_window_retire(window_token);
    shim_table_free(handle);
    return shim_creation_fail("cef_windowed_content_child_create_failed");
  }
  cef_browser_host_t* native_host = browser->get_host(browser);
  Window browser_window = native_host ? (Window)native_host->get_window_handle(native_host) : 0;
  if (native_host) native_host->base.release(&native_host->base);
  if (browser_window) {
    shim_lifecycle_window_bind(window_token, (uintptr_t)browser_window);
    if (!shim_linux_lifecycle_windows_watch(display, browser_window, window_token))
      shim_lifecycle_window_destroy_failed(window_token);
  } else shim_lifecycle_window_destroy_failed(window_token);
  slot = shim_slot_get(handle);
  if (!slot || slot->retiring) {
    browser->base.release(&browser->base);
    return shim_creation_fail("linux_content_child_retired_during_create");
  }
  if (!slot->browser) {
    slot->browser = browser;
    slot->browser_id = browser->get_identifier(browser);
  } else {
    browser->base.release(&browser->base);
  }
  browser = slot->browser;
  state->browser = browser_window;
  if (!state->browser) {
    cef_browser_host_t* closing = browser->get_host(browser);
    if (closing) { closing->close_browser(closing, 1); closing->base.release(&closing->base); }
    return shim_creation_fail("cef_content_child_xid_unavailable");
  }
  Window actual_parent = 0;
  Window root = 0;
  Window* children = NULL;
  unsigned int child_count = 0;
  int direct_child = XQueryTree(display, state->browser, &root, &actual_parent,
                                 &children, &child_count) != 0 && actual_parent == parent;
  if (children) XFree(children);
  if (!direct_child) {
    cef_browser_host_t* closing = browser->get_host(browser);
    if (closing) { closing->close_browser(closing, 1); closing->base.release(&closing->base); }
    return shim_creation_fail("cef_content_child_parent_readback_mismatch");
  }
  XUnmapWindow(display, state->browser);
  XMoveResizeWindow(display, state->browser, shim_linux_browser_x(state), y,
                    (unsigned int)w, (unsigned int)h);
  if (!shim_linux_apply_region(state)) {
    cef_browser_host_t* closing = browser->get_host(browser);
    if (closing) { closing->close_browser(closing, 1); closing->base.release(&closing->base); }
    return shim_creation_fail("cef_content_child_region_setup_failed");
  }
  XSync(display, False);
  return handle;
}
