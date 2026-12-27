//go:build linux

#include "shim_linux_private.h"
#include "shim_views_private.h"
#include "shim_hidden_capture.h"
#include <stdio.h>

static const char* owner_stage = "none";
static char owner_stage_detail[160];
extern const char* shim_linux_cursor_stage;
extern int shim_utf16_to_utf8(const unsigned short*, int, char*, int);

static Display* display(void) {
  return p_cef_get_xdisplay ? p_cef_get_xdisplay() : NULL;
}

const char* shim_linux_owner_error_stage(void) { return owner_stage; }
unsigned int shim_linux_owner_error_code(void) { return 0; }

const char* shim_owner_error_stage(void) { return owner_stage; }
unsigned int shim_owner_error_code(void) { return 0; }

int shim_linux_focus_is_under(Display* dpy, Window focus, Window ancestor) {
  if (!focus || focus == PointerRoot || focus == None) return 0;
  for (int depth = 0; focus && focus != ancestor && depth < 32; ++depth) {
    Window root = 0, parent = 0, *children = NULL;
    unsigned int count = 0;
    if (!XQueryTree(dpy, focus, &root, &parent, &children, &count)) return 0;
    if (children) XFree(children);
    focus = parent;
  }
  return focus == ancestor;
}

int shim_linux_owner_stack_ready(Display* dpy, Window parent,
                                 Window browser, Window gate, Window cursor) {
  Window root = 0, actual_parent = 0, *children = NULL;
  unsigned int count = 0, browser_at = UINT_MAX, gate_at = UINT_MAX;
  unsigned int cursor_at = UINT_MAX;
  if (!XQueryTree(dpy, parent, &root, &actual_parent, &children, &count)) {
    if (children) XFree(children);
    return 0;
  }
  for (unsigned int i = 0; i < count; ++i) {
    if (children[i] == browser) browser_at = i;
    if (children[i] == gate) gate_at = i;
    if (children[i] == cursor) cursor_at = i;
  }
  if (children) XFree(children);
  return browser_at < gate_at && gate_at < cursor_at &&
      cursor_at == count - 1;
}

static int create_input_gate(Display* dpy, Window parent, shim_linux_native_t* state) {
  XSetWindowAttributes attributes;
  memset(&attributes, 0, sizeof(attributes));
  attributes.event_mask = ButtonPressMask | ButtonReleaseMask | PointerMotionMask |
      EnterWindowMask | LeaveWindowMask | KeyPressMask | KeyReleaseMask;
  state->input_gate = XCreateWindow(dpy, parent, state->x, state->y,
      (unsigned int)state->width, (unsigned int)state->height, 0, 0,
      InputOnly, CopyFromParent, CWEventMask, &attributes);
  return state->input_gate != 0;
}

static void destroy_overlays(Display* dpy, shim_linux_native_t* state) {
  shim_linux_cursor_destroy(dpy, state);
  if (state->input_gate) XDestroyWindow(dpy, state->input_gate);
  state->input_gate = 0;
}

/* Keeps the condition shim_linux_owner_ready named. */
static void gate_readback_failed(void) {
  snprintf(owner_stage_detail, sizeof(owner_stage_detail),
           "native_owner_gate_readback_failed:%s", owner_stage);
  owner_stage = owner_stage_detail;
}

int shim_linux_owner_set(int handle, const unsigned short* label, int len) {
  shim_slot_t* slot = shim_slot_get(handle);
  shim_linux_native_t* state = shim_linux_native(handle);
  Display* dpy = display();
  owner_stage = "none";
  if (!slot || slot->retiring || !shim_kind_is_page(slot->context_kind) || !state ||
      !state->browser || !dpy || len < 0 || (len && !label)) {
    owner_stage = "linux_native_content_unavailable";
    return 1;
  }
  Window parent = (Window)(uintptr_t)shim_views_window_handle();
  if (!parent) { owner_stage = "cef_shell_xid_unavailable"; return 1; }
  if (len == 0) {
    state->active = 0;
    if (!shim_linux_apply_region(state)) { state->active = 1; owner_stage = "content_region_restore_failed"; return 2; }
    destroy_overlays(dpy, state);
    XSync(dpy, False);
    return 0;
  }
  unsigned short* copy = malloc((size_t)len * sizeof(*copy));
  if (!copy) { owner_stage = "input_owner_label_allocation_failed"; return 3; }
  memcpy(copy, label, (size_t)len * sizeof(*copy));
  unsigned short* old_label = state->label;
  int old_len = state->label_len;
  int was_active = state->active;
  state->label = copy; state->label_len = len;
  if (was_active && state->cursor) {
    Window old_cursor = state->cursor;
    Pixmap old_backing = state->cursor_backing;
    state->cursor = 0;
    state->cursor_backing = 0;
    if (!shim_linux_cursor_create(dpy, parent, state)) {
      shim_linux_cursor_destroy(dpy, state);
      state->cursor = old_cursor; state->cursor_backing = old_backing;
      state->label = old_label; state->label_len = old_len;
      free(copy); owner_stage = "native_owner_cursor_refresh_failed"; return 4;
    }
    if (!state->visible) XUnmapWindow(dpy, state->cursor);
    XDestroyWindow(dpy, old_cursor);
    if (old_backing) XFreePixmap(dpy, old_backing);
    free(old_label);
    return shim_linux_owner_ready(handle) ? 0 : (gate_readback_failed(), 6);
  }
  free(old_label);
  int gate_ok = create_input_gate(dpy, parent, state);
  if (!gate_ok || !shim_linux_cursor_create(dpy, parent, state)) {
    snprintf(owner_stage_detail, sizeof(owner_stage_detail), "native_owner_overlay_create_failed:%s content=%dx%d visible=%d",
             gate_ok ? shim_linux_cursor_stage : "input_gate_window", state->width, state->height, state->visible);
    destroy_overlays(dpy, state); owner_stage = owner_stage_detail; return 4;
  }
  state->active = 1;
  if (!shim_linux_apply_region(state)) {
    state->active = 0; destroy_overlays(dpy, state);
    owner_stage = "native_owner_shape_apply_failed"; return 5;
  }
  Region empty = XCreateRegion();
  XShapeCombineRegion(dpy, state->browser, ShapeInput, 0, 0, empty, ShapeSet);
  XDestroyRegion(empty);
  if (state->visible) {
    XMapRaised(dpy, state->input_gate);
    XRaiseWindow(dpy, state->cursor);
  } else {
    XUnmapWindow(dpy, state->input_gate);
    XUnmapWindow(dpy, state->cursor);
  }
  Window focus = 0; int revert = 0;
  XGetInputFocus(dpy, &focus, &revert);
  if (shim_linux_focus_is_under(dpy, focus, state->browser)) {
    XSetInputFocus(dpy, parent, RevertToParent, CurrentTime);
    shim_views_request_focus(g_shell_handle);
  }
  XSync(dpy, False);
  if (shim_linux_owner_ready(handle)) return 0;
  gate_readback_failed();
  state->active = 0;
  shim_linux_apply_region(state);
  destroy_overlays(dpy, state);
  XSync(dpy, False);
  return 6;
}

/* Names the condition that refused, for the error the caller reports. */
static int not_ready(const char* cause) { owner_stage = cause; return 0; }

int shim_linux_owner_ready(int handle) {
  Display* dpy = display();
  shim_linux_native_t* state = shim_linux_native(handle);
  if (!dpy || !state || !state->browser || !state->active ||
      !state->input_gate || !state->cursor) return not_ready("owner_overlay_missing");
  XWindowAttributes browser, gate, cursor;
  if (!XGetWindowAttributes(dpy, state->browser, &browser) ||
      !XGetWindowAttributes(dpy, state->input_gate, &gate) ||
      !XGetWindowAttributes(dpy, state->cursor, &cursor)) return not_ready("owner_window_unreadable");
  Window focus = 0; int revert = 0;
  XGetInputFocus(dpy, &focus, &revert);
  int page_focus = shim_linux_focus_is_under(dpy, focus, state->browser);
  if (!state->visible) {
    if ((browser.map_state == IsViewable && !shim_hidden_capture_active(handle)) || gate.map_state == IsViewable ||
        cursor.map_state == IsViewable) return not_ready("hidden_owner_window_mapped");
    if (page_focus) return not_ready("hidden_page_holds_x_focus");
    owner_stage = "none";
    return 1;
  }
  int ordering = 0, input_count = -1;
  XRectangle* input_rectangles = XShapeGetRectangles(dpy, state->browser,
      ShapeInput, &input_count, &ordering);
  if (input_rectangles) XFree(input_rectangles);
  if (browser.map_state != IsViewable) return not_ready("page_window_not_viewable");
  if (gate.map_state != IsViewable) return not_ready("input_gate_not_viewable");
  if (cursor.map_state != IsViewable) return not_ready("cursor_not_viewable");
  if (page_focus) return not_ready("page_holds_x_focus");
  if (input_count != 0) return not_ready("page_input_shape_not_empty");
  if (!shim_linux_owner_stack_ready(dpy, (Window)(uintptr_t)shim_views_window_handle(),
                                    state->browser, state->input_gate, state->cursor))
    return not_ready("owner_window_order_changed");
  owner_stage = "none";
  return 1;
}

void shim_linux_owner_target(int handle, int x, int y) {
  shim_linux_native_t* state = shim_linux_native(handle);
  Display* dpy = display();
  if (!state || !dpy || !state->active || !state->cursor) return;
  if (x < 0) x = 0; if (x >= state->width) x = state->width - 1;
  if (y < 0) y = 0; if (y >= state->height) y = state->height - 1;
  (void)shim_linux_cursor_move(dpy, state, x, y);
  XFlush(dpy);
}

int shim_linux_owner_active(int handle) {
  shim_linux_native_t* state = shim_linux_native(handle);
  return state && state->active;
}

void shim_linux_owner_forget(int handle) {
  shim_slot_t* slot = shim_slot_get(handle);
  if (!slot || !slot->owner_state) return;
  shim_linux_native_t* state = (shim_linux_native_t*)slot->owner_state;
  Display* dpy = display();
  if (dpy) {
    if (state->active) {
      state->active = 0;
      shim_linux_apply_region(state);
    }
    destroy_overlays(dpy, state);
    if (state->cursor_color_ready) {
      if (state->cursor_colormap)
        XFreeColors(dpy, state->cursor_colormap, &state->cursor_blue, 1, 0);
      state->cursor_color_ready = 0;
      state->cursor_colormap = 0;
    }
    XSync(dpy, False);
  }
  free(state->label); free(state->occlusions); free(state);
  slot->owner_state = NULL;
}
