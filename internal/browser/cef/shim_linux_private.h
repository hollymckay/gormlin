#ifndef GORMLIN_SHIM_LINUX_PRIVATE_H
#define GORMLIN_SHIM_LINUX_PRIVATE_H

#include "shim_internal.h"
#include <X11/Xutil.h>
#include <limits.h>

static inline int shim_linux_coord(long long value) {
  if (value < SHRT_MIN) return SHRT_MIN;
  if (value > SHRT_MAX) return SHRT_MAX;
  return (int)value;
}

typedef struct shim_linux_native_t {
  int handle;
  Window browser, cursor;
  Pixmap cursor_backing;
  unsigned long cursor_blue;
  Colormap cursor_colormap;
  int cursor_color_ready;
  int x, y, width, height, visible, active;
  int input_off; /* a page dialog blocks the page: no pointer input (shim_linux_focus.c) */
  int target_x, target_y, label_len, occlusion_count;
  int cursor_anchor_x, cursor_anchor_y;
  unsigned short* label;
  shim_occlusion_rect_t* occlusions;
  unsigned long long geometry_revision;
} shim_linux_native_t;

/* XUnmapWindow hides the XID, but Chromium still reports its frame as
 * showing to AT-SPI. Keep unmapped frames out of the live page's bounds.
 * Only the physical X changes. Presentation keeps the requested rectangle. */
static inline int shim_linux_browser_x(const shim_linux_native_t* state) {
  return state->visible ? state->x : shim_linux_coord(-state->width);
}

shim_linux_native_t* shim_linux_native(int handle);
/* shim_popup_tab_linux.c */
void shim_linux_popup_attach(shim_slot_t* slot, shim_linux_native_t* state);
int shim_linux_create_content(int x, int y, int w, int h,
                              const unsigned short* url, int len, int kind);
int shim_linux_set_bounds(int handle, int x, int y, int w, int h);
int shim_linux_show(int handle, int show);
int shim_linux_set_occlusions(int handle, const shim_occlusion_rect_t* rects,
                              int count);
unsigned int shim_linux_return_keycode(void);
int shim_linux_text_event(int handle, int type, int windows_key_code, int modifiers,
                          unsigned int dom_code, unsigned int character,
                          const unsigned short* units, int len);
int shim_linux_apply_region(shim_linux_native_t* state);
int shim_linux_occlusion_region(Region region,
                                const shim_occlusion_rect_t* item,
                                int width, int height);
int shim_linux_owner_set(int handle, const unsigned short* label, int len);
int shim_linux_owner_ready(int handle);
void shim_linux_owner_target(int handle, int x, int y);
int shim_linux_owner_active(int handle);
int shim_linux_focus_is_under(Display* dpy, Window focus, Window ancestor);
/* Around a mouse button event sent into a page (shim_linux_focus.c): the first
 * returns 1 when an agent drives the page and *held is the window to give X
 * focus back to; the second puts the cursor back on top and returns that focus. */
int shim_linux_focus_before_click(int handle, Window* held);
void shim_linux_focus_after_click(int handle, Window held);
void shim_linux_owner_forget(int handle);
int shim_linux_readback(int handle, shim_window_readback_t* out);
int shim_linux_owner_readback(int handle, shim_owner_readback_t* out);
int shim_linux_cursor_create(Display* dpy, Window parent,
                             shim_linux_native_t* state);
int shim_linux_utf8_boundaries(const char* text, int bytes,
                               int** offsets, int* count);
void shim_linux_cursor_destroy(Display* dpy, shim_linux_native_t* state);
int shim_linux_cursor_move(Display* dpy, shim_linux_native_t* state,
                           int x, int y);
int shim_linux_capture_target(int handle, shim_capture_target_t* out);
const char* shim_linux_owner_error_stage(void);
unsigned int shim_linux_owner_error_code(void);
int shim_linux_shell_can_close(void);
int shim_linux_close_rank(int handle);
void shim_linux_content_closed(void);
void goCefLinuxCloseObservation(int phase, int handle, int detail);

#endif
