//go:build darwin

#import <AppKit/AppKit.h>
#include "shim_mac_page_window.h"
#include "shim_hidden_capture.h"
#include "shim_secure_capture.h"

/* Every page has a window of its own on macOS. A hidden page's window is
 * ordered out; for one capture it is ordered in outside every display, without
 * a parent and without becoming key, so it is drawn but on no screen. */
static struct {
  int handle; /* 0: no page is lent */
  uint64_t incarnation;
  NSRect frame;
  BOOL ignores_mouse;
} lent;
static NSTimeInterval returned_at; /* system uptime when a page last went back */

/* The displays decide where outside is, and a Mac that sleeps may wake with
 * others: the page goes back at once. CoreGraphics calls before and after a
 * change, both on the main thread. */
static void displays_change(CGDirectDisplayID display, CGDisplayChangeSummaryFlags flags, void* context) {
  (void)display; (void)flags; (void)context;
  shim_hidden_capture_end(0);
}

static void watch_displays(void) {
  static BOOL watching;
  if (watching) return;
  watching = YES;
  CGDisplayRegisterReconfigurationCallback(displays_change, NULL);
  [[[NSWorkspace sharedWorkspace] notificationCenter]
      addObserverForName:NSWorkspaceWillSleepNotification object:nil queue:nil
              usingBlock:^(NSNotification* note) { (void)note; shim_hidden_capture_end(0); }];
}

int shim_hidden_capture_begin(int handle, int probe, shim_hidden_capture_t* out) {
  memset(out, 0, sizeof(*out));
  if (shim_secure_capture_handle(handle)) return SHIM_HIDDEN_CAPTURE_SECURE;
  if (lent.handle != 0 && (probe == SHIM_HIDDEN_CAPTURE_PROBE ||
      shim_hidden_capture_end(0) == SHIM_HIDDEN_CAPTURE_RETURN_FAILED)) return SHIM_HIDDEN_CAPTURE_BUSY;
  shim_mac_content_t* r = shim_mac_content_get(handle);
  shim_slot_t* slot = shim_slot_get(handle);
  out->step = "page_window";
  if (!r || !slot || slot->retiring || r->closing || !r->window ||
      !shim_kind_is_host_readable(slot->context_kind)) return SHIM_HIDDEN_CAPTURE_UNAVAILABLE;
  NSWindow* window = (NSWindow*)r->window;
  if (r->attached || [window isVisible]) return SHIM_HIDDEN_CAPTURE_NOT_HIDDEN;
  if (probe == SHIM_HIDDEN_CAPTURE_PROBE) return SHIM_HIDDEN_CAPTURE_STARTED;
  /* macOS reports a window that was ordered out as unseen a moment later. Ordered
   * in again before that, Chromium keeps the page hidden and draws nothing. The
   * window can say it is unseen before Chromium has heard, so a page that just
   * came back from another capture waits 100 ms as well. */
  if (probe != SHIM_HIDDEN_CAPTURE_LEND_LEAVING &&
      (([window occlusionState] & NSWindowOcclusionStateVisible) ||
       [[NSProcessInfo processInfo] systemUptime] - returned_at < 0.1))
    return SHIM_HIDDEN_CAPTURE_LEAVING;
  watch_displays();
  NSRect displays = NSZeroRect;
  for (NSScreen* screen in [NSScreen screens]) displays = NSUnionRect(displays, [screen frame]);
  lent.handle = handle;
  lent.incarnation = r->incarnation;
  lent.frame = [window frame];
  lent.ignores_mouse = [window ignoresMouseEvents];
  [window setIgnoresMouseEvents:YES];
  [window setFrameOrigin:NSMakePoint(NSMinX(displays) - NSWidth(lent.frame) - 1000,
                                     NSMinY(displays) - NSHeight(lent.frame) - 1000)];
  BOOL outside = YES;
  for (NSScreen* screen in [NSScreen screens])
    if (NSIntersectsRect([screen frame], [window frame])) outside = NO;
  if (!outside) { /* AppKit moved it back: never show it */
    out->step = "outside_displays";
    [window setFrame:lent.frame display:NO];
    [window setIgnoresMouseEvents:lent.ignores_mouse];
    memset(&lent, 0, sizeof(lent));
    return SHIM_HIDDEN_CAPTURE_UNAVAILABLE;
  }
  shim_mac_page_window_fill((shim_mac_page_window_t*)r->pw, window);
  [window orderFront:nil];
  out->page = (unsigned long long)(uintptr_t)window;
  out->width = (int)NSWidth(lent.frame);
  out->height = (int)NSHeight(lent.frame);
  return SHIM_HIDDEN_CAPTURE_STARTED;
}

int shim_hidden_capture_active(int handle) {
  return lent.handle != 0 && (handle == 0 || handle == lent.handle);
}

int shim_hidden_capture_end(int handle) {
  if (!shim_hidden_capture_active(handle)) return SHIM_HIDDEN_CAPTURE_ALREADY_BACK;
  handle = lent.handle;
  shim_mac_content_t* r = shim_mac_content_get(handle);
  NSWindow* window = r && r->incarnation == lent.incarnation ? (NSWindow*)r->window : nil;
  if (window) {
    [window orderOut:nil];
    returned_at = [[NSProcessInfo processInfo] systemUptime];
    if ([window isVisible]) { /* it stays outside every display */
      goCefHiddenCaptureStuck(handle, "orderOut", 0);
      return SHIM_HIDDEN_CAPTURE_RETURN_FAILED;
    }
    [window setFrame:lent.frame display:NO];
    [window setIgnoresMouseEvents:lent.ignores_mouse];
  }
  memset(&lent, 0, sizeof(lent));
  if (!window) return SHIM_HIDDEN_CAPTURE_ALREADY_BACK; /* closed */
  shim_mac_content_refresh(r); /* what the shell asked for meanwhile */
  return SHIM_HIDDEN_CAPTURE_RETURNED;
}
