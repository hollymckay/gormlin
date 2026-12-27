//go:build darwin && cgo

#import <CoreGraphics/CoreGraphics.h>
#import <CoreMedia/CoreMedia.h>
#import <CoreVideo/CoreVideo.h>
#import <ImageIO/ImageIO.h>
#import <ScreenCaptureKit/ScreenCaptureKit.h>
#include <math.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>
#include "mac_capture.h"

@interface GormlinSCKCapture : NSObject <SCStreamOutput, SCStreamDelegate> {
@public
  dispatch_semaphore_t contentReady, startReady, frameReady, stopReady;
  NSLock *lock;
  SCShareableContent *content;
  NSError *contentError, *startError, *frameError, *stopError;
  SCStream *stream;
  CGImageRef frameImage;
  CGRect contentRect;
  CGFloat contentScale, scaleFactor;
  BOOL started, cancelled, stopRequested, frameFinished;
}
- (void)requestStop;
@end

@implementation GormlinSCKCapture
- (instancetype)init {
  if ((self = [super init])) {
    contentReady = dispatch_semaphore_create(0);
    startReady = dispatch_semaphore_create(0);
    frameReady = dispatch_semaphore_create(0);
    stopReady = dispatch_semaphore_create(0);
    lock = [[NSLock alloc] init];
  }
  return self;
}
- (void)dealloc {
  [content release]; [contentError release]; [startError release];
  [frameError release]; [stopError release]; [stream release]; [lock release];
  if (frameImage != NULL) CGImageRelease(frameImage);
#if !OS_OBJECT_USE_OBJC
  dispatch_release(contentReady); dispatch_release(startReady);
  dispatch_release(frameReady); dispatch_release(stopReady);
#endif
  [super dealloc];
}
- (void)setContent:(SCShareableContent *)value error:(NSError *)error {
  [lock lock]; content = [value retain]; contentError = [error retain]; [lock unlock];
  dispatch_semaphore_signal(contentReady);
}
- (void)setStarted:(NSError *)error {
  [lock lock]; started = error == nil; startError = [error retain]; BOOL stop = cancelled && started; [lock unlock];
  dispatch_semaphore_signal(startReady);
  if (stop) [self requestStop];
}
- (void)failFrame:(NSError *)error {
  [lock lock];
  if (!frameFinished) { frameFinished = YES; frameError = [error retain]; dispatch_semaphore_signal(frameReady); }
  [lock unlock];
}
- (void)stream:(SCStream *)source didOutputSampleBuffer:(CMSampleBufferRef)sampleBuffer ofType:(SCStreamOutputType)type {
  [lock lock]; BOOL finished = frameFinished; [lock unlock];
  if (finished) return;
  if (type != SCStreamOutputTypeScreen || !CMSampleBufferIsValid(sampleBuffer)) return;
  CFArrayRef attachments = CMSampleBufferGetSampleAttachmentsArray(sampleBuffer, false);
  if (attachments == NULL || CFArrayGetCount(attachments) == 0) return;
  CFDictionaryRef info = (CFDictionaryRef)CFArrayGetValueAtIndex(attachments, 0);
  CFNumberRef statusValue = (CFNumberRef)CFDictionaryGetValue(info, SCStreamFrameInfoStatus);
  int status = 0;
  if (statusValue == NULL || !CFNumberGetValue(statusValue, kCFNumberIntType, &status) || status != SCFrameStatusComplete) return;
  CVPixelBufferRef pixels = CMSampleBufferGetImageBuffer(sampleBuffer);
  if (pixels == NULL || CVPixelBufferGetPixelFormatType(pixels) != kCVPixelFormatType_32BGRA) return;
  size_t width = CVPixelBufferGetWidth(pixels), height = CVPixelBufferGetHeight(pixels);
  if (width == 0 || height == 0 || width > 8192 || height > 8192 || width * height > 16 * 1024 * 1024) {
    [self failFrame:[NSError errorWithDomain:@"gormlin.capture" code:1 userInfo:nil]]; return;
  }
  if (CVPixelBufferLockBaseAddress(pixels, kCVPixelBufferLock_ReadOnly) != kCVReturnSuccess) return;
  size_t row = CVPixelBufferGetBytesPerRow(pixels);
  if (row < width * 4 || row > (64 * 1024 * 1024) / height) {
    CVPixelBufferUnlockBaseAddress(pixels, kCVPixelBufferLock_ReadOnly);
    [self failFrame:[NSError errorWithDomain:@"gormlin.capture" code:5 userInfo:nil]]; return;
  }
  size_t bytes = row * height;
  void *base = CVPixelBufferGetBaseAddress(pixels);
  CFDataRef data = base != NULL ? CFDataCreate(kCFAllocatorDefault, (const UInt8 *)base, (CFIndex)bytes) : NULL;
  CVPixelBufferUnlockBaseAddress(pixels, kCVPixelBufferLock_ReadOnly);
  if (data == NULL) { [self failFrame:[NSError errorWithDomain:@"gormlin.capture" code:2 userInfo:nil]]; return; }
  CGDataProviderRef provider = CGDataProviderCreateWithCFData(data);
  CGColorSpaceRef color = CGColorSpaceCreateDeviceRGB();
  CGImageRef image = provider && color ? CGImageCreate(width, height, 8, 32, row, color,
      kCGBitmapByteOrder32Little | kCGImageAlphaPremultipliedFirst, provider, NULL, false, kCGRenderingIntentDefault) : NULL;
  if (color) CGColorSpaceRelease(color); if (provider) CGDataProviderRelease(provider); CFRelease(data);
  if (image == NULL) { [self failFrame:[NSError errorWithDomain:@"gormlin.capture" code:3 userInfo:nil]]; return; }
  CFDictionaryRef dict = (CFDictionaryRef)CFArrayGetValueAtIndex(attachments, 0);
  CFDictionaryRef rectDict = (CFDictionaryRef)CFDictionaryGetValue(dict, SCStreamFrameInfoContentRect);
  CGRect rect = CGRectZero;
  if (rectDict == NULL || !CGRectMakeWithDictionaryRepresentation(rectDict, &rect) || CGRectIsEmpty(rect)) {
    CGImageRelease(image); [self failFrame:[NSError errorWithDomain:@"gormlin.capture" code:4 userInfo:nil]]; return;
  }
  CFNumberRef contentScaleValue = (CFNumberRef)CFDictionaryGetValue(dict, SCStreamFrameInfoContentScale);
  CFNumberRef scaleFactorValue = (CFNumberRef)CFDictionaryGetValue(dict, SCStreamFrameInfoScaleFactor);
  double contentScale = 0, scaleFactor = 0;
  if (contentScaleValue == NULL || scaleFactorValue == NULL ||
      !CFNumberGetValue(contentScaleValue, kCFNumberDoubleType, &contentScale) ||
      !CFNumberGetValue(scaleFactorValue, kCFNumberDoubleType, &scaleFactor) ||
      !isfinite(contentScale) || !isfinite(scaleFactor) || contentScale <= 0 || scaleFactor <= 0 ||
      rect.origin.x < 0 || rect.origin.y < 0 || CGRectGetMaxX(rect) > width || CGRectGetMaxY(rect) > height) {
    CGImageRelease(image);
    [self failFrame:[NSError errorWithDomain:@"gormlin.capture" code:6 userInfo:@{NSLocalizedDescriptionKey:
        [NSString stringWithFormat:@"frame_px=%zux%zu content_pt=%.1f,%.1f %.1fx%.1f scale_factor=%.3f content_scale=%.3f",
            width, height, rect.origin.x, rect.origin.y, rect.size.width, rect.size.height, scaleFactor, contentScale]}]];
    return;
  }
  [lock lock];
  if (!frameFinished) { frameFinished = YES; frameImage = image; contentRect = rect;
    self->contentScale = contentScale; self->scaleFactor = scaleFactor; dispatch_semaphore_signal(frameReady); }
  else CGImageRelease(image);
  [lock unlock];
}
- (void)stream:(SCStream *)source didStopWithError:(NSError *)error {
  if (error != nil) [self failFrame:error];
}
- (void)requestStop {
  [lock lock];
  if (stopRequested || !started || stream == nil) { [lock unlock]; return; }
  stopRequested = YES; SCStream *owned = [stream retain]; [lock unlock];
  [owned stopCaptureWithCompletionHandler:^(NSError *error) {
    [lock lock]; [stopError release]; stopError = [error retain];
    if (error != nil) stopRequested = NO;
    [lock unlock];
    dispatch_semaphore_signal(stopReady);
    [owned release];
  }];
}
@end

static BOOL wait_until(dispatch_semaphore_t semaphore, dispatch_time_t deadline) {
  return dispatch_semaphore_wait(semaphore, deadline) == 0;
}

static dispatch_queue_t capture_output_queue(void) {
  static dispatch_queue_t queue;
  static dispatch_once_t once;
  dispatch_once(&once, ^{ queue = dispatch_queue_create("com.spectrumgamecreations.gormlin.capture.sck", DISPATCH_QUEUE_SERIAL); });
  return queue;
}

static SCWindow *exact_window(SCShareableContent *content, uint32_t windowID, uint32_t ownerPID) {
  SCWindow *match = nil;
  for (SCWindow *window in content.windows) {
    if (window.windowID != windowID || window.owningApplication.processID != ownerPID || !window.isOnScreen) continue;
    if (match != nil) return nil;
    match = window;
  }
  return match;
}

// The SDK header (ScreenCaptureKit/SCStream.h) defines the frame metadata:
// contentRect is "the size and location of content in points in surface",
// scaleFactor is "the pixel to point scaling factor", and contentScale is "the
// scaling factor from original content size to its size in surface". So the
// window's content starts at contentRect.origin x scaleFactor pixels, and one
// window point is scaleFactor x contentScale pixels. This used to read
// contentRect as pixels, which failed on every Retina display, where
// scaleFactor is 2 (crop_geometry on 2026-11-06 and 2026-11-10).
// On failure the measurements go into detail, for the log.
static CGImageRef crop_view(GormlinSCKCapture *state, mac_snapshot_t snapshot, CGRect content,
                            long *cropX, long *cropY, char *detail, size_t detailCap) {
  CGImageRef frame = state->frameImage;
  long fw = frame ? (long)CGImageGetWidth(frame) : 0, fh = frame ? (long)CGImageGetHeight(frame) : 0;
  double scale = state->scaleFactor, k = scale * state->contentScale;
  long x = lround(content.origin.x * scale + (snapshot.view_x - snapshot.cover_x) * k);
  long y = lround(content.origin.y * scale + (snapshot.cover_y + snapshot.cover_h - snapshot.view_y - snapshot.view_h) * k);
  long w = lround(snapshot.view_w * k), h = lround(snapshot.view_h * k);
  // A fractional point size can round the crop one or two pixels past the frame.
  if (x + w > fw && x + w - fw <= 2) w = fw - x;
  if (y + h > fh && y + h - fh <= 2) h = fh - y;
  BOOL sized = fabs(content.size.width - snapshot.cover_w * state->contentScale) <= 2.0 &&
               fabs(content.size.height - snapshot.cover_h * state->contentScale) <= 2.0;
  if (frame == NULL || !sized || x < 0 || y < 0 || w <= 0 || h <= 0 || x + w > fw || y + h > fh ||
      w > 8192 || h > 8192 || w * h > 16 * 1024 * 1024) {
    snprintf(detail, detailCap,
             "frame_px=%ldx%ld content_pt=%.1f,%.1f %.1fx%.1f scale_factor=%.3f content_scale=%.3f "
             "window_pt=%.1fx%.1f cover_pt=%.1fx%.1f view_pt=%.1f,%.1f %.1fx%.1f crop_px=%ld,%ld %ldx%ld",
             fw, fh, content.origin.x, content.origin.y, content.size.width, content.size.height,
             state->scaleFactor, state->contentScale, snapshot.frame_w, snapshot.frame_h,
             snapshot.cover_w, snapshot.cover_h,
             snapshot.view_x - snapshot.frame_x, snapshot.frame_y + snapshot.frame_h - snapshot.view_y - snapshot.view_h,
             snapshot.view_w, snapshot.view_h, x, y, w, h);
    return NULL;
  }
  // The caller counts from the window, not from what the picture covers.
  *cropX = lround((snapshot.view_x - snapshot.frame_x) * k);
  *cropY = lround((snapshot.frame_y + snapshot.frame_h - snapshot.view_y - snapshot.view_h) * k);
  return CGImageCreateWithImageInRect(frame, CGRectMake(x, y, w, h));
}

mac_image_t mac_capture_screenshotkit_window(mac_snapshot_t snapshot, uint32_t timeout_ms) {
  mac_image_t out = {0};
  if (snapshot.error != NULL || snapshot.window_id == 0 || snapshot.frame_w <= 0 || snapshot.frame_h <= 0 || timeout_ms == 0) {
    out.error = "snapshot_invalid"; return out;
  }
  // includeChildWindows, set below, came with macOS 14.2. Without it a page's
  // picture would be the main window's.
  if (@available(macOS 14.2, *)) {
  } else if (snapshot.is_child) {
    out.error = "macos_version";
    snprintf(out.detail, sizeof(out.detail), "a page screenshot needs macOS 14.2 or newer; the whole-app screenshot (harness_screenshot) stays available");
    return out;
  }
  @autoreleasepool {
    GormlinSCKCapture *state = [[GormlinSCKCapture alloc] init];
    dispatch_time_t deadline = dispatch_time(DISPATCH_TIME_NOW, (int64_t)timeout_ms * NSEC_PER_MSEC);
    GormlinSCKCapture *contentOwner = [state retain];
    [SCShareableContent getShareableContentExcludingDesktopWindows:YES onScreenWindowsOnly:YES completionHandler:^(SCShareableContent *content, NSError *error) {
      [contentOwner setContent:content error:error]; [contentOwner release];
    }];
    if (!wait_until(state->contentReady, deadline)) { out.error = "shareable_content_timeout"; [state release]; return out; }
    if (state->contentError != nil || state->content == nil) { out.error = "shareable_content_unavailable"; [state release]; return out; }
    SCWindow *window = exact_window(state->content, snapshot.window_id, (uint32_t)getpid());
    if (window == nil) { out.error = "exact_window_unresolved"; [state release]; return out; }
    SCContentFilter *filter = [[SCContentFilter alloc] initWithDesktopIndependentWindow:window];
    SCStreamConfiguration *configuration = [[SCStreamConfiguration alloc] init];
    if (@available(macOS 13.0, *)) configuration.capturesAudio = NO;
    // A page's window is a child of the main one; without this the frame is
    // the main window's, with the page in it. A picture of the main window
    // keeps its children: the page in the Browser pane is one of them.
    if (@available(macOS 14.2, *)) configuration.includeChildWindows = !snapshot.is_child;
    configuration.showsCursor = NO;
    configuration.pixelFormat = kCVPixelFormatType_32BGRA; configuration.queueDepth = 2;
    double scale = snapshot.backing_scale > 0 ? snapshot.backing_scale : 1.0;
    long width = lround(snapshot.cover_w * scale), height = lround(snapshot.cover_h * scale);
    if (width <= 0 || height <= 0 || width > 8192 || height > 8192 || width * height > 16 * 1024 * 1024) {
      out.error = "frame_size"; [configuration release]; [filter release]; [state release]; return out;
    }
    configuration.width = width; configuration.height = height;
    configuration.minimumFrameInterval = CMTimeMake(1, 30);
    dispatch_queue_t outputQueue = capture_output_queue();
    if (outputQueue == NULL) { out.error = "stream_queue_unavailable"; [configuration release]; [filter release]; [state release]; return out; }
    state->stream = [[SCStream alloc] initWithFilter:filter configuration:configuration delegate:state];
    NSError *setupError = nil;
    BOOL added = [state->stream addStreamOutput:state type:SCStreamOutputTypeScreen sampleHandlerQueue:outputQueue error:&setupError];
    [configuration release]; [filter release];
    if (!added || state->stream == nil) { out.error = "stream_output_setup"; [state release]; return out; }
    [state->stream startCaptureWithCompletionHandler:^(NSError *error) { [state setStarted:error]; }];
    BOOL startObserved = wait_until(state->startReady, deadline);
    if (!startObserved) {
      [state->lock lock]; state->cancelled = YES; [state->lock unlock];
      out.error = "stream_start_timeout";
      // start may still complete successfully after the caller's deadline.
      // Keep this owner and capture slot until that callback is observed.
      dispatch_semaphore_wait(state->startReady, DISPATCH_TIME_FOREVER);
      startObserved = YES;
    }
    if (!startObserved || state->startError != nil) {
      out.error = out.error != NULL ? out.error : "stream_start_failed";
    } else if (!wait_until(state->frameReady, deadline)) {
      out.error = "complete_frame_timeout"; [state requestStop];
    } else if (state->frameError != nil) {
      out.error = "complete_frame_invalid"; [state requestStop];
      snprintf(out.detail, sizeof(out.detail), "domain=%s code=%ld cause=%s", [[state->frameError domain] UTF8String],
               (long)[state->frameError code], [[state->frameError localizedDescription] UTF8String]);
    } else {
      long cropX = 0, cropY = 0;
      CGImageRef crop = crop_view(state, snapshot, state->contentRect, &cropX, &cropY, out.detail, sizeof(out.detail));
      if (crop == NULL) { out.error = "crop_geometry"; [state requestStop]; }
      else {
        CFMutableDataRef data = CFDataCreateMutable(kCFAllocatorDefault, 0);
        CGImageDestinationRef dest = data ? CGImageDestinationCreateWithData(data, CFSTR("public.png"), 1, NULL) : NULL;
        if (dest == NULL) { out.error = "png_destination"; if (data) CFRelease(data); }
        else {
          CGImageDestinationAddImage(dest, crop, NULL);
          BOOL encoded = CGImageDestinationFinalize(dest);
          CFRelease(dest); CFIndex length = CFDataGetLength(data);
          if (!encoded || length <= 0 || length > 32 * 1024 * 1024) out.error = "png_encode";
          else {
            out.png = malloc((size_t)length);
            if (out.png == NULL) out.error = "png_allocate";
            else { memcpy(out.png, CFDataGetBytePtr(data), (size_t)length); out.png_len = (size_t)length;
              out.width = (int)CGImageGetWidth(crop); out.height = (int)CGImageGetHeight(crop);
              out.frame_width = (int)lround(snapshot.frame_w * state->scaleFactor * state->contentScale);
              out.frame_height = (int)lround(snapshot.frame_h * state->scaleFactor * state->contentScale);
              out.crop_x = (int)cropX; out.crop_y = (int)cropY; }
          }
          CFRelease(data); [state requestStop];
        }
        CGImageRelease(crop);
      }
    }
    if (state->started) {
      [state->lock lock]; state->cancelled = YES; [state->lock unlock];
      for (;;) {
        [state requestStop];
        dispatch_semaphore_wait(state->stopReady, DISPATCH_TIME_FOREVER);
        [state->lock lock]; BOOL stopped = state->stopError == nil;
        // Asked again until it stops; the picture, taken before, stays good.
        if (!stopped && out.error == NULL)
          snprintf(out.detail, sizeof(out.detail), "stream_stop_failed domain=%s code=%ld",
                   [[state->stopError domain] UTF8String], (long)[state->stopError code]);
        [state->lock unlock];
        if (stopped) break;
        usleep(100000);
      }
    }
    // No callback may outlive its delegate. Stop success is followed by
    // output removal and a serial-queue barrier before the state is released.
    if (state->stream != nil) {
      BOOL removed = NO;
      while (!removed) {
        @autoreleasepool {
          NSError *removeError = nil;
          removed = [state->stream removeStreamOutput:state type:SCStreamOutputTypeScreen error:&removeError];
        }
        if (removed) break;
        if (out.error == NULL) out.error = "stream_output_remove_failed";
        usleep(100000);
      }
      dispatch_sync(outputQueue, ^{});
    }
    [state release];
  }
  return out;
}
