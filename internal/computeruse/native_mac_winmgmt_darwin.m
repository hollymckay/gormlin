//go:build darwin && cgo

#import "native_mac.h"
#import <AppKit/AppKit.h>
#import <unistd.h>
#import <math.h>

/* Window management on macOS through the AX window element of the target.
 * Refuses with a typed cause what the window cannot do; otherwise performs the
 * change, waits briefly, and returns the window as AX reports it (Go's
 * FinishWindowAction judges requested vs actual). macOS has no "maximized"
 * state: it is reported when the window fills its screen's visible frame. */

static NSDictionary *wmFail(NSString *cause, BOOL possible) { return @{@"ok":@NO,@"cause":cause,@"effect_possible":@(possible)}; }

static BOOL wmFlag(AXUIElementRef ax, CFStringRef key) {
    id v = cu_mac_ax_value(ax, key);
    return [v respondsToSelector:@selector(boolValue)] ? [v boolValue] : NO;
}

static BOOL wmSettable(AXUIElementRef ax, CFStringRef key) {
    Boolean settable = 0;
    return AXUIElementIsAttributeSettable(ax, key, &settable) == kAXErrorSuccess && settable;
}

static BOOL wmBounds(AXUIElementRef ax, CGRect *r) {
    CGPoint p; CGSize s;
    if (!cu_mac_ax_point(ax, &p) || !cu_mac_ax_size(ax, &s)) return NO;
    *r = CGRectMake(p.x, p.y, s.width, s.height);
    return YES;
}

/* Visible frame of the screen holding the window's center, in the top-left
 * global coordinates AX uses. */
static CGRect wmVisibleFrame(CGRect w) {
    CGFloat primary = NSScreen.screens.firstObject.frame.size.height;
    CGPoint c = CGPointMake(CGRectGetMidX(w), CGRectGetMidY(w));
    for (NSScreen *screen in NSScreen.screens) {
        NSRect f = screen.frame;
        CGRect top = CGRectMake(f.origin.x, primary - (f.origin.y + f.size.height), f.size.width, f.size.height);
        if (CGRectContainsPoint(top, c)) {
            NSRect v = screen.visibleFrame;
            return CGRectMake(v.origin.x, primary - (v.origin.y + v.size.height), v.size.width, v.size.height);
        }
    }
    return CGRectZero;
}

static NSString *wmState(AXUIElementRef ax, CGRect b) {
    if (wmFlag(ax, kAXMinimizedAttribute)) return @"minimized";
    if (wmFlag(ax, CFSTR("AXFullScreen"))) return @"fullscreen";
    CGRect v = wmVisibleFrame(b);
    if (fabs(b.origin.x - v.origin.x) <= 8 && fabs(b.origin.y - v.origin.y) <= 8 &&
        fabs(b.size.width - v.size.width) <= 8 && fabs(b.size.height - v.size.height) <= 8) return @"maximized";
    return @"normal";
}

static BOOL wmSetPoint(AXUIElementRef ax, CGPoint p) {
    AXValueRef v = AXValueCreate(kAXValueCGPointType, &p); if (!v) return NO;
    AXError e = AXUIElementSetAttributeValue(ax, kAXPositionAttribute, v); CFRelease(v); return e == kAXErrorSuccess;
}
static BOOL wmSetSize(AXUIElementRef ax, CGSize s) {
    AXValueRef v = AXValueCreate(kAXValueCGSizeType, &s); if (!v) return NO;
    AXError e = AXUIElementSetAttributeValue(ax, kAXSizeAttribute, v); CFRelease(v); return e == kAXErrorSuccess;
}

/* Polls until the state (and, for move/resize, the bounds) match, up to 1.5s;
 * a window that never gets there is read back as it is. */
static void wmWait(AXUIElementRef ax, NSString *state, BOOL checkPos, CGPoint pos, BOOL checkSize, CGSize size) {
    NSDate *deadline = [NSDate dateWithTimeIntervalSinceNow:1.5];
    while (deadline.timeIntervalSinceNow > 0) {
        CGRect b;
        if (wmBounds(ax, &b) && [wmState(ax, b) isEqualToString:state] &&
            (!checkPos || (b.origin.x == pos.x && b.origin.y == pos.y)) &&
            (!checkSize || (b.size.width == size.width && b.size.height == size.height))) return;
        usleep(20000);
    }
}

static BOOL wmPressZoom(AXUIElementRef ax) {
    id button = cu_mac_ax_value(ax, kAXZoomButtonAttribute);
    if (!button || CFGetTypeID((__bridge CFTypeRef)button) != AXUIElementGetTypeID()) return NO;
    AXUIElementRef zoom = (__bridge AXUIElementRef)button;
    id enabled = cu_mac_ax_value(zoom, kAXEnabledAttribute);
    if ([enabled respondsToSelector:@selector(boolValue)] && ![enabled boolValue]) return NO;
    return AXUIElementPerformAction(zoom, kAXPressAction) == kAXErrorSuccess;
}

static void wmUnminimize(AXUIElementRef ax) {
    AXUIElementSetAttributeValue(ax, kAXMinimizedAttribute, kCFBooleanFalse);
    NSDate *deadline = [NSDate dateWithTimeIntervalSinceNow:1.5];
    while (wmFlag(ax, kAXMinimizedAttribute) && deadline.timeIntervalSinceNow > 0) usleep(20000);
}

/* Performs the change; nil means it was attempted and the caller reads back. */
static NSDictionary *wmRun(NSString *action, NSDictionary *request, AXUIElementRef ax, NSString *state, NSString **want, CGPoint *pos, BOOL *checkPos, CGSize *size, BOOL *checkSize) {
    BOOL minimized = [state isEqualToString:@"minimized"], maximized = [state isEqualToString:@"maximized"], full = [state isEqualToString:@"fullscreen"];
    *want = @"normal";
    if ([action isEqualToString:@"window_minimize"]) {
        *want = @"minimized";
        if (!wmSettable(ax, kAXMinimizedAttribute)) return wmFail(@"window_not_minimizable", NO);
        if (!minimized) AXUIElementSetAttributeValue(ax, kAXMinimizedAttribute, kCFBooleanTrue);
    } else if ([action isEqualToString:@"window_maximize"]) {
        *want = @"maximized";
        if (full) return wmFail(@"window_fullscreen", NO);
        if (minimized) wmUnminimize(ax);
        CGRect now;
        if (!wmBounds(ax, &now)) return wmFail(@"window_readback_unavailable", YES);
        if (![wmState(ax, now) isEqualToString:@"maximized"] && !wmPressZoom(ax)) return wmFail(@"window_not_maximizable", minimized);
    } else if ([action isEqualToString:@"window_restore"]) {
        if (minimized) wmUnminimize(ax);
        if (full) {
            AXUIElementSetAttributeValue(ax, CFSTR("AXFullScreen"), kCFBooleanFalse);
        } else {
            CGRect now;
            if (!wmBounds(ax, &now)) return wmFail(@"window_readback_unavailable", minimized);
            if ([wmState(ax, now) isEqualToString:@"maximized"] && !wmPressZoom(ax)) return wmFail(@"window_not_maximizable", minimized);
        }
    } else {
        BOOL move = [action isEqualToString:@"window_move"];
        if (minimized) return wmFail(@"window_minimized", NO);
        if (maximized || full) return wmFail(@"window_maximized", NO);
        if (move) {
            if (!wmSettable(ax, kAXPositionAttribute)) return wmFail(@"window_not_movable", NO);
            *pos = CGPointMake([request[@"x"] doubleValue], [request[@"y"] doubleValue]); *checkPos = YES;
            if (!wmSetPoint(ax, *pos)) return wmFail(@"window_position_call_failed", YES);
        } else {
            if (!wmSettable(ax, kAXSizeAttribute)) return wmFail(@"window_not_resizable", NO);
            *size = CGSizeMake([request[@"width"] doubleValue], [request[@"height"] doubleValue]); *checkSize = YES;
            if (!wmSetSize(ax, *size)) return wmFail(@"window_position_call_failed", YES);
        }
    }
    return nil;
}

NSDictionary *cu_mac_window_manage(NSDictionary *request) {
    if (!AXIsProcessTrusted()) return wmFail(@"accessibility_permission_required", NO);
    NSString *action = request[@"action"];
    NSDictionary *window = cu_mac_window_for_id(request[@"window_id"]);
    if (!window) return wmFail(@"window_stale_or_invalid", NO);
    BOOL mutates = ![action isEqualToString:@"window_rect"];
    NSDictionary *expected = request[@"expected_bounds"];
    if (mutates && (!expected || ![expected isEqual:window[@"bounds"]])) return wmFail(@"window_geometry_changed", NO);
    NSString *cause = nil;
    AXUIElementRef ax = cu_mac_ax_window(window, &cause);
    if (!ax) return wmFail(cu_mac_cause(cause), NO);
    CGRect b;
    if (!wmBounds(ax, &b)) { CFRelease(ax); return wmFail(@"window_readback_unavailable", NO); }
    if (mutates) {
        NSString *want = nil; CGPoint pos = CGPointZero; CGSize size = CGSizeZero; BOOL checkPos = NO, checkSize = NO;
        NSDictionary *failure = wmRun(action, request, ax, wmState(ax, b), &want, &pos, &checkPos, &size, &checkSize);
        if (failure) { CFRelease(ax); return failure; }
        wmWait(ax, want, checkPos, pos, checkSize, size);
    }
    if (!wmBounds(ax, &b)) { CFRelease(ax); return wmFail(@"window_readback_unavailable", mutates); }
    NSMutableDictionary *actual = [(cu_mac_window_for_id(window[@"id"]) ?: window) mutableCopy];
    actual[@"bounds"] = @{@"x":@((int)lround(b.origin.x)), @"y":@((int)lround(b.origin.y)), @"width":@((int)lround(b.size.width)), @"height":@((int)lround(b.size.height))};
    actual[@"state"] = wmState(ax, b);
    CFRelease(ax);
    return @{@"ok":@YES, @"window":actual, @"effect_possible":@(mutates)};
}
