//go:build darwin

#import <AppKit/AppKit.h>
#import <Carbon/Carbon.h>
#include <objc/message.h>
#include <objc/runtime.h>
#include "shim_presentation_mac.h"
#include "shim_wheel.h"

/* macOS agent keys. CEF's send_key_event never reaches a windowed Mac page:
 * CefBrowserPlatformDelegateNativeMac::SendKeyEvent calls
 * RenderWidgetHostViewMac::ForwardKeyboardEvent (CEF branch 8078,
 * browser_platform_delegate_native_mac.mm:356-365), which delivers only to
 * GetWidgetForKeyboardEvent(), the widget recorded by BeginKeyboardEvent()
 * and cleared by EndKeyboardEvent() (Chromium 156.0.8078.88,
 * render_widget_host_view_mac.mm:535-541, 2103-2132). Only Chromium's own
 * -[RenderWidgetHostViewCocoa keyEvent:] opens that bracket, so outside a
 * real key press the widget is null and the event is dropped with no error.
 *
 * So, like the agent wheel (shim_content_wheel_darwin.m), one unposted NSEvent
 * is handed straight to Chromium's widget view: -keyEvent: with a key down,
 * then with the matching key up. Chromium forwards RawKeyDown, the Char it
 * derives from the text, and KeyUp (render_widget_host_view_cocoa.mm:1447-1747).
 * Nothing is posted: no CGEventPost, no NSApplication sendEvent, and neither
 * the key window nor any first responder changes.
 *
 * Chromium asks AppKit for the text of a key down through
 * -interpretKeyEvents:, which runs the human's input method against the
 * active text input context, the shell composer's while the agent owns a
 * page. For the one event being delivered here the override below answers
 * instead, with exactly what a plain keyboard gives: -insertText: for text,
 * insertNewline: for Return. A character of two UTF-16 units (an emoji) gets
 * insertNewline: too: after an insert command Chromium sends the event's own
 * text as one Char. As -insertText: it would go out as input method text,
 * which a page without the keyboard drops. Every other event goes to AppKit
 * unchanged.
 *
 * Every refusal returns its name with nothing typed; there is no fallback
 * route. Main thread only (CEF UI == AppKit main). Built without ARC. */

static Class widget_class;    /* RenderWidgetHostViewCocoa, once the override is on it */
static NSEvent* delivering;   /* the key down in flight; main thread only */
static int answered;          /* the override answered for `delivering` */

static void interpret_key_events(id self, SEL _cmd, NSArray* events) {
  if (delivering && [events count] == 1 && [events objectAtIndex:0] == delivering) {
    NSString* text = [delivering characters];
    if ([text isEqualToString:@"\r"] || [text length] > 1) [self doCommandBySelector:@selector(insertNewline:)];
    else [self insertText:text replacementRange:NSMakeRange(NSNotFound, 0)];
    answered = 1;
    return;
  }
  struct objc_super super_class = {self, class_getSuperclass(widget_class)};
  ((void (*)(struct objc_super*, SEL, NSArray*))objc_msgSendSuper)(&super_class, _cmd, events);
}

/* Adds the override to Chromium's view class once. class_addMethod refuses
 * when the class defines -interpretKeyEvents: itself, which it does not today
 * (it inherits NSResponder's); a Chromium that adds one is refused by name. */
static const char* install_override(void) {
  if (widget_class) return NULL;
  Class cls = NSClassFromString(@"RenderWidgetHostViewCocoa");
  if (!cls) return "rwhv_class_missing";
  if (![cls instancesRespondToSelector:@selector(keyEvent:)]) return "rwhv_key_event_missing";
  if (![cls instancesRespondToSelector:@selector(insertText:replacementRange:)] ||
      ![cls instancesRespondToSelector:@selector(doCommandBySelector:)])
    return "rwhv_text_input_missing";
  Method inherited = class_getInstanceMethod(cls, @selector(interpretKeyEvents:));
  if (!inherited) return "interpret_key_events_missing";
  if (!class_addMethod(cls, @selector(interpretKeyEvents:), (IMP)interpret_key_events,
                       method_getTypeEncoding(inherited)))
    return "interpret_key_events_already_defined";
  widget_class = cls;
  return NULL;
}

/* The typewriter key (virtual key codes 0x00-0x32, which leaves out the
 * keypad) that types `unit` on the human's ASCII-capable keyboard layout, and
 * whether Shift is held: what VkKeyScanW answers on Windows. A character no
 * key types keeps code 0 and no modifier, as CEF's own synthetic event does. */
static void key_for(unichar unit, unsigned short* code, NSEventModifierFlags* flags) {
  *code = 0;
  *flags = 0;
  TISInputSourceRef source = TISCopyCurrentASCIICapableKeyboardLayoutInputSource();
  if (!source) return;
  CFDataRef data = (CFDataRef)TISGetInputSourceProperty(source, kTISPropertyUnicodeKeyLayoutData);
  const UCKeyboardLayout* layout = data ? (const UCKeyboardLayout*)CFDataGetBytePtr(data) : NULL;
  for (int shift = 0; layout && shift < 2; shift++) {
    for (UInt16 key = 0; key <= 0x32; key++) {
      UInt32 dead = 0;
      UniChar typed[4];
      UniCharCount count = 0;
      if (UCKeyTranslate(layout, key, kUCKeyActionDown, shift ? (shiftKey >> 8) & 0xFF : 0,
                         LMGetKbdType(), kUCKeyTranslateNoDeadKeysMask, &dead, 4, &count,
                         typed) != noErr || count != 1 || typed[0] != unit) continue;
      *code = key;
      *flags = shift ? NSEventModifierFlagShift : 0;
      CFRelease(source);
      return;
    }
  }
  CFRelease(source);
}

static NSEvent* key_event(NSEventType type, NSString* text, unsigned short code,
                          NSEventModifierFlags flags) {
  return [NSEvent keyEventWithType:type
                          location:NSZeroPoint
                     modifierFlags:flags
                         timestamp:[[NSProcessInfo processInfo] systemUptime]
                      windowNumber:0
                           context:nil
                        characters:text
       charactersIgnoringModifiers:text
                         isARepeat:NO
                           keyCode:code];
}

const char* shim_mac_content_key(int handle, const unsigned short* units, int len,
                                 int is_return) {
  if (![NSThread isMainThread]) return "not_main_thread";
  if (!is_return && (!units || len < 1 || len > 2)) return "text_units_out_of_range";
  shim_mac_content_t* r = shim_mac_content_get(handle);
  if (!r || r->closing || !r->page) return "no_page_view";
  const char* refusal = NULL;
  @autoreleasepool {
    NSView* view = nil;
    shim_wheel_report_t found;
    memset(&found, 0, sizeof(found));
    found.detail = "none";
    if (shim_mac_widget_view(r->page, (void**)&view, &found) != SHIM_WHEEL_OK) return found.detail;
    refusal = install_override();
    if (refusal) return refusal;
    unsigned short code = 36; /* kVK_Return */
    NSEventModifierFlags flags = 0;
    NSString* text = @"\r";
    if (!is_return) {
      text = [NSString stringWithCharacters:units length:(NSUInteger)len];
      if (len == 1) key_for(units[0], &code, &flags);
      else code = 0;
    }
    NSEvent* down = key_event(NSEventTypeKeyDown, text, code, flags);
    NSEvent* up = key_event(NSEventTypeKeyUp, text, code, flags);
    if (!down || !up) return "nsevent_nil";
    [view retain]; /* Chromium may detach views while handling input. */
    delivering = down;
    answered = 0;
    ((void (*)(id, SEL, NSEvent*))objc_msgSend)(view, @selector(keyEvent:), down);
    delivering = nil;
    /* Chromium returns before asking for the text when it treats the event as
     * a system hotkey; then nothing was forwarded and no key up is owed. */
    if (!answered) refusal = "chromium_did_not_take_key_down";
    else ((void (*)(id, SEL, NSEvent*))objc_msgSend)(view, @selector(keyEvent:), up);
    [view release];
  }
  return refusal;
}
