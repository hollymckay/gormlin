//go:build darwin && cgo

#import <AppKit/AppKit.h>
#import <UniformTypeIdentifiers/UniformTypeIdentifiers.h>
#include <stdlib.h>
#include <string.h>

/* Go exports (darwin.go). String arguments are borrowed for the duration of the
 * call; Go copies them before returning. source: 1 = kAEGetURL, 2 = kAEOpenDocuments. */
extern void goDefaultBrowserSetDone(char* scheme, int ok, char* text);
extern void goDefaultBrowserOpen(int source, char* raw);

int gormlin_db_bundled(void) {
  @autoreleasepool {
    NSBundle* bundle = [NSBundle mainBundle];
    NSString* identifier = [bundle bundleIdentifier];
    NSString* path = [bundle bundlePath];
    return (identifier != nil && [identifier length] > 0 && path != nil && [path hasSuffix:@".app"]) ? 1 : 0;
  }
}

/* Reads this bundle's own Info.plist, the declaration Launch Services indexes. */
int gormlin_db_declares_http(void) {
  @autoreleasepool {
    NSArray* types = [[NSBundle mainBundle] objectForInfoDictionaryKey:@"CFBundleURLTypes"];
    for (id type in types) {
      if (![type isKindOfClass:[NSDictionary class]]) continue;
      NSArray* schemes = type[@"CFBundleURLSchemes"];
      if ([schemes containsObject:@"http"] && [schemes containsObject:@"https"]) return 1;
    }
    return 0;
  }
}

const char* gormlin_db_own_bundle_id(void) {
  static char identifier[256];
  @autoreleasepool {
    NSString* value = [[NSBundle mainBundle] bundleIdentifier];
    strlcpy(identifier, value != nil ? [value UTF8String] : "", sizeof(identifier));
  }
  return identifier;
}

/* The bundle identifier of the app Launch Services would open a scheme URL
 * with, or NULL when it reports none. The caller frees the result. */
char* gormlin_db_default_handler(const char* scheme) {
  @autoreleasepool {
    NSURL* probe = [NSURL URLWithString:[NSString stringWithFormat:@"%s://example.com/", scheme]];
    NSURL* app = [[NSWorkspace sharedWorkspace] URLForApplicationToOpenURL:probe];
    if (app == nil) return NULL;
    NSString* identifier = [[NSBundle bundleWithURL:app] bundleIdentifier];
    if (identifier == nil) identifier = [app path];
    return strdup([identifier UTF8String]);
  }
}

/* The name people know that app by ("Safari"), or NULL. The caller frees it. */
char* gormlin_db_default_name(const char* scheme) {
  @autoreleasepool {
    NSURL* probe = [NSURL URLWithString:[NSString stringWithFormat:@"%s://example.com/", scheme]];
    NSURL* app = [[NSWorkspace sharedWorkspace] URLForApplicationToOpenURL:probe];
    if (app == nil) return NULL;
    NSString* name = [[NSFileManager defaultManager] displayNameAtPath:[app path]];
    /* Finder adds the extension when the person has it show all of them. */
    if ([[name pathExtension] isEqualToString:@"app"]) name = [name stringByDeletingPathExtension];
    return strdup([name UTF8String]);
  }
}

static void report(NSString* scheme, NSError* error) {
  NSString* text = error != nil ? [error localizedDescription] : @"";
  goDefaultBrowserSetDone((char*)[scheme UTF8String], error == nil ? 1 : 0, (char*)[text UTF8String]);
}

/* Asks the system to make this bundle the default for http, https and HTML. The
 * system shows its own confirmation; each completion is reported when it comes.
 * Returns 0 when the API (macOS 12+) is unavailable. */
int gormlin_db_set_default(void) {
  @autoreleasepool {
    NSWorkspace* workspace = [NSWorkspace sharedWorkspace];
    if (![workspace respondsToSelector:@selector(setDefaultApplicationAtURL:toOpenURLsWithScheme:completionHandler:)])
      return 0;
    NSURL* app = [[NSBundle mainBundle] bundleURL];
    for (NSString* scheme in @[ @"http", @"https" ]) {
      [workspace setDefaultApplicationAtURL:app toOpenURLsWithScheme:scheme
                          completionHandler:^(NSError* error) { report(scheme, error); }];
    }
    [workspace setDefaultApplicationAtURL:app toOpenContentType:UTTypeHTML
                        completionHandler:^(NSError* error) { report(@"html", error); }];
    return 1;
  }
}

@interface GormlinOpenHandler : NSObject
- (void)getURL:(NSAppleEventDescriptor*)event withReplyEvent:(NSAppleEventDescriptor*)reply;
- (void)openDocuments:(NSAppleEventDescriptor*)event withReplyEvent:(NSAppleEventDescriptor*)reply;
@end

@implementation GormlinOpenHandler
- (void)getURL:(NSAppleEventDescriptor*)event withReplyEvent:(NSAppleEventDescriptor*)reply {
  (void)reply;
  NSString* url = [[event paramDescriptorForKeyword:keyDirectObject] stringValue];
  if (url != nil) goDefaultBrowserOpen(1, (char*)[url UTF8String]);
}
- (void)openDocuments:(NSAppleEventDescriptor*)event withReplyEvent:(NSAppleEventDescriptor*)reply {
  (void)reply;
  NSAppleEventDescriptor* list = [event paramDescriptorForKeyword:keyDirectObject];
  for (NSInteger i = 1; i <= [list numberOfItems]; i++) {
    NSAppleEventDescriptor* file = [[list descriptorAtIndex:i] coerceToDescriptorType:typeFileURL];
    NSURL* url = file != nil ? [NSURL URLWithDataRepresentation:[file data] relativeToURL:nil] : nil;
    if (url != nil) goDefaultBrowserOpen(2, (char*)[[url absoluteString] UTF8String]);
  }
}
@end

static GormlinOpenHandler* g_open_handler = nil;

static void installURLHandler(void) {
  [[NSAppleEventManager sharedAppleEventManager] setEventHandler:g_open_handler
                                                     andSelector:@selector(getURL:withReplyEvent:)
                                                   forEventClass:kInternetEventClass
                                                      andEventID:kAEGetURL];
}

static void installDocumentHandler(void) {
  [[NSAppleEventManager sharedAppleEventManager] setEventHandler:g_open_handler
                                                     andSelector:@selector(openDocuments:withReplyEvent:)
                                                   forEventClass:kCoreEventClass
                                                      andEventID:kAEOpenDocuments];
}

/* Called on the main thread right after NSApp exists, before it finishes
 * launching: the cold-launch URL event is delivered to whatever handler is
 * registered by then. kAEGetURL is registered now and again at will-finish (as
 * Chromium does); kAEOpenDocuments after did-finish, because AppKit installs its
 * own open-documents handler during launch and this one must replace it. */
void gormlin_db_install_handlers(void) {
  @autoreleasepool {
    if (g_open_handler != nil) return;
    g_open_handler = [[GormlinOpenHandler alloc] init];
    installURLHandler();
    NSNotificationCenter* center = [NSNotificationCenter defaultCenter];
    [center addObserverForName:NSApplicationWillFinishLaunchingNotification object:nil queue:nil
                    usingBlock:^(NSNotification* note) { (void)note; installURLHandler(); }];
    [center addObserverForName:NSApplicationDidFinishLaunchingNotification object:nil queue:nil
                    usingBlock:^(NSNotification* note) { (void)note; installDocumentHandler(); }];
  }
}
