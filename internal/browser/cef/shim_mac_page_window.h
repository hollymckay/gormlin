#ifndef GORMLIN_SHIM_MAC_PAGE_WINDOW_H
#define GORMLIN_SHIM_MAC_PAGE_WINDOW_H

#include "shim_presentation_mac.h"
#include "shim_views_private.h"

/* One page = one Chrome-style CEF Views window with one Chrome BrowserView.
 * The delegate is the state: api must stay first. It is freed by CEF after
 * on_window_destroyed, so a record must never rely on it past that point; the
 * registry below is what deferred work checks. */
typedef struct shim_mac_page_window_t {
  cef_window_delegate_t api;
  int handle, closing, destroyed, pending;
  uint64_t incarnation, window_token;
  long window_id;
  int init_w, init_h;
  int fill_reported;        /* page_fill_unexpected is logged once per window */
  cef_window_t* window;     /* owned ref, released in on_window_destroyed */
  cef_browser_view_t* view; /* owned ref, released in on_window_destroyed */
  void* ns_window;          /* borrowed NSWindow */
} shim_mac_page_window_t;

/* Registry (shim_mac_page_close_darwin.m). */
int shim_mac_page_registry_add(shim_mac_page_window_t* pw);
void shim_mac_page_registry_remove(shim_mac_page_window_t* pw);
int shim_mac_page_registry_has(const shim_mac_page_window_t* pw);
void shim_mac_page_registry_each(void (*fn)(shim_mac_page_window_t*, void*), void* arg);
void shim_mac_page_window_install(shim_mac_page_window_t* pw); /* delegate callbacks */

/* Window build (shim_mac_page_create_darwin.m): builds the Views window around
 * a borrowed BrowserView and retains its own ref. Returns NULL with *cause. */
shim_mac_page_window_t* shim_mac_page_window_build(int handle, int window_kind,
    uint64_t profile, cef_browser_view_t* view, int w, int h, const char** cause);

/* Native side (shim_mac_page_window_darwin.m). */
void shim_mac_page_window_bind(shim_mac_page_window_t* pw, cef_window_t* window);
void shim_mac_page_detach(shim_mac_content_t* record, const char* why);
void shim_mac_page_receipt(const char* action, int handle, int browser_id,
                           long window_id, int x, int y, int w, int h,
                           const char* detail);
void shim_mac_page_receipt_record(const char* action, shim_mac_content_t* r,
                                  const char* detail);
#ifdef __OBJC__
#import <AppKit/AppKit.h>
/* Brings CEF's window bounds and browser view size to the AppKit frame (shim_mac_page_cef_size_darwin.m). */
void shim_mac_page_cef_bounds_sync(shim_mac_content_t* r, NSRect frame);
/* Makes the page cover its whole window (shim_mac_page_window_darwin.m). */
void shim_mac_page_window_fill(shim_mac_page_window_t* pw, NSWindow* window);
#endif


#endif
