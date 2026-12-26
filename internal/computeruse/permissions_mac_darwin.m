//go:build darwin && cgo

#import <AppKit/AppKit.h>
#import <ApplicationServices/ApplicationServices.h>
#import <CoreGraphics/CoreGraphics.h>
#import "permissions_mac.h"

// Gormlin shows its own window for the macOS permissions computer use needs (project lead, 2026-11-10).
// Asking macOS for all of them at launch showed one dialog out of three: the requests reached
// macOS within 80 ms of each other and it presented the first, and Gormlin's window then opened
// over it. Here each row has its own button, the button opens that list in System Settings in
// front of Gormlin, and the row turns to "Granted" when the switch is on.
// This file is built without ARC, like every Gormlin .m file.

#define CU_PERM_ROWS 3

static NSString *const cuPermName[CU_PERM_ROWS] = {@"Screen Recording", @"Accessibility", @"Input Monitoring"};
static NSString *const cuPermWhy[CU_PERM_ROWS] = {
  @"Lets Gormlin take a picture of a window when the agent asks for a screenshot.",
  @"Lets Gormlin read what is in a window, and click and type in it.",
  @"Lets you stop computer use at once by pressing Escape."};
static NSString *const cuPermPane[CU_PERM_ROWS] = {@"Privacy_ScreenCapture", @"Privacy_Accessibility", @"Privacy_ListenEvent"};

static NSWindow *cuPermWindow = nil;
static NSTextField *cuPermState[CU_PERM_ROWS];
static NSButton *cuPermGrant[CU_PERM_ROWS];
static NSTextField *cuPermFooter = nil;
static id cuPermTarget = nil;
static volatile int cuPermOpen = 0;
static volatile int cuPermLater = 0;       // the person closed the window or chose "Not now"
static volatile int cuPermScreenAsked = 0; // the person opened the Screen Recording list

int cu_mac_permissions(int list_screen_recording) {
  int granted = 0;
  // macOS lists an app under Screen Recording only after a process of that app asks for it and
  // the system's warning agent answers by writing a switched-off row. After the old row is reset
  // there is none, and one request is not always answered (2026-11-11: the request made from the
  // button got no row, so Gormlin was missing from the list). This runs in a fresh process every
  // two seconds while the permissions window is open, so the request repeats until the row
  // exists. It also brings up the system's own prompt, so it is made only after the person asked
  // for that list. Accessibility is listed the same way by AXIsProcessTrusted below, without one.
  if (CGPreflightScreenCaptureAccess()) granted |= CU_PERM_SCREEN_RECORDING;
  else if (list_screen_recording) CGRequestScreenCaptureAccess();
  // Clicking and typing need both; both are the one Accessibility switch.
  if (AXIsProcessTrusted() && CGPreflightPostEventAccess()) granted |= CU_PERM_ACCESSIBILITY;
  if (CGPreflightListenEventAccess()) granted |= CU_PERM_INPUT_MONITORING;
  return granted;
}

char *cu_mac_bundle_identifier(void) {
  @autoreleasepool {
    NSString *identifier = [[NSBundle mainBundle] bundleIdentifier];
    return identifier.length ? strdup(identifier.UTF8String) : NULL;
  }
}

@interface CUPermissionTarget : NSObject <NSWindowDelegate>
- (void)grant:(NSButton *)sender;
- (void)later:(id)sender;
@end

@implementation CUPermissionTarget
// The request makes macOS list Gormlin under that permission; one request per click, so macOS
// never has two to choose between. Gormlin then opens the list itself, so reaching the switch
// does not depend on where macOS puts its own dialog.
- (void)grant:(NSButton *)sender {
  NSInteger row = sender.tag;
  if (row < 0 || row >= CU_PERM_ROWS) return;
  if (row == 0) { cuPermScreenAsked = 1; CGRequestScreenCaptureAccess(); }
  else if (row == 2) CGRequestListenEventAccess();
  else if (AXIsProcessTrusted()) CGRequestPostEventAccess();
  else AXIsProcessTrustedWithOptions((CFDictionaryRef)@{(id)kAXTrustedCheckOptionPrompt: @YES});
  NSString *address = [@"x-apple.systempreferences:com.apple.preference.security?" stringByAppendingString:cuPermPane[row]];
  [[NSWorkspace sharedWorkspace] openURL:[NSURL URLWithString:address]];
}
- (void)later:(id)sender {
  (void)sender;
  cuPermLater = 1;
  [cuPermWindow.parentWindow removeChildWindow:cuPermWindow];
  [cuPermWindow close];
}
- (BOOL)windowShouldClose:(NSWindow *)sender { (void)sender; cuPermLater = 1; return YES; } // the close button; not -close
- (void)windowWillClose:(NSNotification *)notification { (void)notification; cuPermOpen = 0; }
@end

static NSTextField *cuPermLabel(NSString *text, BOOL bold, CGFloat width) {
  NSTextField *label = [NSTextField wrappingLabelWithString:text];
  if (bold) label.font = [NSFont boldSystemFontOfSize:[NSFont systemFontSize]];
  label.preferredMaxLayoutWidth = width;
  label.selectable = NO;
  return label;
}

// Writes each row's state as words, hides the button of a granted row, and makes Return press
// the first row still missing.
static void cuPermApply(int granted) {
  NSButton *next = nil;
  for (int row = 0; row < CU_PERM_ROWS; row++) {
    BOOL ok = (granted & (1 << row)) != 0;
    cuPermState[row].stringValue = ok ? @"Granted" : @"Not granted yet";
    cuPermGrant[row].hidden = ok;
    cuPermGrant[row].keyEquivalent = @"";
    if (!ok && !next) next = cuPermGrant[row];
  }
  if (next) next.keyEquivalent = @"\r";
  cuPermFooter.stringValue = next ? @"Gormlin updates this list as you switch each one on."
                                  : @"All three are on. Computer use is ready.";
}

static void cuPermBuild(int granted) {
  cuPermTarget = [[CUPermissionTarget alloc] init];
  NSMutableArray *rows = [NSMutableArray array];
  for (int row = 0; row < CU_PERM_ROWS; row++) {
    NSStackView *text = [NSStackView stackViewWithViews:@[cuPermLabel(cuPermName[row], YES, 340), cuPermLabel(cuPermWhy[row], NO, 340)]];
    text.orientation = NSUserInterfaceLayoutOrientationVertical;
    text.alignment = NSLayoutAttributeLeading;
    text.spacing = 2;
    cuPermState[row] = cuPermLabel(@"", NO, 120);
    NSString *title = [NSString stringWithFormat:@"Open %@ settings", cuPermName[row]];
    cuPermGrant[row] = [NSButton buttonWithTitle:title target:cuPermTarget action:@selector(grant:)];
    cuPermGrant[row].tag = row;
    [rows addObject:@[text, cuPermState[row], cuPermGrant[row]]];
  }
  NSGridView *grid = [NSGridView gridViewWithViews:rows];
  grid.rowSpacing = 14;
  grid.columnSpacing = 16;
  grid.yPlacement = NSGridCellPlacementCenter;
  NSTextField *intro = cuPermLabel(@"Computer use needs three macOS permissions. Open each list below and switch Gormlin on.", NO, 640);
  cuPermFooter = cuPermLabel(@"", NO, 480);
  NSButton *later = [NSButton buttonWithTitle:@"Not now" target:cuPermTarget action:@selector(later:)];
  later.keyEquivalent = @"\033";
  NSStackView *bottom = [NSStackView stackViewWithViews:@[cuPermFooter, later]];
  bottom.distribution = NSStackViewDistributionEqualSpacing;
  NSStackView *content = [NSStackView stackViewWithViews:@[intro, grid, bottom]];
  content.orientation = NSUserInterfaceLayoutOrientationVertical;
  content.alignment = NSLayoutAttributeLeading;
  content.spacing = 18;
  content.edgeInsets = NSEdgeInsetsMake(20, 20, 20, 20);
  [bottom.widthAnchor constraintEqualToAnchor:grid.widthAnchor].active = YES;
  cuPermWindow = [[NSWindow alloc] initWithContentRect:NSMakeRect(0, 0, 700, 300)
                                             styleMask:NSWindowStyleMaskTitled | NSWindowStyleMaskClosable
                                               backing:NSBackingStoreBuffered defer:NO];
  cuPermWindow.title = @"Gormlin needs macOS permissions";
  cuPermWindow.releasedWhenClosed = NO;
  cuPermWindow.delegate = cuPermTarget;
  cuPermWindow.contentView = content;
  cuPermApply(granted);
  [cuPermWindow setContentSize:content.fittingSize]; // after the texts: they decide how wide the rows are
}

// Shows the window above Gormlin's main window once that window exists: a child window stays in
// front of its parent and still goes behind System Settings when the operator is working there.
static void cuPermShow(int granted, int attempt) {
  if (cuPermWindow || !cuPermOpen) return;
  NSWindow *parent = nil;
  for (NSWindow *window in [NSApp windows]) {
    if ([window isVisible] && [window canBecomeMainWindow] && !window.parentWindow) { parent = window; break; } // a web page has a window of its own
  }
  if (!parent && attempt < 30) { // the main window is still opening: look again each second, 30 times
    dispatch_after(dispatch_time(DISPATCH_TIME_NOW, NSEC_PER_SEC), dispatch_get_main_queue(), ^{ cuPermShow(granted, attempt + 1); });
    return;
  }
  cuPermBuild(granted);
  if (parent) {
    NSRect frame = parent.frame, own = cuPermWindow.frame;
    [cuPermWindow setFrameOrigin:NSMakePoint(NSMidX(frame) - own.size.width / 2, NSMidY(frame) - own.size.height / 2)];
    [parent addChildWindow:cuPermWindow ordered:NSWindowAbove];
  } else {
    [cuPermWindow center];
  }
  [NSApp activateIgnoringOtherApps:YES];
  [cuPermWindow makeKeyAndOrderFront:nil];
}

void cu_mac_permission_window_show(int granted) {
  cuPermOpen = 1;
  dispatch_async(dispatch_get_main_queue(), ^{ @autoreleasepool { cuPermShow(granted, 0); } });
}

void cu_mac_permission_window_update(int granted) {
  dispatch_async(dispatch_get_main_queue(), ^{ @autoreleasepool { if (cuPermWindow && cuPermOpen) cuPermApply(granted); } });
}

void cu_mac_permission_window_close(void) {
  dispatch_async(dispatch_get_main_queue(), ^{
    if (!cuPermWindow) { cuPermOpen = 0; return; }
    [cuPermWindow.parentWindow removeChildWindow:cuPermWindow];
    [cuPermWindow close];
  });
}

int cu_mac_permission_window_open(void) { return cuPermOpen; }
int cu_mac_permission_later(void) { return cuPermLater; }
int cu_mac_permission_screen_asked(void) { return cuPermScreenAsked; }
