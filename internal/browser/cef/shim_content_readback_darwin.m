//go:build darwin

#import <AppKit/AppKit.h>
#include "shim_presentation_mac.h"
#include "shim_views_private.h"
#include "shim_hidden_capture.h"

int shim_window_readback(int handle, shim_window_readback_t* out) {
  if (!out || ![NSThread isMainThread]) return 0;
  memset(out, 0, sizeof(*out));
  shim_mac_content_t* r = shim_mac_content_get(handle);
  out->hwnd = shim_get_hwnd(handle);
  if (r) {
    NSView* container = (NSView*)r->container;
    NSRect bounds = [container frame];
    out->parent = (uintptr_t)container;
    out->x = r->x; out->y = r->y;
    out->width = NSWidth(bounds); out->height = NSHeight(bounds);
    out->visible = ![container isHiddenOrHasHiddenAncestor] && [[container window] isVisible] &&
                   !shim_hidden_capture_active(handle);
    out->region_type = r->presentation_ok ? (r->hole_count ? 3 : 1) : 0;
    NSPoint center = NSMakePoint(NSWidth([container bounds])/2, NSHeight([container bounds])/2);
    NSPoint parentPoint = [container convertPoint:center toView:[[container superview] superview]];
    out->hit0 = (uintptr_t)[[container superview] hitTest:parentPoint];
    return 1;
  }
  if (!shim_views_is_handle(handle)) return 0;
  cef_view_t* view = &shim_slot_get(handle)->view->base;
  cef_rect_t bounds = view->get_bounds(view);
  out->x = bounds.x; out->y = bounds.y;
  out->width = bounds.width; out->height = bounds.height;
  out->visible = view->is_drawn(view); out->region_type = 1;
  return 1;
}

int shim_owner_readback(int handle, shim_owner_readback_t* out) {
  shim_mac_content_t* r = shim_mac_content_get(handle);
  if (!r || !out) return 0;
  memset(out, 0, sizeof(*out));
  NSView* container = (NSView*)r->container;
  NSView* cursor = (NSView*)r->cursor;
  out->browser = (uintptr_t)r->page; out->parent = (uintptr_t)container;
  out->overlay = (uintptr_t)cursor; out->active = r->owner_active;
  out->browser_enabled = shim_views_input_enabled(handle);
  out->browser_visible = ![container isHiddenOrHasHiddenAncestor] && [[container window] isVisible];
  out->overlay_visible = cursor && ![cursor isHiddenOrHasHiddenAncestor] && out->browser_visible;
  out->paint_count = r->paint_count;
  out->x = r->x; out->y = r->y; out->width = r->width; out->height = r->height;
  out->target_x = r->target_x; out->target_y = r->target_y;
  out->region_type = r->presentation_ok ? (r->hole_count ? 3 : 1) : 0;
  out->region_right = r->width; out->region_bottom = r->height;
  out->paint_clip_type = out->region_type;
  out->paint_right = r->width; out->paint_bottom = r->height;
  NSView* page = (NSView*)r->page;
  NSWindow* window = container ? [container window] : nil;
  out->preflight = 1;
  out->container_hidden = container ? ([container isHidden] ? 1 : 0) : -1;
  out->page_hidden = page ? ([page isHiddenOrHasHiddenAncestor] ? 1 : 0) : -1;
  out->window_visible = window ? ([window isVisible] ? 1 : 0) : -1;
  out->window_miniaturized = window ? ([window isMiniaturized] ? 1 : 0) : -1;
  out->window_occlusion_visible = window ?
      (([window occlusionState] & NSWindowOcclusionStateVisible) ? 1 : 0) : -1;
  out->ever_shown = r->ever_shown;
  return 1;
}
