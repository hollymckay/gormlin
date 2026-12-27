//go:build darwin && cgo

#import <AppKit/AppKit.h>
#import <CoreGraphics/CoreGraphics.h>
#include <unistd.h>
#include "mac_capture.h"

static BOOL contains_view(NSView *root, uintptr_t target) {
  if ((uintptr_t)root == target) return YES;
  for (NSView *child in [root subviews]) {
    if (contains_view(child, target)) return YES;
  }
  return NO;
}

// What a picture of a window with its child windows covers: a child counts
// even where it sticks out and shows nothing. In full screen the hidden title
// bar is such a child, 44 points above the screen, and the picture was refused.
static NSRect with_children(NSWindow *window) {
  NSRect all = [window frame];
  for (NSWindow *child in [window childWindows])
    if ([child isVisible]) all = NSUnionRect(all, with_children(child));
  return all;
}

// This function is called only through CEF Host.DoContext. AppKit view
// traversal never runs on an arbitrary cgo thread.
mac_snapshot_t mac_snapshot(uintptr_t target, uint32_t owner_pid) {
  mac_snapshot_t out = {0};
  @autoreleasepool {
    if (![NSThread isMainThread]) { out.error = "appkit_thread"; return out; }
    if (target == 0 || owner_pid != (uint32_t)getpid()) {
      out.error = "target_identity"; return out;
    }
    NSWindow *found = nil;
    for (NSWindow *window in [NSApp windows]) {
      NSView *root = [window contentView];
      if (root == nil || !contains_view(root, target)) continue;
      if (found != nil) { out.error = "ambiguous_view"; return out; }
      found = window;
    }
    if (found == nil || ![found isVisible] || [found isMiniaturized]) {
      out.error = "view_unavailable"; return out;
    }
    // Find the exact object only after validating it occurs in our hierarchy.
    NSView *view = (NSView *)target;
    if ([view isHiddenOrHasHiddenAncestor]) {
      out.error = "view_hidden"; return out;
    }
    NSRect frame = [found frame];
    NSRect viewScreen = [found convertRectToScreen:[view convertRect:[view bounds] toView:nil]];
    if (frame.size.width <= 0 || frame.size.height <= 0 ||
        viewScreen.size.width <= 0 || viewScreen.size.height <= 0 ||
        NSMinX(viewScreen) < NSMinX(frame) - 1 ||
        NSMinY(viewScreen) < NSMinY(frame) - 1 ||
        NSMaxX(viewScreen) > NSMaxX(frame) + 1 ||
        NSMaxY(viewScreen) > NSMaxY(frame) + 1) {
      out.error = "view_geometry"; return out;
    }
    // The first screen is the one WindowServer counts from; mainScreen is the
    // one with the active window, wrong as soon as that is the other screen.
    NSScreen *main = [[NSScreen screens] firstObject];
    if (main == nil) { out.error = "display_unavailable"; return out; }
    NSRect mainFrame = [main frame];
    CGRect cgMain = CGDisplayBounds(CGMainDisplayID());
    // AppKit's global Y grows upward; WindowServer's grows downward.
    double expectedX = cgMain.origin.x + NSMinX(frame) - NSMinX(mainFrame);
    double expectedY = cgMain.origin.y + NSMaxY(mainFrame) - NSMaxY(frame);
    CFArrayRef list = CGWindowListCopyWindowInfo(
        kCGWindowListOptionOnScreenOnly | kCGWindowListExcludeDesktopElements,
        kCGNullWindowID);
    if (list == NULL) { out.error = "window_list_unavailable"; return out; }
    // NSWindow.windowNumber is not a CGWindowID. Resolve the WindowServer ID
    // from this process and the exact AppKit frame; refuse zero or multiple
    // candidates instead of capturing a different same-sized window.
    int matches = 0;
    for (CFIndex i = 0; i < CFArrayGetCount(list); ++i) {
      CFDictionaryRef info = (CFDictionaryRef)CFArrayGetValueAtIndex(list, i);
      CFNumberRef pidNum = (CFNumberRef)CFDictionaryGetValue(info, kCGWindowOwnerPID);
      CFNumberRef idNum = (CFNumberRef)CFDictionaryGetValue(info, kCGWindowNumber);
      CFDictionaryRef bounds = (CFDictionaryRef)CFDictionaryGetValue(info, kCGWindowBounds);
      int pid = 0, windowID = 0;
      CGRect cgFrame = CGRectZero;
      if (!pidNum || !idNum || !bounds ||
          !CFNumberGetValue(pidNum, kCFNumberIntType, &pid) ||
          !CFNumberGetValue(idNum, kCFNumberIntType, &windowID) ||
          !CGRectMakeWithDictionaryRepresentation(bounds, &cgFrame)) continue;
      if (pid != (int)owner_pid || windowID <= 0) continue;
      if (fabs(cgFrame.origin.x - expectedX) > 1 ||
          fabs(cgFrame.origin.y - expectedY) > 1 ||
          fabs(cgFrame.size.width - frame.size.width) > 1 ||
          fabs(cgFrame.size.height - frame.size.height) > 1) continue;
      ++matches;
      out.window_id = (uint32_t)windowID;
      out.server_x = cgFrame.origin.x; out.server_y = cgFrame.origin.y;
      out.server_w = cgFrame.size.width; out.server_h = cgFrame.size.height;
    }
    CFRelease(list);
    if (matches != 1) {
      out.error = matches == 0 ? "window_id_unresolved" : "window_id_ambiguous";
      return out;
    }
    out.is_child = [found parentWindow] != nil;
    NSRect cover = out.is_child ? frame : with_children(found);
    out.cover_x = NSMinX(cover); out.cover_y = NSMinY(cover);
    out.cover_w = NSWidth(cover); out.cover_h = NSHeight(cover);
    out.frame_x = NSMinX(frame); out.frame_y = NSMinY(frame);
    out.frame_w = NSWidth(frame); out.frame_h = NSHeight(frame);
    out.view_x = NSMinX(viewScreen); out.view_y = NSMinY(viewScreen);
    out.view_w = NSWidth(viewScreen); out.view_h = NSHeight(viewScreen);
    out.backing_scale = [found backingScaleFactor];
  }
  return out;
}
