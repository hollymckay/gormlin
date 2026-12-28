//go:build windows || darwin || linux

#include "shim_internal.h"
#include "shim_views_private.h"
#if defined(__APPLE__)
#include "shim_presentation_mac.h"
#endif
#include "include/capi/views/cef_fill_layout_capi.h"

cef_window_t* g_window;
int g_shell_handle;
static int g_x, g_y, g_width, g_height, g_center_default;
static uint64_t shell_window_token;
static cef_window_delegate_t* shell_window_delegate; /* retained native obligation */
static void (CEF_CALLBACK *platform_created)(cef_window_delegate_t*,cef_window_t*);

/* Engine callbacks transfer one reference per ref-counted argument, not self.
 * Consume it on every exit, independently of retained owner/stack refs. */
/* CEF can wrap one native View in different C structs. Normalize the
 * constructor result to our callback-owned wrapper before pointer fencing. */
static cef_window_t* retain_created_window(cef_window_t* returned,
    cef_window_delegate_t* delegate, uint64_t token, const char** failure) {
  cef_window_t* owned = g_window;
  *failure = "shell_window_destroyed_during_create";
  if (!owned || !token || token != shell_window_token ||
      delegate != shell_window_delegate) return NULL;
  owned->base.base.base.add_ref(&owned->base.base.base); /* setup stack */
  int same = owned == returned;
  *failure = "shell_window_identity_unavailable";
  if (!same && owned->base.base.is_same) {
    /* IsSame's `that` is an owned transfer ref consumed by CEF Unwrap. */
    returned->base.base.base.add_ref(&returned->base.base.base);
    same = owned->base.base.is_same(&owned->base.base, &returned->base.base);
    *failure = "shell_window_identity_mismatch";
  }
  if (g_window != owned || shell_window_token != token ||
      shell_window_delegate != delegate) {
    same = 0;
    *failure = "shell_window_destroyed_during_create";
  }
  if (!same) {
    owned->base.base.base.release(&owned->base.base.base);
    return NULL;
  }
  return owned;
}

static cef_rect_t CEF_CALLBACK initial_bounds(cef_window_delegate_t* self,
                                               cef_window_t* window) {
  cef_rect_t r = {g_x, g_y, g_width, g_height};
  (void)self; (void)window;
  shim_views_clamp_initial_bounds(&r, g_center_default);
  if (window) window->base.base.base.release(&window->base.base.base);
  return r;
}

static cef_runtime_style_t CEF_CALLBACK window_runtime_style(
    cef_window_delegate_t* self) {
  (void)self;
  return CEF_RUNTIME_STYLE_ALLOY;
}

static int CEF_CALLBACK frameless(cef_window_delegate_t* self,
                                   cef_window_t* window) {
  (void)self; (void)window;
  if (window) window->base.base.base.release(&window->base.base.base);
#if defined(__APPLE__)
  return 0; /* AppKit owns the native titlebar and window controls. */
#else
  return 1;
#endif
}
static int CEF_CALLBACK can_resize(cef_window_delegate_t* self,
                                    cef_window_t* window) {
  (void)self; (void)window;
  if (window) window->base.base.base.release(&window->base.base.base);
  return 1;
}
static int CEF_CALLBACK can_maximize(cef_window_delegate_t* self, cef_window_t* window) {
  (void)self; (void)window;
  if (window) window->base.base.base.release(&window->base.base.base);
  return 1;
}
static int CEF_CALLBACK can_minimize(cef_window_delegate_t* self, cef_window_t* window) {
  (void)self; (void)window;
  if (window) window->base.base.base.release(&window->base.base.base);
  return 1;
}

static int CEF_CALLBACK can_close(cef_window_delegate_t* self, cef_window_t* window) {
  (void)window;
  self->base.base.base.add_ref(&self->base.base.base);
  int result = shim_views_can_close();
  if (window) window->base.base.base.release(&window->base.base.base);
  self->base.base.base.release(&self->base.base.base);
  return result;
}

static void CEF_CALLBACK window_created(cef_window_delegate_t* self, cef_window_t* window) {
  self->base.base.base.add_ref(&self->base.base.base);
  window->base.base.base.add_ref(&window->base.base.base); /* callback stack */
  uint64_t token = shell_window_token;
  if (token && self == shell_window_delegate && !g_window) {
    window->base.base.base.add_ref(&window->base.base.base); /* global owner */
    g_window = window;
    shim_lifecycle_window_bind(token,(uintptr_t)window->get_window_handle(window));
    /* The platform hook borrows this callback's window, not a second transfer. */
    if (g_window == window && shell_window_token == token &&
        shell_window_delegate == self && platform_created) platform_created(self,window);
  }
  window->base.base.base.release(&window->base.base.base);
  window->base.base.base.release(&window->base.base.base); /* incoming CEF transfer */
  self->base.base.base.release(&self->base.base.base);
}

static void CEF_CALLBACK window_bounds_changed(
    cef_window_delegate_t* self, cef_window_t* window,
    const cef_rect_t* new_bounds) {
  (void)self;
#if defined(_WIN32)
  extern void goCefModalBounds(int, int, int, int);
  if (new_bounds != NULL) goCefModalBounds(new_bounds->x, new_bounds->y,
      new_bounds->width, new_bounds->height);
#endif
  if (window != NULL && new_bounds != NULL) {
    goCefWindowBoundsChanged(new_bounds->x, new_bounds->y,
        new_bounds->width, new_bounds->height, window->is_maximized(window),
        window->is_minimized(window));
  }
  /* FillLayout resizes the shell; content overlays retain their explicit DIP
   * bounds until the shell's next stage.rect event. */
  if (window != NULL) window->base.layout(&window->base);
  if (window) window->base.base.base.release(&window->base.base.base);
}

static void CEF_CALLBACK window_destroyed(cef_window_delegate_t* self,
                                           cef_window_t* window) {
  self->base.base.base.add_ref(&self->base.base.base);
  /* This application-owned delegate has one window/token. CEF returns its
   * original C struct as self, unlike the freshly wrapped window argument.
   * Do not query a destroyed View to establish identity. */
  if (self != shell_window_delegate || !shell_window_token) {
    if (window) window->base.base.base.release(&window->base.base.base);
    self->base.base.base.release(&self->base.base.base);
    return;
  }
  cef_window_t* owned = g_window;
  cef_window_delegate_t* retained = shell_window_delegate;
  uint64_t token = shell_window_token;
  g_window = NULL;
  shell_window_delegate = NULL;
  shell_window_token = 0;
  shim_lifecycle_window_retire(token);
#if defined(__APPLE__)
  shim_mac_live_resize_window_destroyed();
#endif
  if (owned != NULL) {
    goCefWindowDestroyed();
    owned->base.base.base.release(&owned->base.base.base);
  }
  if (retained) retained->base.base.base.release(&retained->base.base.base);
  if (window) window->base.base.base.release(&window->base.base.base);
  self->base.base.base.release(&self->base.base.base);
  (void)window;
}

int shim_create_shell_window(int x, int y, int width, int height, int center_default,
                             const unsigned short* title, int title_len,
                             const unsigned short* url, int url_len,
                             const unsigned char* icon, int icon_len) {
  cef_window_delegate_t* delegate;
  cef_window_t* window;
  cef_fill_layout_t* layout;
  int handle;
  cef_string_t native_title = {0};
  shim_creation_begin();
  if (g_window != NULL || shell_window_token || width <= 0 || height <= 0 ||
      p_cef_window_create_top_level == NULL)
    return shim_creation_fail("shell_window_invalid_setup");
#if defined(__APPLE__)
  shim_mac_views_reset_close();
#endif
    /* Register before the top-level exists. */
#if defined(_WIN32)
  if (!shim_taskbar_register())
    return shim_creation_fail("shell_taskbar_registration_failed");
#elif defined(__APPLE__)
  (void)icon; (void)icon_len; /* the bundle's own */
#endif
  g_x = x; g_y = y; g_width = width; g_height = height;
  g_center_default = center_default;
  delegate = (cef_window_delegate_t*)shim_rc_new(sizeof(*delegate));
  if (delegate == NULL)
    return shim_creation_fail("shell_window_delegate_allocation_failed");
  delegate->get_initial_bounds = initial_bounds;
  delegate->get_window_runtime_style = window_runtime_style;
  delegate->is_frameless = frameless;
  delegate->base.base.get_minimum_size = shim_views_minimum_size;
#if defined(__APPLE__)
  shim_mac_views_install_window_callbacks(delegate);
#endif
  platform_created = delegate->on_window_created;
  delegate->on_window_created = window_created;
  delegate->can_resize = can_resize;
  delegate->can_maximize = can_maximize;
  delegate->can_minimize = can_minimize;
  delegate->can_close = can_close;
  delegate->on_window_activation_changed = shim_views_window_activation_changed;
  delegate->on_window_bounds_changed = window_bounds_changed;
  delegate->on_window_destroyed = window_destroyed;
  delegate->on_key_event = shim_focus_trace_window_key_fallback;
  shell_window_token=shim_lifecycle_window_reserve(SHIM_WINDOW_SHELL);
  if(!shell_window_token){delegate->base.base.base.release(&delegate->base.base.base);return shim_creation_fail("shell_window_reservation_failed");}
  shell_window_delegate = delegate;
  uint64_t token = shell_window_token;
  delegate->base.base.base.add_ref(&delegate->base.base.base); /* retained owner */
  delegate->base.base.base.add_ref(&delegate->base.base.base); /* CEF consumes call ref */
  window = p_cef_window_create_top_level(delegate);
  if (window == NULL) {
    if (shell_window_token == token) shim_lifecycle_window_destroy_failed(token);
    delegate->base.base.base.release(&delegate->base.base.base); /* builder ref */
    return shim_creation_fail("shell_window_create_failed");
  }
  cef_window_t* returned = window;
  const char* failure;
  window = retain_created_window(returned, delegate, token, &failure);
  returned->base.base.base.release(&returned->base.base.base);
  delegate->base.base.base.release(&delegate->base.base.base); /* builder ref */
  /* The normalized setup ref survives reentrant destruction. Never republish
   * a window destroyed inside its constructor or target a successor token. */
  if (!window) {
    return shim_creation_fail(failure);
  }
#define REQUIRE_WINDOW() do { if (g_window != window || shell_window_token != token) goto retired; } while (0)
  REQUIRE_WINDOW();
  shim_set_str(&native_title, title, title_len);
  window->set_title(window, &native_title);
  REQUIRE_WINDOW();
#if !defined(__APPLE__)
  if (icon_len <= 0 || !shim_views_apply_icons(window, icon, icon_len)) {
    if (g_window == window && shell_window_token == token) window->close(window);
    window->base.base.base.release(&window->base.base.base);
    return shim_creation_fail("shell_window_icon_setup_failed");
  }
#endif
  REQUIRE_WINDOW();
  layout = window->base.set_to_fill_layout(&window->base);
  if (layout == NULL) {
    if (g_window == window && shell_window_token == token) window->close(window);
    window->base.base.base.release(&window->base.base.base);
    return shim_creation_fail("shell_window_fill_layout_failed");
  }
  layout->base.base.release(&layout->base.base);
  REQUIRE_WINDOW();
#if defined(_WIN32)
  if (!shim_taskbar_watch()) {
    if (g_window == window && shell_window_token == token) window->close(window);
    window->base.base.base.release(&window->base.base.base);
    return shim_creation_fail("shell_taskbar_watch_failed");
  }
#endif
  handle = shim_views_create_view(SHIM_CONTEXT_SHELL, 0, 0, width, height, url, url_len);
  if (handle == 0) {
    if (g_window == window && shell_window_token == token) window->close(window);
    window->base.base.base.release(&window->base.base.base);
    const char* cause = shim_creation_error();
    return shim_creation_fail(cause);
  }
  REQUIRE_WINDOW();
  g_shell_handle = handle;
  /* Initial bounds already preserve restoration or center the fitted default. */
  window->show(window);
  REQUIRE_WINDOW();
  /* Activate for physical keyboard input on launch. */
  window->activate(window);
  REQUIRE_WINDOW();
  window->base.base.base.release(&window->base.base.base);
  return handle;
retired:
  window->base.base.base.release(&window->base.base.base);
  return shim_creation_fail("shell_window_retired_during_setup");
#undef REQUIRE_WINDOW
}
int shim_create_content_view(int x, int y, int w, int h,
                              const unsigned short* url, int url_len) {
#if defined(__APPLE__)
  return shim_mac_content_create(x, y, w, h, url, url_len, SHIM_CONTEXT_CONTENT);
#else
  return shim_views_create_view(SHIM_CONTEXT_CONTENT, x, y, w, h, url, url_len);
#endif
}
