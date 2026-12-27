//go:build darwin

#import <AppKit/AppKit.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include "shim_mac_page_window.h"
#include "shim_mac_key_route.h"
#include "shim_mac_mirror.h"
#include "shim_hidden_capture.h"
#include "shim_secure_capture.h"

extern void goCefMacPageReceipt(char* action, int handle, int browser_id,
                                long window_id, int x, int y, int w, int h,
                                char* detail);

/* Every attach, detach, close and visibility decision is an INFO receipt in
 * the Go log (module browser) naming handle, NSWindow id and stage rect. */
void shim_mac_page_receipt(const char* action, int handle, int browser_id,
                           long window_id, int x, int y, int w, int h,
                           const char* detail) {
  goCefMacPageReceipt((char*)action, handle, browser_id, window_id, x, y, w, h,
                      (char*)(detail ? detail : ""));
}

void shim_mac_page_receipt_record(const char* action, shim_mac_content_t* r,
                                  const char* detail) {
  if (!r) return;
  shim_mac_page_receipt(action, r->handle, r->browser_id, r->window_id, r->x,
                        r->y, r->width, r->height, detail);
}

/* Window sharing uses the live page by default. Opt in to the shell mirror
 * with --mac-share-one-window=on (GORMLIN_MAC_SHARE_ONE_WINDOW=on).
 * Focus routing is independent.
 * Pages stay plain shareable child windows. Secure pages stay excluded. Read
 * once; the first page window bind reports the mode. */
static int shim_mac_share_one_window(void) {
  static int mode = -1;
  if (mode < 0) {
    const char* v = getenv("GORMLIN_MAC_SHARE_ONE_WINDOW");
    mode = (v && strcmp(v, "on") == 0) ? 1 : 0;
  }
  return mode;
}

static void report_share_mode_once(int handle) {
  static int reported;
  if (reported) return;
  reported = 1;
  shim_mac_page_receipt("share_one_window", handle, 0, 0, 0, 0, 0, 0,
                        shim_mac_share_one_window()
                            ? "mode=on mirror=on capture_exclusion=on shell_key_monitor=on"
                            : "mode=off mirror=off capture_exclusion=off shell_key_monitor=on");
}

static NSView* shell_view(void) {
  if (!g_window || !g_window->get_window_handle) return nil;
  return (NSView*)g_window->get_window_handle(g_window);
}

/* CEF 158 keeps its titled frame view (CefThemeFrame) when the title is taken
 * off: the page sat 27 points too low under a 28 point title bar, its last
 * lines cut off, and every screenshot was refused (view_geometry). AppKit's
 * full-size content style does not move the page either: CEF's frame view lays
 * it out the same way (seen on macOS 15). So the leftover bar, and nothing
 * else, is hidden and the page is given the whole window. Anything else found
 * there, or a page that still does not cover the window, is logged once. */
void shim_mac_page_window_fill(shim_mac_page_window_t* pw, NSWindow* nw) {
  NSView* content = [nw contentView];
  NSView* frame = [content superview];
  NSString* other = @"none";
  for (NSView* view in [frame subviews]) {
    if (view == content || [view isHidden]) continue;
    NSString* name = NSStringFromClass([view class]);
    if ([name isEqualToString:@"NSTitlebarContainerView"]) [view setHidden:YES];
    else other = name;
  }
  if (frame && !NSEqualRects([content frame], [frame bounds])) [content setFrame:[frame bounds]];
  int filled = frame && NSEqualRects([content frame], [frame bounds]) &&
      NSEqualSizes([frame bounds].size, [nw frame].size);
  if (!pw || pw->fill_reported || (filled && [other isEqualToString:@"none"])) return;
  pw->fill_reported = 1;
  char detail[200];
  snprintf(detail, sizeof(detail), "filled=%d other_view=%s frame_view=%s frame=%.0fx%.0f window=%.0fx%.0f",
           filled, [other UTF8String], frame ? [NSStringFromClass([frame class]) UTF8String] : "missing",
           NSWidth([frame bounds]), NSHeight([frame bounds]), NSWidth([nw frame]), NSHeight([nw frame]));
  NSRect at = [content frame];
  shim_mac_page_receipt("page_fill_unexpected", pw->handle, 0, (long)[nw windowNumber], (int)NSMinX(at),
                        (int)NSMinY(at), (int)NSWidth(at), (int)NSHeight(at), detail);
}

/* Takes the borrowed NSWindow of a freshly created Views window and makes it
 * a transparent, shadowless, non-activating page surface. Idempotent. */
void shim_mac_page_window_bind(shim_mac_page_window_t* pw, cef_window_t* window) {
  if (!pw || !window || pw->ns_window || ![NSThread isMainThread]) return;
  NSView* view = window->get_window_handle ?
      (NSView*)window->get_window_handle(window) : nil;
  NSWindow* nw = view ? [view window] : nil;
  if (!nw) {
    shim_mac_page_receipt("bind_pending", pw->handle, 0, 0, 0, 0, 0, 0,
                          "native_window_not_yet_available");
    return;
  }
  /* CEF titles Chrome-style Views windows whatever is_frameless says. */
  unsigned long mask_before = (unsigned long)[nw styleMask];
  [nw setStyleMask:NSWindowStyleMaskBorderless];
  shim_mac_page_window_fill(NULL, nw); /* not reported yet: AppKit still has its titled backdrop here */
  [nw setOpaque:NO];
  [nw setBackgroundColor:[NSColor clearColor]];
  [nw setHasShadow:NO];
  [nw setReleasedWhenClosed:NO];
  [nw setHidesOnDeactivate:NO];
  [nw setExcludedFromWindowsMenu:YES];
  [nw setAnimationBehavior:NSWindowAnimationBehaviorNone];
  [nw setCollectionBehavior:[nw collectionBehavior] |
      NSWindowCollectionBehaviorFullScreenAuxiliary |
      NSWindowCollectionBehaviorIgnoresCycle];
  [[nw contentView] setWantsLayer:YES];
  /* A secure page's own window asks to be left out of screen capture. macOS
   * documents NSWindowSharingNone as legacy and not for hiding content, so
   * the read-back is a request taken, not proof (internal/browser/securecapture). */
  shim_slot_t* page_slot = shim_slot_get(pw->handle);
  if (page_slot && page_slot->context_kind == SHIM_CONTEXT_SECURE) {
    [nw setSharingType:NSWindowSharingNone];
    shim_mac_page_receipt("secure_capture_requested", pw->handle, 0, (long)[nw windowNumber],
                          0, 0, 0, 0, [nw sharingType] == NSWindowSharingNone
                                          ? "sharing_none_requested_not_proven" : "sharing_type_not_applied");
  }
  pw->ns_window = nw;
  shim_lifecycle_window_bind(pw->window_token, (uintptr_t)nw);
  pw->window_id = (long)[nw windowNumber];
  shim_mac_content_t* r = shim_mac_content_get(pw->handle);
  if (r && r->incarnation == pw->incarnation) {
    r->window = nw;
    r->window_id = pw->window_id;
    r->container = r->page = [nw contentView];
  }
  char detail[200];
  snprintf(detail, sizeof(detail), "class=%s style_mask=%lu was_style_mask=%lu opaque=%d level=%ld",
           [NSStringFromClass([nw class]) UTF8String],
           (unsigned long)[nw styleMask], mask_before, [nw isOpaque] ? 1 : 0, (long)[nw level]);
  report_share_mode_once(pw->handle);
  shim_mac_shell_key_install();
  shim_mac_key_route_reinstall(4);
  shim_mac_page_receipt("window_bound", pw->handle, 0, pw->window_id, 0, 0,
                        pw->init_w, pw->init_h, detail);
}

void shim_mac_page_detach(shim_mac_content_t* r, const char* why) {
  if (!r || !r->window || ![NSThread isMainThread]) return;
  shim_hidden_capture_end(r->handle);
  shim_mac_mirror_release(r, why ? why : "detach");
  NSWindow* nw = (NSWindow*)r->window;
  NSWindow* parent = [nw parentWindow];
  int was = r->attached || [nw isVisible];
  if (parent) [parent removeChildWindow:nw];
  [nw orderOut:nil];
  r->attached = 0;
  if (was) shim_mac_page_receipt_record(why ? why : "detach", r, "ordered_out_kept_alive");
}

/* Frame = stage rect in screen coordinates, then the occlusion mask. */
int shim_mac_page_window_sync(shim_mac_content_t* r) {
  if (!r->window) { r->failure = "content_window_pending"; return 0; }
  NSView* sv = shell_view();
  NSWindow* sw = sv ? [sv window] : nil;
  if (!sv || !sw) { r->failure = "content_parent_missing"; return 0; }
  NSWindow* nw = (NSWindow*)r->window;
  CGFloat y = [sv isFlipped] ? r->y : NSHeight([sv bounds]) - r->y - r->height;
  NSRect local = NSMakeRect(r->x, y, r->width, r->height);
  NSRect screen = [sw convertRectToScreen:[sv convertRect:local toView:nil]];
  if ([nw styleMask] != NSWindowStyleMaskBorderless)
    [nw setStyleMask:NSWindowStyleMaskBorderless];
  if (!NSEqualRects([nw frame], screen)) [nw setFrame:screen display:NO];
  if (!NSEqualRects([nw frame], screen)) { r->failure = "content_frame_not_stage_rect"; return 0; }
  shim_mac_page_cef_bounds_sync(r, screen);
  shim_mac_page_window_fill((shim_mac_page_window_t*)r->pw, nw);
  if ([nw isOpaque]) [nw setOpaque:NO];
  if (![[nw backgroundColor] isEqual:[NSColor clearColor]])
    [nw setBackgroundColor:[NSColor clearColor]];
  if (!shim_mac_regions_apply(r) && strcmp(r->failure, "none") == 0)
    r->failure = "content_mask_failed";
  return strcmp(r->failure, "none") == 0;
}

static void is_page_one(shim_mac_page_window_t* pw, void* arg) {
  void** probe = (void**)arg;
  if (pw->ns_window == probe[0]) probe[1] = probe[0];
}

/* A page is the lowest window above the shell. Attaching one orders it in
 * front of every other window the shell owns (witnessed 2026-11-13: the page
 * covered the right half of the macOS permissions window). Each such window
 * is put through the attach and order-front the page just had, which puts it
 * back in front of the page. */
static void keep_shell_windows_above_page(NSWindow* sw, shim_mac_content_t* r) {
  for (NSWindow* other in [NSArray arrayWithArray:[sw childWindows]]) {
    void* probe[2] = {(void*)other, NULL};
    shim_mac_page_registry_each(is_page_one, probe);
    if (probe[1] || ![other isVisible]) continue;
    [sw removeChildWindow:other];
    [sw addChildWindow:other ordered:NSWindowAbove];
    [other orderFront:nil];
    char detail[64];
    snprintf(detail, sizeof(detail), "window_id=%ld", (long)[other windowNumber]);
    shim_mac_page_receipt_record("shell_window_kept_above_page", r, detail);
  }
}

/* Child of the shell, above it, never keyed or activated by being ordered in. */
void shim_mac_page_window_order(shim_mac_content_t* r, int want) {
  NSView* sv = shell_view();
  NSWindow* sw = sv ? [sv window] : nil;
  if (!r->window) return;
  NSWindow* nw = (NSWindow*)r->window;
  /* Before a secure page is ordered in, its window asks to be left out of
   * screen capture, the sharing type is read back, and Go decides. On macOS
   * Go shows it either way and logs what the request came to (requested, not
   * proven: NSWindowSharingNone is legacy); a no would keep it out. While it
   * is shown, a read-back that changed is put through the gate again. */
  r->capture_withheld = want && shim_secure_capture_handle(r->handle) &&
      (!r->attached || [nw sharingType] != NSWindowSharingNone) &&
      !shim_mac_secure_capture_gate(nw, r->handle, r->browser_id, SHIM_SECURE_CAPTURE_PAGE_WINDOW);
  if (r->capture_withheld) want = 0;
  /* The page shows live as a child window by default. Only with the shell
   * mirror opted in (shim_mac_share_one_window) is it mirrored in the shell
   * before it is ordered in and excluded from capture (shim_mac_mirror_darwin.m).
   * The mirror only repainted when the shell window updated, so typing in a
   * page showed up only after a click back to chat (gormlin_bugs:467). */
  if (want && shim_mac_share_one_window()) shim_mac_mirror_update(r);
  if (want && sw && !r->attached) {
    [sw addChildWindow:nw ordered:NSWindowAbove];
    [nw orderFront:nil];
    keep_shell_windows_above_page(sw, r);
    r->attached = 1;
    r->ever_shown = 1;
    shim_mac_page_receipt_record("attach_show", r, [sw isKeyWindow] ? "shell_key" : "shell_not_key");
  } else if (!want && (r->attached || [nw isVisible])) {
    shim_mac_page_detach(r, "detach_hide");
  }
}

void shim_mac_page_window_make_key(int handle) {
  shim_mac_content_t* r = shim_mac_content_get(handle);
  if (!r || !r->window || !r->attached || r->closing) return;
  NSWindow* nw = (NSWindow*)r->window;
  if ([nw isKeyWindow]) return;
  [nw makeKeyWindow];
  shim_mac_page_receipt_record("make_key", r, [nw isKeyWindow] ? "key" : "not_key");
}

static void is_key_one(shim_mac_page_window_t* pw, void* arg) {
  if (pw->ns_window && pw->ns_window == (void*)[NSApp keyWindow]) *(int*)arg = 1;
}

int shim_mac_page_window_is_key(void) {
  int key = 0;
  shim_mac_page_registry_each(is_key_one, &key);
  return key;
}

