#ifndef CEF_SHIM_OWNER_READBACK_H
#define CEF_SHIM_OWNER_READBACK_H

typedef struct shim_owner_readback_t {
  unsigned long long browser, overlay, parent, overlay_prev, browser_prev;
  unsigned long long native_revision;
  unsigned long paint_count;
  int active, browser_visible, browser_enabled, overlay_visible;
  int x, y, width, height, target_x, target_y;
  int region_type, region_left, region_top, region_right, region_bottom;
  int paint_clip_type, paint_left, paint_top, paint_right, paint_bottom;
  /* Input preflight, diagnostic only. preflight=1 when this platform filled
   * the fields below (Darwin); 0 means not applicable here. Each flag is 1/0,
   * or -1 when its view/window does not exist. ever_shown: the content
   * container has been un-hidden at least once in this record's lifetime. */
  int preflight, container_hidden, page_hidden, window_visible;
  int window_miniaturized, window_occlusion_visible, ever_shown;
} shim_owner_readback_t;

int shim_owner_readback(int handle, shim_owner_readback_t* out);

#endif
