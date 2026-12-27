//go:build darwin && cgo

#import "native_mac.h"
#import <ScreenCaptureKit/ScreenCaptureKit.h>
#import <CoreMedia/CoreMedia.h>
#import <CoreVideo/CoreVideo.h>
#import <ImageIO/ImageIO.h>
#import <UniformTypeIdentifiers/UniformTypeIdentifiers.h>
#import <CoreImage/CoreImage.h>

@interface CUFrameReceiver : NSObject <SCStreamDelegate, SCStreamOutput>
@property(nonatomic,strong) dispatch_semaphore_t ready;
@property(nonatomic,strong) NSData *png;
@property(nonatomic,strong) NSError *failure;
@end

@implementation CUFrameReceiver
- (void)stream:(SCStream *)stream didOutputSampleBuffer:(CMSampleBufferRef)sampleBuffer ofType:(SCStreamOutputType)type {
    @synchronized(self){if(type!=SCStreamOutputTypeScreen || self.png || !CMSampleBufferIsValid(sampleBuffer))return;
    CVPixelBufferRef pixel=CMSampleBufferGetImageBuffer(sampleBuffer);if(!pixel)return;
    CIImage *image=[CIImage imageWithCVPixelBuffer:pixel];CIContext *context=[CIContext contextWithOptions:nil];
    CGImageRef cg=[context createCGImage:image fromRect:image.extent];if(!cg)return;
    NSMutableData *data=[NSMutableData data];CGImageDestinationRef dest=CGImageDestinationCreateWithData((__bridge CFMutableDataRef)data,(__bridge CFStringRef)UTTypePNG.identifier,1,NULL);
    if(dest){CGImageDestinationAddImage(dest,cg,NULL);if(CGImageDestinationFinalize(dest))self.png=data;else self.failure=[NSError errorWithDomain:@"GormlinComputerUse" code:1 userInfo:nil];CFRelease(dest);}
    CGImageRelease(cg);dispatch_semaphore_signal(self.ready);}
}
- (void)stream:(SCStream *)stream didStopWithError:(NSError *)error { self.failure=error;dispatch_semaphore_signal(self.ready); }
@end

static NSDictionary *captureFailure(NSString *cause) { return @{@"ok":@NO,@"cause":cause}; }

NSDictionary *cu_mac_screenshot(NSDictionary *request) {
    if(!CGPreflightScreenCaptureAccess())return captureFailure(@"screen_recording_permission_required");
    NSDictionary *window=cu_mac_window_for_id(request[@"window_id"]);if(!window)return captureFailure(@"window_stale_or_invalid");
    uint32_t target=(uint32_t)[[[window[@"id"] componentsSeparatedByString:@":"] lastObject] intValue];
    dispatch_semaphore_t listed=dispatch_semaphore_create(0);__block SCShareableContent *content=nil;__block NSError *listError=nil;
    // This package is compiled without ARC, so a handler must retain what it hands out: macOS frees
    // the content when the handler returns. Reading it unretained crashed the helper (exit code 2)
    // 4 ms after the window list arrived, on every screenshot (project lead, 2026-11-10).
    [SCShareableContent getShareableContentExcludingDesktopWindows:NO onScreenWindowsOnly:YES completionHandler:^(SCShareableContent *value,NSError *error){content=[value retain];listError=[error retain];dispatch_semaphore_signal(listed);}];
    if(dispatch_semaphore_wait(listed,dispatch_time(DISPATCH_TIME_NOW,5*NSEC_PER_SEC))!=0)return captureFailure(@"screen_content_timeout");
    [content autorelease];[listError autorelease];
    if(!content)return captureFailure(listError?@"screen_content_unavailable":@"screen_content_unavailable");
    SCWindow *selected=nil;for(SCWindow *candidate in content.windows){if(candidate.windowID==target&&candidate.owningApplication.processID==[window[@"process_id"] intValue]){selected=candidate;break;}}
    if(!selected)return captureFailure(@"screen_window_mapping_unavailable");
    NSDictionary *bounds=window[@"bounds"];CGFloat scale=1.0;
    SCContentFilter *filter=[[SCContentFilter alloc]initWithDesktopIndependentWindow:selected];SCStreamConfiguration *config=[SCStreamConfiguration new];
    config.width=MAX(1,(NSInteger)ceil([bounds[@"width"] doubleValue]*scale));config.height=MAX(1,(NSInteger)ceil([bounds[@"height"] doubleValue]*scale));
    if(config.width>8192||config.height>8192||(uint64_t)config.width*(uint64_t)config.height>16000000ULL)return captureFailure(@"screenshot_too_large");
    config.showsCursor=YES;CUFrameReceiver *receiver=[CUFrameReceiver new];receiver.ready=dispatch_semaphore_create(0);
    SCStream *stream=[[SCStream alloc]initWithFilter:filter configuration:config delegate:receiver];NSError *error=nil;
    if(![stream addStreamOutput:receiver type:SCStreamOutputTypeScreen sampleHandlerQueue:dispatch_get_global_queue(QOS_CLASS_USER_INITIATED,0) error:&error])return captureFailure(@"screen_stream_output_unavailable");
    dispatch_semaphore_t started=dispatch_semaphore_create(0);__block NSError *startError=nil;
    [stream startCaptureWithCompletionHandler:^(NSError *e){startError=[e retain];dispatch_semaphore_signal(started);}];
    if(dispatch_semaphore_wait(started,dispatch_time(DISPATCH_TIME_NOW,5*NSEC_PER_SEC))!=0)return captureFailure(@"screen_capture_start_timeout");
    if(startError){NSLog(@"gormlin screenshot: capture did not start: %@",[startError autorelease]);return captureFailure(@"screen_capture_start_failed");}
    long frame=dispatch_semaphore_wait(receiver.ready,dispatch_time(DISPATCH_TIME_NOW,5*NSEC_PER_SEC));
    dispatch_semaphore_t stopped=dispatch_semaphore_create(0);[stream stopCaptureWithCompletionHandler:^(NSError *e){dispatch_semaphore_signal(stopped);}];
    dispatch_semaphore_wait(stopped,dispatch_time(DISPATCH_TIME_NOW,2*NSEC_PER_SEC));
    if(frame!=0||!receiver.png)return captureFailure(receiver.failure?@"screen_capture_failed":@"screen_frame_timeout");
    NSDictionary *current=cu_mac_window_for_id(request[@"window_id"]);if(!current||![current[@"bounds"] isEqual:window[@"bounds"]])return captureFailure(@"window_geometry_changed");
    if(receiver.png.length>(16U<<20))return captureFailure(@"screenshot_too_large");
    NSMutableDictionary *out=[@{@"ok":@YES,@"window":window,@"screenshot_png":[receiver.png base64EncodedStringWithOptions:0]} mutableCopy];
    return out;
}
