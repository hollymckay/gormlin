//go:build darwin

#import <AppKit/AppKit.h>
#import <CoreFoundation/CoreFoundation.h>
#include "shim_views_private.h"
#include "shim_presentation_mac.h"
#include "shim_mac_key_route.h"

void shim_mac_menu_install(void);                      /* shim_mac_menu_darwin.m */
void shim_mac_attention_report(int requested, int critical, int active,
                               long request);          /* shim_mac_attention_darwin.m */
void shim_mac_launch_state_report(const char* when);  /* shim_mac_attention_darwin.m */

/* CEF Views puts the shell and content in one native window. The active
 * content overlay, when present, owns physical input; otherwise the shell
 * BrowserView does. Do not guess when more than one overlay is visible. */
static int activeBrowserHandle(void) {
  int focused = shim_mac_content_focused();
  return focused != 0 ? focused : g_shell_handle;
}

/* The AppKit responder action is preferred. Some CEF Views native responders
 * do not implement paste:, although Chromium's focused frame can paste. This
 * is the same CEF edit command as the context menu, not synthetic DOM input. */
static int pasteFocusedCEFFrame(int* selectedHandle) {
  int handle = activeBrowserHandle();
  cef_browser_t* browser = shim_table_get(handle);
  cef_view_t* view;
  cef_frame_t* frame;
  int handled = 0;
  if (browser == NULL || handle <= 0 ||
      browser->get_focused_frame == NULL)
    return 0;
  if (shim_mac_content_is_handle(handle)) {
    if (shim_views_input_enabled(handle) != 1) return 0;
    view = NULL;
  } else {
    if (!shim_slot_get(handle)->view) return 0;
    view = &shim_slot_get(handle)->view->base;
  }
  if (view && (view->is_drawn == NULL || !view->is_drawn(view) ||
      view->is_enabled == NULL || !view->is_enabled(view))) return 0;
  frame = browser->get_focused_frame(browser);
  if (frame == NULL) return 0;
  if (frame->is_valid != NULL && frame->is_valid(frame) &&
      frame->is_focused != NULL && frame->is_focused(frame) &&
      frame->paste != NULL) {
    frame->paste(frame);
    handled = 1;
    if (selectedHandle != NULL) *selectedHandle = handle;
  }
  frame->base.release(&frame->base);
  return handled;
}

static BOOL cefWindowIsKey(NSApplication* app) {
  /* A page window keyed by a click is as good as the shell for paste. */
  if (shim_mac_page_window_is_key()) return YES;
  if (g_window == NULL || g_window->get_window_handle == NULL) return NO;
  /* CEF's macOS window handle is an NSView*, not an NSWindow*. */
  NSView* nativeView = (NSView*)g_window->get_window_handle(g_window);
  return nativeView != nil && [nativeView window] == [app keyWindow];
}

/* CefAppProtocol is Objective-C and CEF's C API does not expose its header.
 * These are the selectors CEF asks NSApp for when dispatching native events. */
@interface GormlinApplication : NSApplication <NSApplicationDelegate> {
  BOOL handlingSendEvent_;
  BOOL terminationRequested_;
}
- (BOOL)isHandlingSendEvent;
- (void)setHandlingSendEvent:(BOOL)value;
- (void)requestApplicationQuit;
- (void)completeApplicationQuit:(BOOL)success;
- (void)cancelTerminate:(id)sender;
- (void)tryToTerminateApplication:(id)sender;
@end

@implementation GormlinApplication
/* A Dock bounce is an attention request (Chromium asks for one for a page
 * dialog or download in a window that is not active). Each request and
 * cancel is a receipt; AppKit's own answer is unchanged. */
- (NSInteger)requestUserAttention:(NSRequestUserAttentionType)requestType {
  NSInteger request = [super requestUserAttention:requestType];
  shim_mac_attention_report(1, requestType == NSCriticalRequest, [self isActive], (long)request);
  return request;
}
- (void)cancelUserAttentionRequest:(NSInteger)request {
  [super cancelUserAttentionRequest:request];
  shim_mac_attention_report(0, 0, [self isActive], (long)request);
}
- (BOOL)isHandlingSendEvent { return handlingSendEvent_; }
- (void)setHandlingSendEvent:(BOOL)value { handlingSendEvent_ = value; }
- (void)requestApplicationQuit {
  terminationRequested_ = YES; /* asked again while closing: the host counts the presses */
  NSLog(@"[gormlin cef mac app] termination requested source=appkit");
  goCefApplicationQuitRequested();
}
- (void)completeApplicationQuit:(BOOL)success {
  if (!terminationRequested_) return;
  if (!success) {
    NSLog(@"[gormlin cef mac app] termination completion failed; app remains active");
    terminationRequested_ = NO;
    return;
  }
  NSLog(@"[gormlin cef mac app] termination completion accepted");
  /* The owning main loop returns only after durable and native shutdown.
   * There is no AppKit deferred-termination loop to reply to. */
}
/* Chrome-style CEF sends this to NSApp when a page prompt (beforeunload
 * "Leave site?") cancels a quit it was asked to confirm. Without it the
 * unrecognized selector terminates the process. Reset the pending-quit state
 * so the app stays fully usable and a later quit starts a fresh request. */
- (void)cancelTerminate:(id)sender {
  (void)sender;
  BOOL was = terminationRequested_;
  terminationRequested_ = NO;
  NSLog(@"[gormlin cef mac app] termination cancelled by page prompt pending_quit_was=%d app remains active",
        was ? 1 : 0);
  goCefApplicationQuitCancelled(was ? 1 : 0);
}
/* Chromium asks NSApp to run its quit-confirmation path (beforeunload
 * handlers) first; Gormlin's ordered shutdown is that path, so this is the
 * same request as terminate:. */
- (void)tryToTerminateApplication:(id)sender {
  (void)sender;
  [self requestApplicationQuit];
}
- (void)sendEvent:(NSEvent*)event {
  BOOL prior = handlingSendEvent_;
  handlingSendEvent_ = YES;
  if (!shim_mac_key_is_quit(event))
    shim_mac_key_route_report(event, SHIM_MAC_KEY_STAGE_SEND_EVENT, 0);
  /* CEF's native browser view can consume the key-down before AppKit resolves
   * the Edit menu key equivalent. The menu item's paste: action itself works
   * when clicked, so route Command-V through the current responder chain at
   * the application boundary. This keeps clipboard access in CEF/the focused
   * native view and does not synthesize page JavaScript input. */
  if ([event type] == NSEventTypeKeyDown &&
      ([event modifierFlags] & NSEventModifierFlagCommand) != 0 &&
      ([event modifierFlags] & (NSEventModifierFlagControl |
                                NSEventModifierFlagOption |
                                NSEventModifierFlagShift)) == 0 &&
      [[[event charactersIgnoringModifiers] lowercaseString] isEqualToString:@"v"]) {
    BOOL handled = [self sendAction:@selector(paste:) to:nil from:nil];
    int browserHandle = 0;
    const char* route = handled ? "appkit_responder" : "unhandled";
    if (!handled && cefWindowIsKey(self)) {
      handled = pasteFocusedCEFFrame(&browserHandle) != 0;
      if (handled) route = "cef_focused_frame";
    }
    NSLog(@"[gormlin cef mac keyboard] command-v route=%s browser_handle=%d first_responder=%@",
          route, browserHandle,
          [[[[self keyWindow] firstResponder] class] description] ?: @"none");
    if (handled) {
      handlingSendEvent_ = prior;
      return;
    }
  }
  /* Same CEF consumption problem for Command-Q: the Quit menu item carries the
   * key equivalent and works when clicked, but a real Command-Q keypress never
   * reaches the menu while the browser view is first responder. Offer it to
   * the main menu here so terminate: runs Gormlin's ordered shutdown. The
   * early local monitor (shim_mac_key_route_darwin.m) normally acts first. */
  if (shim_mac_key_is_quit(event)) {
    BOOL handled = [[self mainMenu] performKeyEquivalent:event];
    shim_mac_key_route_report(event, SHIM_MAC_KEY_STAGE_SEND_EVENT, handled ? 1 : 0);
    if (handled) {
      handlingSendEvent_ = prior;
      return;
    }
  }
  [super sendEvent:event];
  handlingSendEvent_ = prior;
}
/* The default implementation calls exit(0), skipping CefShutdown. Gormlin's
 * normal close path owns process teardown. */
- (void)accessibilitySetValue:(id)value forAttribute:(NSString*)attribute {
  if (([attribute isEqualToString:@"AXEnhancedUserInterface"] ||
       [attribute isEqualToString:@"AXManualAccessibility"]) && [value boolValue])
    shim_mac_accessibility_enable([attribute UTF8String]);
  [super accessibilitySetValue:value forAttribute:attribute];
}
- (void)terminate:(id)sender {
  (void)sender;
  /* CEF's macOS entry point redirects every orderly Quit here, including
   * Dock/Activity Monitor/logout requests. The default implementation plus
   * NSTerminateLater runs a nested AppKit event loop. That strands our
   * Go-owned CEF pump, so BeforeClose and native shutdown can never finish.
   * Request the ordered shutdown and RETURN to the owning pump instead. */
  [self requestApplicationQuit];
}
@end

int shim_mac_app_init(void) {
  @autoreleasepool {
    [GormlinApplication sharedApplication];
    if (![NSApp isKindOfClass:[GormlinApplication class]]) return 0;
    GormlinApplication* app = (GormlinApplication*)NSApp;
    [NSApp setDelegate:app];
    shim_mac_menu_install(); /* shim_mac_menu_darwin.m */
    /* Before CEF initializes, so this monitor is offered key-downs first. */
    shim_mac_key_route_install();
    return [NSApp mainMenu] != nil ? 1 : 0;
  }
}

void shim_mac_app_termination_complete(int success) {
  @autoreleasepool {
    if (![NSThread isMainThread] ||
        ![NSApp isKindOfClass:[GormlinApplication class]]) return;
    [(GormlinApplication*)NSApp completeApplicationQuit:success != 0];
  }
}

void shim_mac_request_application_quit(void) {
  @autoreleasepool {
    if (![NSThread isMainThread] ||
        ![NSApp isKindOfClass:[GormlinApplication class]]) return;
    [(GormlinApplication*)NSApp requestApplicationQuit];
  }
}

void shim_mac_app_activate(void) {
  @autoreleasepool {
    [NSApp setActivationPolicy:NSApplicationActivationPolicyRegular];
    [NSApp finishLaunching];
    [NSApp activateIgnoringOtherApps:YES];
    shim_mac_launch_state_report("after_finish_launching");
  }
}
/* shim_mac_pump_events lives in shim_mac_event_pump_darwin.m. */
