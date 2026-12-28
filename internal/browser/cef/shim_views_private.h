#ifndef GORMLIN_SHIM_VIEWS_PRIVATE_H
#define GORMLIN_SHIM_VIEWS_PRIVATE_H

#include "shim_internal.h"
#include "include/capi/views/cef_overlay_controller_capi.h"
#include "shim_display_loader.h"

/* Shared state for the Windows CEF Views window and its control operations. */
extern cef_window_t* g_window;
extern int g_shell_handle;
int shim_views_create_view(int kind,int x,int y,int w,int h,const unsigned short* url,int url_len);
extern void goCefWindowBoundsChanged(int x, int y, int w, int h, int maximized, int minimized);
void shim_views_clamp_initial_bounds(cef_rect_t* bounds, int center_default);
cef_size_t CEF_CALLBACK shim_views_minimum_size(cef_view_delegate_t* self, cef_view_t* view);
int shim_views_can_close(void);
void CEF_CALLBACK shim_views_window_activation_changed(
    cef_window_delegate_t* self, cef_window_t* window, int active);

/* Shared delegate layout; base API is first for CEF callbacks. */
typedef struct {
  cef_browser_view_delegate_t api;
  int handle;
} shim_browser_view_delegate_t;

void shim_focus_trace_install_view_delegate(cef_browser_view_delegate_t* delegate);
int CEF_CALLBACK shim_focus_trace_window_key_fallback(
    cef_window_delegate_t* self, cef_window_t* window,
    const cef_key_event_t* event);

#if defined(__linux__)
extern struct _cef_image_t* (*p_cef_image_create)(void);
#endif
#if !defined(__APPLE__)
int shim_views_apply_icons(cef_window_t* window, const unsigned char* ico,
                           size_t length);
#endif
#if defined(__APPLE__)
void shim_mac_views_install_window_callbacks(cef_window_delegate_t* delegate);
void shim_mac_live_resize_window_destroyed(void);
#endif

#endif
