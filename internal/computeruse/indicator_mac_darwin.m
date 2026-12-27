//go:build darwin && cgo

#import <AppKit/AppKit.h>
#import <ApplicationServices/ApplicationServices.h>
#import <CoreFoundation/CoreFoundation.h>
#include <errno.h>
#include <pthread.h>
#include <stdint.h>
#include <time.h>
#include "native_mac.h"
#include "indicator_mac.h"
#include "_cgo_export.h"

@interface CUStopPanel : NSPanel
@end
@implementation CUStopPanel
- (BOOL)canBecomeKeyWindow { return YES; }
- (BOOL)canBecomeMainWindow { return NO; }
- (void)cuComputerUseStop:(id)sender { (void)sender; goMacIndicatorStop("operator_stop"); }
@end

static CUStopPanel *cuPanel;
static NSTextField *cuContent;
static NSTextField *cuDetail;
static NSTextField *cuHint;
static BOOL cuVisible;
static BOOL cuEscapeActive;
static const char *cuEscapeCause;
static pthread_t cuEscapeThread;
static BOOL cuEscapeThreadStarted;
static CFRunLoopRef cuEscapeRunLoop;
static pthread_mutex_t cuEscapeMutex = PTHREAD_MUTEX_INITIALIZER;
static pthread_cond_t cuEscapeCondition = PTHREAD_COND_INITIALIZER;
static BOOL cuEscapeReady;
static BOOL cuEscapeExited;
static BOOL cuEscapeStopRequested;
static const char *cuEscapeCause;

static struct timespec cuDeadline(int milliseconds) {
  struct timespec deadline;
  clock_gettime(CLOCK_REALTIME, &deadline);
  deadline.tv_sec += milliseconds / 1000;
  deadline.tv_nsec += (long)(milliseconds % 1000) * 1000000L;
  if (deadline.tv_nsec >= 1000000000L) { deadline.tv_sec++; deadline.tv_nsec -= 1000000000L; }
  return deadline;
}

static void cuEscapeSignal(BOOL ready, BOOL exited, const char *cause) {
  pthread_mutex_lock(&cuEscapeMutex);
  if (ready) cuEscapeReady = YES;
  if (exited) cuEscapeExited = YES;
  if (cause != NULL) cuEscapeCause = cause;
  pthread_cond_broadcast(&cuEscapeCondition);
  pthread_mutex_unlock(&cuEscapeMutex);
}

static void cuEscapeReadyInsideRun(CFRunLoopRef loop) {
  pthread_mutex_lock(&cuEscapeMutex);
  cuEscapeReady = YES;
  BOOL stopRequested = cuEscapeStopRequested;
  pthread_cond_broadcast(&cuEscapeCondition);
  pthread_mutex_unlock(&cuEscapeMutex);
  if (stopRequested) CFRunLoopStop(loop);
}

static int cuStopEscapeListener(const char **cause);

static void cuOnAppKitThread(dispatch_block_t block) {
  if ([NSThread isMainThread]) block();
  else dispatch_sync(dispatch_get_main_queue(), block);
}

static CGEventRef cuEscapeEvent(CGEventTapProxy proxy, CGEventType type, CGEventRef event, void *context) {
  (void)proxy; (void)context;
  if (type == kCGEventTapDisabledByTimeout || type == kCGEventTapDisabledByUserInput) {
    goMacIndicatorStop("escape_listener_disabled");
    return event;
  }
  if (type == kCGEventKeyDown && CGEventGetIntegerValueField(event, kCGKeyboardEventKeycode) == 53 &&
      CGEventGetIntegerValueField(event, kCGEventSourceUserData) != CU_INPUT_MARKER) {
    goMacIndicatorStop("operator_escape");
  }
  return event;
}

static void *cuEscapeListener(void *unused) {
  (void)unused;
  @autoreleasepool {
    CGEventMask mask = CGEventMaskBit(kCGEventKeyDown);
    CFMachPortRef tap = CGEventTapCreate(kCGHIDEventTap, kCGHeadInsertEventTap, kCGEventTapOptionListenOnly,
        mask, cuEscapeEvent, NULL);
    if (tap == NULL) {
      cuEscapeSignal(YES, YES, "escape_listener_unavailable");
      return NULL;
    }
    CFRunLoopSourceRef source = CFMachPortCreateRunLoopSource(kCFAllocatorDefault, tap, 0);
    if (source == NULL) {
      CFMachPortInvalidate(tap); CFRelease(tap);
      cuEscapeSignal(YES, YES, "escape_listener_unavailable");
      return NULL;
    }
    CFRunLoopRef loop = CFRunLoopGetCurrent();
    CFRetain(loop);
    pthread_mutex_lock(&cuEscapeMutex);
    cuEscapeRunLoop = loop;
    BOOL stopRequested = cuEscapeStopRequested;
    pthread_mutex_unlock(&cuEscapeMutex);
    CFRunLoopAddSource(loop, source, kCFRunLoopCommonModes);
    if (stopRequested) {
      CFRunLoopRemoveSource(loop, source, kCFRunLoopCommonModes);
    } else {
      // Publish readiness from inside Run. A caller cannot stop the loop
      // before it starts and then join a thread that enters Run afterward.
      CFRunLoopPerformBlock(loop, kCFRunLoopCommonModes, ^{ cuEscapeReadyInsideRun(loop); });
      CFRunLoopWakeUp(loop);
      CFRunLoopRun();
      CFRunLoopRemoveSource(loop, source, kCFRunLoopCommonModes);
    }
    CFMachPortInvalidate(tap);
    CFRelease(source); CFRelease(tap);
    pthread_mutex_lock(&cuEscapeMutex);
    cuEscapeRunLoop = NULL;
    pthread_mutex_unlock(&cuEscapeMutex);
    CFRelease(loop);
  }
  cuEscapeSignal(YES, YES, NULL);
  return NULL;
}

static int cuStartEscapeListener(const char **cause) {
  // Only looks: the request to macOS is made by the permissions window's Input Monitoring button,
  // so the person sees one question at a time. Without it the indicator shows without Escape.
  if (!CGPreflightListenEventAccess()) {
    *cause = "escape_listener_permission_missing";
    return 0;
  }
  pthread_mutex_lock(&cuEscapeMutex);
  if (cuEscapeThreadStarted) {
    if (cuEscapeExited) {
      pthread_t finished = cuEscapeThread;
      pthread_mutex_unlock(&cuEscapeMutex);
      pthread_join(finished, NULL);
      pthread_mutex_lock(&cuEscapeMutex);
      cuEscapeThreadStarted = NO;
      cuEscapeRunLoop = NULL;
    } else {
      pthread_mutex_unlock(&cuEscapeMutex);
      *cause = "escape_listener_cleanup_unconfirmed";
      return 0;
    }
  }
  if (cuEscapeThreadStarted) {
    pthread_mutex_unlock(&cuEscapeMutex);
    *cause = "escape_listener_cleanup_unconfirmed";
    return 0;
  }
  cuEscapeReady = NO; cuEscapeExited = NO; cuEscapeStopRequested = NO; cuEscapeCause = NULL;
  if (pthread_create(&cuEscapeThread, NULL, cuEscapeListener, NULL) != 0) {
    pthread_mutex_unlock(&cuEscapeMutex);
    *cause = "escape_listener_unavailable";
    return 0;
  }
  cuEscapeThreadStarted = YES;
  struct timespec deadline = cuDeadline(5000);
  int waitResult = 0;
  while (!cuEscapeReady && !cuEscapeExited && waitResult == 0)
    waitResult = pthread_cond_timedwait(&cuEscapeCondition, &cuEscapeMutex, &deadline);
  BOOL ready = cuEscapeReady && cuEscapeCause == NULL;
  const char *startCause = cuEscapeCause;
  pthread_mutex_unlock(&cuEscapeMutex);
  if (ready) return 1;
  if (startCause == NULL) startCause = waitResult == ETIMEDOUT ? "escape_listener_start_timeout" : "escape_listener_unavailable";
  const char *stopCause = NULL;
  if (!cuStopEscapeListener(&stopCause)) {
    *cause = stopCause != NULL ? stopCause : "escape_listener_cleanup_unconfirmed";
    return 0;
  }
  *cause = startCause;
  return 0;
}

static int cuStopEscapeListener(const char **cause) {
  pthread_mutex_lock(&cuEscapeMutex);
  if (!cuEscapeThreadStarted) { pthread_mutex_unlock(&cuEscapeMutex); return 1; }
  cuEscapeStopRequested = YES;
  CFRunLoopRef loop = cuEscapeRunLoop;
  if (loop != NULL) CFRetain(loop);
  pthread_mutex_unlock(&cuEscapeMutex);
  if (loop != NULL) {
    CFRunLoopStop(loop);
    CFRunLoopWakeUp(loop);
    CFRelease(loop);
  }
  struct timespec deadline = cuDeadline(3000);
  pthread_mutex_lock(&cuEscapeMutex);
  int waitResult = 0;
  while (!cuEscapeExited && waitResult == 0)
    waitResult = pthread_cond_timedwait(&cuEscapeCondition, &cuEscapeMutex, &deadline);
  if (!cuEscapeExited) {
    pthread_mutex_unlock(&cuEscapeMutex);
    if (cause != NULL) *cause = waitResult == ETIMEDOUT ? "escape_listener_cleanup_timeout" : "escape_listener_cleanup_unconfirmed";
    return 0;
  }
  pthread_t thread = cuEscapeThread;
  pthread_mutex_unlock(&cuEscapeMutex);
  pthread_join(thread, NULL);
  pthread_mutex_lock(&cuEscapeMutex);
  cuEscapeThreadStarted = NO;
  cuEscapeRunLoop = NULL;
  pthread_mutex_unlock(&cuEscapeMutex);
  return 1;
}

#include "indicator_mac_panel.h"

// The panel with its Stop button is the indicator; Escape is a second way to stop. The Escape
// listener needs Input Monitoring, which a Gormlin that was running when the permission was
// granted may not get until it restarts. Show used to fail when the listener could not start,
// and every action of the session was then refused as indicator_unavailable (project lead, 2026-11-10,
// right after granting all three permissions). The panel now shows either way and its hint says
// whether Escape works.
int CUIndicatorShow(const char *content, const char *detail, const char *accessible, const char **cause) {
  const char *escapeCause = NULL;
  cuEscapeActive = cuStartEscapeListener(&escapeCause) != 0;
  cuEscapeCause = cuEscapeActive ? NULL : escapeCause;
  __block const char *failure = NULL;
  cuOnAppKitThread(^{ failure = cuCreatePanel(content, detail, accessible); });
  if (failure != NULL) {
    const char *stopCause = NULL;
    if (cuEscapeActive && !cuStopEscapeListener(&stopCause)) { *cause = stopCause; return 0; }
    *cause = failure; return 0;
  }
  return 1;
}

// Why the visible indicator has no Escape listener, or NULL when it has one.
const char *CUIndicatorEscapeMissing(void) { return cuEscapeActive ? NULL : (cuEscapeCause ?: "escape_listener_unavailable"); }

int CUIndicatorUpdate(const char *content, const char *detail, const char *accessible, const char **cause) {
  if (!cuVisible) { *cause = "indicator_not_visible"; return 0; }
  cuOnAppKitThread(^{ cuApplyState(content, detail, accessible); });
  return cuVisible ? 1 : (*cause = "indicator_not_visible", 0);
}
int CUIndicatorHide(const char **cause) {
  if (!cuStopEscapeListener(cause)) return 0;
  cuOnAppKitThread(^{ cuRemovePanel(); });
  return 1;
}
