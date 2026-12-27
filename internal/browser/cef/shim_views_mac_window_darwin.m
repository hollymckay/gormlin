//go:build darwin

#import <AppKit/AppKit.h>
#include <pthread.h>
#include <stdint.h>
#include "shim_views_private.h"
#include "shim_mac_key_route.h"
#include "shim_mac_mirror.h"
#include "shim_presentation_mac.h"

extern void goCefLiveResizeEvent(int kind, unsigned long long gesture_id,
                                 int in_live_resize, double width_points,
                                 double height_points,
                                 unsigned long long bounds_count,
                                 unsigned long long thread_id);

enum {
  GORMLIN_LIVE_RESIZE_BEGIN = 1,
  GORMLIN_LIVE_RESIZE_PROGRESS = 2,
  GORMLIN_LIVE_RESIZE_END = 3
};

#if __has_feature(objc_arc)
#define GORMLIN_WINDOW_IDENTITY(value) ((__bridge void*)(value))
#else
#define GORMLIN_WINDOW_IDENTITY(value) ((void*)(value))
#endif

/* The identity is a non-owning C pointer so instrumentation cannot retain the
 * CEF-owned NSWindow. Notifications are filtered against the current shell. */
static void* g_live_resize_window_identity;
static unsigned long long g_live_resize_gesture_id;
static unsigned long long g_live_resize_bounds_count;
static BOOL g_live_resize_active;

static void report_live_resize(int kind, NSWindow* window) {
  uint64_t thread_id = 0;
  pthread_threadid_np(NULL, &thread_id);
  NSRect frame = [window frame];
  goCefLiveResizeEvent(kind, g_live_resize_gesture_id,
      [window inLiveResize] ? 1 : 0, frame.size.width, frame.size.height,
      g_live_resize_bounds_count, (unsigned long long)thread_id);
}

@interface GormlinLiveResizeObserver : NSObject
- (void)willStartLiveResize:(NSNotification*)notification;
- (void)didResize:(NSNotification*)notification;
- (void)didEndLiveResize:(NSNotification*)notification;
- (void)didChangeBacking:(NSNotification*)notification;
@end

@implementation GormlinLiveResizeObserver
- (void)willStartLiveResize:(NSNotification*)notification {
  NSWindow* window = [notification object];
  if (GORMLIN_WINDOW_IDENTITY(window) != g_live_resize_window_identity) return;
  g_live_resize_gesture_id++;
  g_live_resize_bounds_count = 0;
  g_live_resize_active = YES;
  report_live_resize(GORMLIN_LIVE_RESIZE_BEGIN, window);
}
- (void)didResize:(NSNotification*)notification {
  NSWindow* window = [notification object];
  if (GORMLIN_WINDOW_IDENTITY(window) != g_live_resize_window_identity || !g_live_resize_active) return;
  g_live_resize_bounds_count++;
  report_live_resize(GORMLIN_LIVE_RESIZE_PROGRESS, window);
}
- (void)didEndLiveResize:(NSNotification*)notification {
  NSWindow* window = [notification object];
  if (GORMLIN_WINDOW_IDENTITY(window) != g_live_resize_window_identity || !g_live_resize_active) return;
  report_live_resize(GORMLIN_LIVE_RESIZE_END, window);
  g_live_resize_active = NO;
}
/* The shell moved to a screen with another scale: the page is laid out again. */
- (void)didChangeBacking:(NSNotification*)notification {
  NSWindow* window = [notification object];
  if (GORMLIN_WINDOW_IDENTITY(window) != g_live_resize_window_identity) return;
  double was = [[[notification userInfo] objectForKey:NSBackingPropertyOldScaleFactorKey] doubleValue];
  if (was == [window backingScaleFactor]) return;
  NSLog(@"[gormlin cef mac window] backing_scale_changed was=%.2f now=%.2f stage_remeasure=requested",
        was, [window backingScaleFactor]);
  shim_mac_request_stage_rect();
}
@end

static void install_live_resize_observer(void) {
  static GormlinLiveResizeObserver* observer;
  if (observer != nil) return;
  observer = [[GormlinLiveResizeObserver alloc] init];
  NSNotificationCenter* center = [NSNotificationCenter defaultCenter];
  [center addObserver:observer selector:@selector(willStartLiveResize:)
                 name:NSWindowWillStartLiveResizeNotification object:nil];
  [center addObserver:observer selector:@selector(didResize:)
                 name:NSWindowDidResizeNotification object:nil];
  [center addObserver:observer selector:@selector(didEndLiveResize:)
                 name:NSWindowDidEndLiveResizeNotification object:nil];
  [center addObserver:observer selector:@selector(didChangeBacking:)
                 name:NSWindowDidChangeBackingPropertiesNotification object:nil];
}

static int CEF_CALLBACK with_standard_window_buttons(
    cef_window_delegate_t* self, cef_window_t* window) {
  (void)self;
  (void)window;
  if (window) window->base.base.base.release(&window->base.base.base);
  return 1;
}

static NSWindow* native_window(cef_window_t* window) {
  if (window == NULL || window->get_window_handle == NULL) return nil;
  NSView* view = (NSView*)window->get_window_handle(window);
  return view != nil ? [view window] : nil;
}

/* shim_views.c intercepts on_window_created and invokes this hook with a
 * borrowed window. Only that outer engine callback consumes its transfer. */
static void CEF_CALLBACK window_created(cef_window_delegate_t* self,
                                         cef_window_t* window) {
  (void)self;
  /* Replace the app-init key monitor so it is the newest once CEF's window
   * and its own observers exist. */
  shim_mac_key_route_reinstall(2);
  NSWindow* native = native_window(window);
  if (native == nil) {
    NSLog(@"[gormlin cef mac window] created native_window=missing");
    return;
  }
  /* Gormlin has one theme, dark (color-scheme in frontend/src/tokens/colors.css).
   * Set on the app, so the menus and dialogs of the window follow it too. */
  [NSApp setAppearance:[NSAppearance appearanceNamed:NSAppearanceNameDarkAqua]];
  g_live_resize_window_identity = GORMLIN_WINDOW_IDENTITY(native);
  install_live_resize_observer();
  NSButton* close = [native standardWindowButton:NSWindowCloseButton];
  NSButton* minimize = [native standardWindowButton:NSWindowMiniaturizeButton];
  NSButton* zoom = [native standardWindowButton:NSWindowZoomButton];
  NSLog(@"[gormlin cef mac window] created style_mask=%lu titlebar=%d controls(close=%d/%d minimize=%d/%d zoom=%d/%d) fullscreen_capable=%d appearance=%@",
        (unsigned long)[native styleMask],
        ([native styleMask] & NSWindowStyleMaskTitled) != 0,
        close != nil && ![close isHidden], close != nil && [close isEnabled],
        minimize != nil && ![minimize isHidden], minimize != nil && [minimize isEnabled],
        zoom != nil && ![zoom isHidden], zoom != nil && [zoom isEnabled],
        ([native collectionBehavior] & NSWindowCollectionBehaviorFullScreenPrimary) != 0,
        [[native effectiveAppearance] name]);
}

static void CEF_CALLBACK fullscreen_transition(
    cef_window_delegate_t* self, cef_window_t* window, int completed) {
  NSWindow* native = native_window(window);
  (void)self;
  NSLog(@"[gormlin cef mac window] fullscreen_transition completed=%d cef_fullscreen=%d native_fullscreen=%d stage_remeasure=%s key_window=%ld app_active=%d",
        completed, window != NULL && window->is_fullscreen != NULL &&
            window->is_fullscreen(window),
        native != nil &&
            ([native styleMask] & NSWindowStyleMaskFullScreen) != 0,
        completed ? "requested" : "after_completion",
        (long)[[NSApp keyWindow] windowNumber], [NSApp isActive]);
  if (completed) {
    /* The stage can keep its size while the window under it moved. */
    shim_mac_request_stage_rect();
    /* A page that had the keyboard and was laid out anew on the way leaves no
     * window with it, and the next click in the page only activated it. */
    if ([NSApp isActive] && [NSApp keyWindow] == nil) shim_mac_shell_take_key("fullscreen_no_key_window");
  }
  if (window) window->base.base.base.release(&window->base.base.base);
}

void shim_mac_live_resize_window_destroyed(void) {
  g_live_resize_window_identity = NULL;
  g_live_resize_active = NO;
  shim_mac_mirror_shell_destroyed();
}

void shim_mac_views_install_window_callbacks(cef_window_delegate_t* delegate) {
  if (delegate == NULL) return;
  delegate->with_standard_window_buttons = with_standard_window_buttons;
  delegate->on_window_created = window_created;
  delegate->on_window_fullscreen_transition = fullscreen_transition;
}
