//go:build linux

#include "shim_linux_private.h"
#include "shim_hidden_capture.h"
#include "shim_secure_capture.h"

/* A hidden page waits unmapped, left of the shell's edge (shim_linux_browser_x).
 * Mapped there it is clipped away whole by the shell, so nothing of it reaches
 * the screen or takes input, and Chromium draws it. Its pixels go to the
 * backing pixmap the capture holds for it (internal/browser/capture,
 * HoldHidden), which must be in place before the page is mapped. */
static int lent; /* the page's handle, 0 for none */

static Display* display(void) { return p_cef_get_xdisplay ? p_cef_get_xdisplay() : NULL; }

int shim_secure_capture_handle(int handle) {
  shim_slot_t* slot = shim_slot_get(handle);
  if (slot != NULL && slot->context_kind == SHIM_CONTEXT_SECURE) return 1;
  return handle > 0 && shim_profile_for_browser(shim_lifecycle_browser_key(handle)) != 0;
}

int shim_hidden_capture_begin(int handle, int probe, shim_hidden_capture_t* out) {
  shim_linux_native_t* state;
  Display* dpy = display();
  XWindowAttributes attributes;
  memset(out, 0, sizeof(*out));
  if (shim_secure_capture_handle(handle)) return SHIM_HIDDEN_CAPTURE_SECURE;
  if (lent != 0 && (probe == SHIM_HIDDEN_CAPTURE_PROBE ||
      shim_hidden_capture_end(0) == SHIM_HIDDEN_CAPTURE_RETURN_FAILED)) return SHIM_HIDDEN_CAPTURE_BUSY;
  state = shim_linux_native(handle);
  out->step = "page_window";
  if (dpy == NULL || state == NULL || !state->browser || state->width <= 0 || state->height <= 0 ||
      !shim_kind_is_host_readable(shim_slot_get(handle)->context_kind) ||
      !XGetWindowAttributes(dpy, state->browser, &attributes)) return SHIM_HIDDEN_CAPTURE_UNAVAILABLE;
  if (state->visible) return SHIM_HIDDEN_CAPTURE_NOT_HIDDEN;
  out->step = "page_left_of_shell";
  if (attributes.x + attributes.width > 0) return SHIM_HIDDEN_CAPTURE_UNAVAILABLE;
  if (probe) return SHIM_HIDDEN_CAPTURE_STARTED;
  out->page = (unsigned long long)state->browser;
  out->width = attributes.width;
  out->height = attributes.height;
  lent = handle;
  /* Holes cut for menus over the page would be missing from its pixels. */
  if (state->occlusion_count)
    XShapeCombineMask(dpy, state->browser, ShapeBounding, 0, 0, None, ShapeSet);
  XMapWindow(dpy, state->browser);
  XSync(dpy, False);
  return SHIM_HIDDEN_CAPTURE_STARTED;
}

int shim_hidden_capture_active(int handle) {
  return lent != 0 && (handle == 0 || handle == lent);
}

int shim_hidden_capture_end(int handle) {
  shim_linux_native_t* state;
  Display* dpy = display();
  XWindowAttributes attributes;
  if (!shim_hidden_capture_active(handle)) return SHIM_HIDDEN_CAPTURE_ALREADY_BACK;
  handle = lent;
  lent = 0;
  state = shim_linux_native(handle);
  if (state == NULL || dpy == NULL || !state->browser) return SHIM_HIDDEN_CAPTURE_ALREADY_BACK; /* closed */
  XUnmapWindow(dpy, state->browser);
  XSync(dpy, False);
  if (!XGetWindowAttributes(dpy, state->browser, &attributes)) return SHIM_HIDDEN_CAPTURE_ALREADY_BACK; /* closed */
  if (attributes.map_state != IsUnmapped) {
    lent = handle;
    goCefHiddenCaptureStuck(handle, "XUnmapWindow", 0);
    return SHIM_HIDDEN_CAPTURE_RETURN_FAILED;
  }
  if (state->occlusion_count) (void)shim_linux_apply_region(state);
  return SHIM_HIDDEN_CAPTURE_RETURNED;
}
