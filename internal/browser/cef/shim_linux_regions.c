//go:build linux

#include "shim_linux_private.h"
#include <limits.h>

static Display* display(void) {
  return p_cef_get_xdisplay ? p_cef_get_xdisplay() : NULL;
}

static int rect_region(Region region, int x, int y, int width, int height) {
  if (x < SHRT_MIN || y < SHRT_MIN || x > SHRT_MAX || y > SHRT_MAX ||
      width <= 0 || height <= 0 || width > USHRT_MAX || height > USHRT_MAX)
    return 0;
  XRectangle rect = {(short)x, (short)y, (unsigned short)width,
                     (unsigned short)height};
  XUnionRectWithRegion(&rect, region, region);
  return 1;
}

int shim_linux_occlusion_region(Region hole, const shim_occlusion_rect_t* item,
                               int width, int height) {
  if (item->width <= 0 || item->height <= 0) return 1;
  long long raw_right = (long long)item->x + item->width;
  long long raw_bottom = (long long)item->y + item->height;
  int left = item->x < 0 ? 0 : item->x;
  int top = item->y < 0 ? 0 : item->y;
  int right = raw_right > width ? width : (int)raw_right;
  int bottom = raw_bottom > height ? height : (int)raw_bottom;
  if (left >= right || top >= bottom)
    return 1;
  int radius = item->radius;
  if (radius < 0) radius = 0;
  if (radius > item->width / 2) radius = item->width / 2;
  if (radius > item->height / 2) radius = item->height / 2;
  for (int y = top; y < bottom; ++y) {
    long long row = (long long)y - item->y;
    int inset = 0;
    if (radius && row < radius) {
      int dy = radius - row - 1;
      int low = 0, high = radius;
      while (low < high) {
        int mid = low + (high - low + 1) / 2;
        if ((long long)(mid + 1) * (mid + 1) + (long long)dy * dy <=
            (long long)radius * radius) low = mid;
        else high = mid - 1;
      }
      int dx = low;
      inset = radius - dx;
    } else if (radius && row >= item->height - radius) {
      int dy = row - (item->height - radius);
      int low = 0, high = radius;
      while (low < high) {
        int mid = low + (high - low + 1) / 2;
        if ((long long)(mid + 1) * (mid + 1) + (long long)dy * dy <=
            (long long)radius * radius) low = mid;
        else high = mid - 1;
      }
      int dx = low;
      inset = radius - dx;
    }
    long long run_left_ll = (long long)item->x + inset;
    long long run_right_ll = raw_right - inset;
    int run_left = run_left_ll < INT_MIN ? INT_MIN :
        run_left_ll > INT_MAX ? INT_MAX : (int)run_left_ll;
    int run_right = run_right_ll < INT_MIN ? INT_MIN :
        run_right_ll > INT_MAX ? INT_MAX : (int)run_right_ll;
    if (run_left < left) run_left = left;
    if (run_right > right) run_right = right;
    if (run_left < run_right && !rect_region(hole, run_left, y, run_right-run_left, 1))
      return 0;
  }
  return 1;
}

int shim_linux_apply_region(shim_linux_native_t* state) {
  Display* dpy = display();
  if (!dpy || !state || !state->browser || state->width <= 0 || state->height <= 0)
    return 0;
  Region visible = XCreateRegion();
  if (!visible) return 0;
  int ok = rect_region(visible, 0, 0, state->width, state->height);
  for (int i = 0; ok && i < state->occlusion_count; ++i) {
    Region hole = XCreateRegion();
    if (!hole) { ok = 0; break; }
    ok = shim_linux_occlusion_region(hole, &state->occlusions[i],
                                     state->width, state->height);
    if (ok) XSubtractRegion(visible, hole, visible);
    XDestroyRegion(hole);
  }
  if (ok) {
    XShapeCombineRegion(dpy, state->browser, ShapeBounding, 0, 0, visible, ShapeSet);
    Region none = state->input_off ? XCreateRegion() : NULL;
    XShapeCombineRegion(dpy, state->browser, ShapeInput, 0, 0, none ? none : visible, ShapeSet);
    if (none) XDestroyRegion(none);
    if (state->cursor) {
      Region empty = XCreateRegion();
      XShapeCombineRegion(dpy, state->cursor, ShapeInput, 0, 0, empty, ShapeSet);
      XDestroyRegion(empty);
    }
  }
  XDestroyRegion(visible);
  if (ok) XSync(dpy, False);
  return ok;
}
