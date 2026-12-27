#ifndef GORMLIN_MAC_CAPTURE_H
#define GORMLIN_MAC_CAPTURE_H

#include <stddef.h>
#include <stdint.h>

typedef struct {
  uint32_t window_id;
  double frame_x, frame_y, frame_w, frame_h;
  double server_x, server_y, server_w, server_h;
  double view_x, view_y, view_w, view_h;
  double backing_scale;
  int is_child; // the window is attached to another: a page, not the whole app
  double cover_x, cover_y, cover_w, cover_h; // what the picture covers: the window, and its children unless is_child
  const char *error;
} mac_snapshot_t;

typedef struct {
  uint8_t *png;
  size_t png_len;
  int width, height;
  int frame_width, frame_height;
  int crop_x, crop_y;
  const char *error;
  // The measurements behind a crop_geometry failure, so the log states the cause.
  char detail[384];
} mac_image_t;

mac_snapshot_t mac_snapshot(uintptr_t target, uint32_t owner_pid);
mac_image_t mac_capture_screenshotkit_window(mac_snapshot_t snapshot, uint32_t timeout_ms);

#endif
