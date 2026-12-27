//go:build darwin

#import <AppKit/AppKit.h>
#import <QuartzCore/QuartzCore.h>
#import <dispatch/dispatch.h>
#include <math.h>
#include "shim_presentation_mac.h"
#include "shim_hidden_capture.h"

/* Presentation of a page window: stage rect -> child NSWindow frame, holes ->
 * content-view layer mask, selection -> ordered in or out. The window is
 * created by shim_mac_page_create_darwin.m and ordered by
 * shim_mac_page_window_darwin.m. */

void shim_mac_content_retry(shim_mac_content_t* r) {
  if (!r || r->closing || r->retry_scheduled) return;
  r->retry_scheduled = 1;
  int handle = r->handle, browser_id = r->browser_id;
  uint64_t incarnation = r->incarnation;
  dispatch_after(dispatch_time(DISPATCH_TIME_NOW, 250 * NSEC_PER_MSEC),
      dispatch_get_main_queue(), ^{
    shim_mac_content_t* live = shim_mac_content_get(handle);
    if (!live || live->incarnation != incarnation || live->browser_id != browser_id)
      return;
    live->retry_scheduled = 0;
    if (!live->closing) shim_mac_content_refresh(live);
  });
}

int shim_mac_content_refresh(shim_mac_content_t* r) {
  if (![NSThread isMainThread] || !r || r->closing) return 0;
  if (shim_hidden_capture_active(r->handle)) {
    if (!r->visible) return r->presentation_ok; /* applied when the capture ends */
    shim_hidden_capture_end(r->handle); /* refreshes again */
    return r->presentation_ok;
  }
  if (r->geometry_pending) {
    shim_mac_page_window_order(r, 0);
    shim_mac_cursor_remove(r);
    shim_mac_request_stage_rect();
    return 0;
  }
  const char* previous = r->failure;
  r->failure = "none";
  [CATransaction begin];
  [CATransaction setDisableActions:YES];
  int synced = shim_mac_page_window_sync(r);
  r->presentation_ok = synced && strcmp(r->failure, "none") == 0;
  /* Display needs a measured stage and a good frame; hiding never does. */
  shim_mac_page_window_order(r, r->visible && r->presentation_ok);
  /* A withheld secure page has no window in, so no cursor to wait for: Go
   * shows the operator why, and the next show or tab switch asks again. */
  if (!r->visible || !r->presentation_ok || r->capture_withheld) shim_mac_cursor_remove(r);
  if (r->presentation_ok && !r->capture_withheld && !shim_mac_cursor_present(r)) {
    goCefMacContentNote(SHIM_MAC_NOTE_CURSOR_REFRESH, r->handle, r->browser_id,
        (unsigned long long)r->geometry_revision, (char*)r->failure);
    shim_mac_content_retry(r); /* Decoration must not alter input readiness. */
  }
  [CATransaction commit];
  if (!r->presentation_ok) {
    if (!previous || strcmp(previous, r->failure) != 0)
      goCefMacContentNote(SHIM_MAC_NOTE_PRESENTATION_FAILED, r->handle, r->browser_id,
          (unsigned long long)r->geometry_revision, (char*)r->failure);
    shim_mac_content_retry(r);
  } else if (previous && strcmp(previous, "none") != 0) {
    goCefMacContentNote(SHIM_MAC_NOTE_PRESENTATION_RECOVERED, r->handle, r->browser_id,
        (unsigned long long)r->geometry_revision, (char*)previous);
  }
  return r->presentation_ok;
}

static int replace_holes(shim_mac_content_t* r, const shim_occlusion_rect_t* holes, int count) {
  if (count < 0 || (count > 0 && !holes) || (size_t)count > SIZE_MAX / sizeof(*holes)) return 0;
  shim_occlusion_rect_t* copy = count ? malloc((size_t)count * sizeof(*holes)) : NULL;
  if (count && !copy) {
    r->failure = "content_regions_allocation";
    r->geometry_pending = 1; r->presentation_ok = 0;
    shim_mac_page_window_order(r, 0);
    shim_mac_cursor_remove(r);
    shim_mac_request_stage_rect();
    return 0;
  }
  if (count) memcpy(copy, holes, (size_t)count * sizeof(*holes));
  free(r->holes); r->holes = copy; r->hole_count = count;
  r->geometry_pending = 0;
  return 1;
}

int shim_mac_content_apply(int handle, int x, int y, int w, int h,
    const shim_occlusion_rect_t* holes, int count, double zoom, int visible) {
  shim_mac_content_t* r = shim_mac_content_get(handle);
  if (!r || r->closing || !isfinite(zoom) || zoom <= 0) return 0;
  if (w <= 0 || h <= 0) return !visible && shim_mac_content_show(handle, 0);
  if (!replace_holes(r, holes, count)) return 0;
  r->x = x; r->y = y; r->width = w; r->height = h;
  r->zoom = zoom; r->visible = visible != 0; ++r->geometry_revision;
  return shim_mac_content_refresh(r);
}

int shim_mac_content_set_bounds(int handle, int x, int y, int w, int h) {
  shim_mac_content_t* r = shim_mac_content_get(handle);
  if (!r || r->closing || w <= 0 || h <= 0) return 0;
  r->x = x; r->y = y; r->width = w; r->height = h; ++r->geometry_revision;
  shim_mac_content_refresh(r);
  return r->window != NULL;
}

int shim_mac_content_set_holes(int handle, const shim_occlusion_rect_t* holes, int count) {
  shim_mac_content_t* r = shim_mac_content_get(handle);
  if (!r || r->closing || !replace_holes(r, holes, count)) return 0;
  ++r->geometry_revision;
  return shim_mac_content_refresh(r);
}

int shim_mac_content_show(int handle, int visible) {
  shim_mac_content_t* r = shim_mac_content_get(handle);
  if (!r || r->closing) return 0;
  if (r->visible != (visible != 0)) ++r->geometry_revision;
  r->visible = visible != 0;
  shim_mac_content_refresh(r);
  /* A mask failure has its own cause/retry. It cannot veto tab selection. */
  return 1;
}
