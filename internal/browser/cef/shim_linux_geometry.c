//go:build linux

#include "shim_linux_private.h"
#include "shim_hidden_capture.h"
#include <limits.h>
#include <X11/keysym.h>

static Display* display(void) {
  return p_cef_get_xdisplay ? p_cef_get_xdisplay() : NULL;
}

unsigned int shim_linux_return_keycode(void) {
  Display* dpy = display();
  return dpy ? (unsigned int)XKeysymToKeycode(dpy, XK_Return) : 0;
}

int shim_linux_set_bounds(int handle, int x, int y, int w, int h) {
  shim_linux_native_t* state = shim_linux_native(handle);
  Display* dpy = display();
  if (!state || !dpy || !state->browser || x < SHRT_MIN || y < SHRT_MIN ||
      x > SHRT_MAX || y > SHRT_MAX || w <= 0 || h <= 0 ||
      w > USHRT_MAX || h > USHRT_MAX) return 0;
  if (shim_hidden_capture_end(handle) == SHIM_HIDDEN_CAPTURE_RETURN_FAILED) return 0;
  int old_x = state->x, old_y = state->y;
  int old_width = state->width, old_height = state->height;
  state->x = x; state->y = y; state->width = w; state->height = h;
  XMoveResizeWindow(dpy, state->browser, shim_linux_browser_x(state), y,
                    (unsigned int)w, (unsigned int)h);
  XRaiseWindow(dpy, state->browser);
  if (state->input_gate)
    XMoveResizeWindow(dpy, state->input_gate, x, y, (unsigned int)w, (unsigned int)h);
  if (state->cursor)
    if (!shim_linux_cursor_move(dpy, state, state->target_x, state->target_y)) {
      state->x = old_x; state->y = old_y;
      state->width = old_width; state->height = old_height;
      XMoveResizeWindow(dpy, state->browser, shim_linux_browser_x(state), old_y,
                        (unsigned int)old_width, (unsigned int)old_height);
      if (state->input_gate)
        XMoveResizeWindow(dpy, state->input_gate, old_x, old_y,
                          (unsigned int)old_width, (unsigned int)old_height);
      (void)shim_linux_apply_region(state);
      if (state->active && state->input_gate) XRaiseWindow(dpy, state->input_gate);
      if (state->active && state->cursor) XRaiseWindow(dpy, state->cursor);
      XSync(dpy, False);
      return 0;
    }
  if (!shim_linux_apply_region(state)) return 0;
  if (state->active && state->input_gate) XRaiseWindow(dpy, state->input_gate);
  if (state->active && state->cursor) XRaiseWindow(dpy, state->cursor);
  ++state->geometry_revision;
  XSync(dpy, False);
  if (state->active && !shim_linux_owner_ready(handle)) return 0;
  return 1;
}

static void hide_content(Display* dpy, shim_linux_native_t* state) {
  if (state->cursor) XUnmapWindow(dpy, state->cursor);
  if (state->input_gate) XUnmapWindow(dpy, state->input_gate);
  XUnmapWindow(dpy, state->browser);
  state->visible = 0;
  XMoveWindow(dpy, state->browser, shim_linux_browser_x(state), state->y);
}

int shim_linux_show(int handle, int show) {
  shim_linux_native_t* state = shim_linux_native(handle);
  Display* dpy = display();
  if (!state || !dpy || !state->browser) return 0;
  if (shim_hidden_capture_end(handle) == SHIM_HIDDEN_CAPTURE_RETURN_FAILED) return 0;
  if (show) {
    if (!shim_linux_apply_region(state)) return 0;
    if (!state->visible) XMoveWindow(dpy, state->browser, state->x, state->y);
    state->visible = 1;
    XMapRaised(dpy, state->browser);
    if (state->active && state->input_gate) XMapRaised(dpy, state->input_gate);
    if (state->active && state->cursor) XMapRaised(dpy, state->cursor);
  } else {
    hide_content(dpy, state);
  }
  ++state->geometry_revision;
  XSync(dpy, False);
  if (show && state->active && !shim_linux_owner_ready(handle)) {
    hide_content(dpy, state);
    ++state->geometry_revision;
    XSync(dpy, False);
    return 0;
  }
  return 1;
}

int shim_linux_set_occlusions(int handle, const shim_occlusion_rect_t* rects,
                              int count) {
  shim_linux_native_t* state = shim_linux_native(handle);
  if (!state || count < 0 || count > 32 || (count && !rects)) return 0;
  if (shim_hidden_capture_end(handle) == SHIM_HIDDEN_CAPTURE_RETURN_FAILED) return 0;
  shim_occlusion_rect_t* copy = NULL;
  if (count) {
    copy = malloc((size_t)count * sizeof(*copy));
    if (!copy) return 0;
    memcpy(copy, rects, (size_t)count * sizeof(*copy));
  }
  shim_occlusion_rect_t* previous = state->occlusions;
  int previous_count = state->occlusion_count;
  state->occlusions = copy; state->occlusion_count = count;
  if (!shim_linux_apply_region(state)) {
    state->occlusions = previous; state->occlusion_count = previous_count;
    free(copy);
    return 0;
  }
  if (state->active && !shim_linux_cursor_move(display(), state,
      state->target_x, state->target_y)) {
    state->occlusions = previous; state->occlusion_count = previous_count;
    free(copy);
    (void)shim_linux_apply_region(state);
    (void)shim_linux_cursor_move(display(), state, state->target_x, state->target_y);
    return 0;
  }
  free(previous);
  ++state->geometry_revision;
  return !state->active || shim_linux_owner_ready(handle);
}

static Window sibling_before(Display* dpy, Window parent, Window target) {
  Window root = 0, actual_parent = 0, *children = NULL, previous = 0;
  unsigned int count = 0;
  if (!XQueryTree(dpy, parent, &root, &actual_parent, &children, &count)) return 0;
  for (unsigned int i = 0; i < count && children[i] != target; ++i) previous = children[i];
  if (children) XFree(children);
  return previous;
}

int shim_linux_readback(int handle, shim_window_readback_t* out) {
  shim_linux_native_t* state = shim_linux_native(handle);
  Display* dpy = display();
  if (!out || !state || !dpy || !state->browser) return 0;
  XWindowAttributes attributes;
  Window root = 0, parent = 0, *children = NULL;
  unsigned int count = 0;
  if (!XGetWindowAttributes(dpy, state->browser, &attributes) ||
      !XQueryTree(dpy, state->browser, &root, &parent, &children, &count)) {
    if (children) XFree(children);
    return 0;
  }
  if (children) XFree(children);
  memset(out, 0, sizeof(*out));
  int x = 0, y = 0; Window child = 0;
  if (!XTranslateCoordinates(dpy, state->browser, parent, 0, 0, &x, &y, &child)) return 0;
  out->hwnd = (unsigned long long)state->browser;
  out->parent = (unsigned long long)parent;
  out->native_child = (unsigned long long)state->browser;
  out->geometry_revision = state->geometry_revision;
  out->input_gate = (unsigned long long)state->input_gate;
  out->cursor = (unsigned long long)state->cursor;
  out->x = x; out->y = y; out->width = attributes.width; out->height = attributes.height;
  out->visible = attributes.map_state == IsViewable && !shim_hidden_capture_active(handle);
  Bool bounding = False, clip = False;
  int bx, by, cx, cy; unsigned int bw, bh, cw, ch;
  if (XShapeQueryExtents(dpy, state->browser, &bounding, &bx, &by, &bw, &bh,
                         &clip, &cx, &cy, &cw, &ch))
    out->region_type = bounding ? 1 : 0;
  out->prev = sibling_before(dpy, parent, state->browser);
  return parent != 0 && attributes.width > 0 && attributes.height > 0;
}

int shim_linux_owner_readback(int handle, shim_owner_readback_t* out) {
  shim_linux_native_t* state = shim_linux_native(handle);
  Display* dpy = display();
  if (!out || !state || !dpy || !state->browser) return 0;
  XWindowAttributes browser, cursor, gate;
  if (!XGetWindowAttributes(dpy, state->browser, &browser) ||
      !state->cursor || !state->input_gate ||
      !XGetWindowAttributes(dpy, state->cursor, &cursor) ||
      !XGetWindowAttributes(dpy, state->input_gate, &gate)) return 0;
  int input_order = 0, input_count = -1;
  XRectangle* input = XShapeGetRectangles(dpy, state->browser,
      ShapeInput, &input_count, &input_order);
  if (input) XFree(input);
  if (input_count < 0) return 0;
  Window cursor_root = 0, parent = 0, *children = NULL;
  unsigned int child_count = 0;
  if (!XQueryTree(dpy, state->cursor, &cursor_root, &parent,
                  &children, &child_count)) {
    if (children) XFree(children);
    return 0;
  }
  if (children) XFree(children);
  if (!parent) return 0;
  if (parent != (Window)(uintptr_t)shim_views_window_handle()) return 0;
  Window gate_root = 0, gate_parent = 0;
  children = NULL; child_count = 0;
  if (!XQueryTree(dpy, state->input_gate, &gate_root, &gate_parent,
                  &children, &child_count)) {
    if (children) XFree(children);
    return 0;
  }
  if (children) XFree(children);
  if (gate_parent != parent) return 0;
  memset(out, 0, sizeof(*out));
  out->browser = (unsigned long long)state->browser;
  out->overlay = (unsigned long long)state->cursor;
  out->input_gate = (unsigned long long)state->input_gate;
  out->parent = (unsigned long long)parent;
  out->browser_visible = browser.map_state == IsViewable;
  out->browser_enabled = input_count != 0;
  out->overlay_visible = cursor.map_state == IsViewable;
  int x = 0, y = 0; Window child = 0;
  if (!XTranslateCoordinates(dpy, state->cursor, parent, 0, 0,
                             &x, &y, &child)) return 0;
  out->x = x; out->y = y;
  out->width = cursor.width; out->height = cursor.height;
  out->target_x = x + state->cursor_anchor_x;
  out->target_y = y + state->cursor_anchor_y;
  Window focus = 0; int revert = 0;
  XGetInputFocus(dpy, &focus, &revert);
  out->active = input_count == 0 &&
      (state->visible ? gate.map_state == IsViewable : gate.map_state != IsViewable) &&
      (state->visible ? cursor.map_state == IsViewable : cursor.map_state != IsViewable) &&
      !shim_linux_focus_is_under(dpy, focus, state->browser) &&
      shim_linux_owner_stack_ready(dpy, parent, state->browser,
                                   state->input_gate, state->cursor);
  out->native_revision = state->geometry_revision;
  out->browser_prev = (unsigned long long)sibling_before(dpy, parent, state->browser);
  out->overlay_prev = (unsigned long long)sibling_before(dpy, parent, state->cursor);
  Bool bounding = False, clip = False;
  int bx = 0, by = 0, cx = 0, cy = 0;
  unsigned int bw = 0, bh = 0, cw = 0, ch = 0;
  if (XShapeQueryExtents(dpy, state->cursor, &bounding, &bx, &by, &bw, &bh,
                         &clip, &cx, &cy, &cw, &ch) && bounding) {
    out->region_type = 1; out->region_left = bx; out->region_top = by;
    out->region_right = bx + (int)bw; out->region_bottom = by + (int)bh;
  }
  (void)gate;
  return 1;
}

int shim_linux_capture_target(int handle, shim_capture_target_t* out) {
  shim_linux_native_t* state = shim_linux_native(handle);
  shim_slot_t* slot = shim_slot_get(handle);
  if (!out || !state || !slot || slot->retiring || !slot->browser ||
      !state->browser || state->width <= 0 || state->height <= 0 ||
      !shim_kind_is_host_readable(slot->context_kind)) return 0;
  Display* dpy = display();
  XWindowAttributes attributes;
  Window root = 0, parent = 0, *children = NULL;
  unsigned int count = 0;
  if (!dpy || !XGetWindowAttributes(dpy, state->browser, &attributes) ||
      !XQueryTree(dpy, state->browser, &root, &parent, &children, &count)) {
    if (children) XFree(children);
    return 0;
  }
  if (children) XFree(children);
  if (parent != (Window)(uintptr_t)shim_views_window_handle() ||
      attributes.width != state->width || attributes.height != state->height)
    return 0;
  int actual_x = 0, actual_y = 0; Window child = 0;
  if (!XTranslateCoordinates(dpy, state->browser, parent, 0, 0,
                             &actual_x, &actual_y, &child) ||
      actual_x != shim_linux_browser_x(state) || actual_y != state->y) return 0;
  memset(out, 0, sizeof(*out));
  out->browser_id = slot->browser_id;
  out->view = (unsigned long long)state->browser;
  out->native_child = (unsigned long long)state->browser;
  out->geometry_revision = state->geometry_revision;
  out->x = state->x; out->y = state->y;
  out->width = state->width; out->height = state->height;
  return 1;
}
