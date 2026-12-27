//go:build darwin && cgo

#import "native_mac.h"
#import <AppKit/AppKit.h>
#import <ApplicationServices/ApplicationServices.h>
#import <unistd.h>

static NSDictionary *fail(NSString *cause, BOOL possible) { return @{@"ok":@NO,@"cause":cause?:@"input_failed",@"effect_possible":@(possible)}; }
static void mark(CGEventRef event) { if(event)CGEventSetIntegerValueField(event,kCGEventSourceUserData,(int64_t)CU_INPUT_MARKER); }
static BOOL postKey(CGKeyCode code,BOOL down,CGEventFlags flags) {
    CGEventRef event=CGEventCreateKeyboardEvent(NULL,code,down);if(!event)return NO;
    if(flags)CGEventSetFlags(event,flags);mark(event);CGEventPost(kCGHIDEventTap,event);CFRelease(event);return YES;
}
static BOOL postTextUnit(const UniChar *units,UniCharCount count,BOOL down) {
    CGEventRef event=CGEventCreateKeyboardEvent(NULL,0,down);if(!event)return NO;
    CGEventKeyboardSetUnicodeString(event,count,units);mark(event);CGEventPost(kCGHIDEventTap,event);CFRelease(event);return YES;
}
static NSDictionary *keymap(void) {
    static NSDictionary *keys;static dispatch_once_t once;dispatch_once(&once,^{keys=@{@"A":@0,@"S":@1,@"D":@2,@"F":@3,@"H":@4,@"G":@5,@"Z":@6,@"X":@7,@"C":@8,@"V":@9,@"B":@11,@"Q":@12,@"W":@13,@"E":@14,@"R":@15,@"Y":@16,@"T":@17,@"1":@18,@"2":@19,@"3":@20,@"4":@21,@"6":@22,@"5":@23,@"=":@24,@"9":@25,@"7":@26,@"-":@27,@"8":@28,@"0":@29,@"]":@30,@"O":@31,@"U":@32,@"[":@33,@"I":@34,@"P":@35,@"ENTER":@36,@"RETURN":@36,@"L":@37,@"J":@38,@"'":@39,@"K":@40,@";":@41,@"\\":@42,@",":@43,@"/":@44,@"N":@45,@"M":@46,@".":@47,@"TAB":@48,@"SPACE":@49,@"BACKSPACE":@51,@"ESC":@53,@"ESCAPE":@53,@"CMD":@55,@"COMMAND":@55,@"SHIFT":@56,@"CAPSLOCK":@57,@"ALT":@58,@"OPTION":@58,@"CTRL":@59,@"CONTROL":@59,@"RIGHT":@124,@"LEFT":@123,@"DOWN":@125,@"UP":@126,@"DELETE":@117,@"HOME":@115,@"END":@119,@"PAGEUP":@116,@"PAGEDOWN":@121,@"F1":@122,@"F2":@120,@"F3":@99,@"F4":@118,@"F5":@96,@"F6":@97,@"F7":@98,@"F8":@100,@"F9":@101,@"F10":@109,@"F11":@103,@"F12":@111};});return keys;
}
static BOOL parseChord(NSString *text,NSArray<NSNumber *> **codes,CGEventFlags *flags) {
    NSMutableArray *out=[NSMutableArray array];CGEventFlags f=0;
    for(NSString *part in [text.uppercaseString componentsSeparatedByString:@"+"]){NSNumber *code=keymap()[part];if(!code)return NO;
        if([part isEqualToString:@"SHIFT"])f|=kCGEventFlagMaskShift;else if([part isEqualToString:@"CTRL"]||[part isEqualToString:@"CONTROL"])f|=kCGEventFlagMaskControl;
        else if([part isEqualToString:@"ALT"]||[part isEqualToString:@"OPTION"])f|=kCGEventFlagMaskAlternate;else if([part isEqualToString:@"CMD"]||[part isEqualToString:@"COMMAND"])f|=kCGEventFlagMaskCommand;
        [out addObject:code];}
    if(!out.count||out.count>8)return NO;*codes=out;*flags=f;return YES;
}
static CGEventFlags modifierFlag(CGKeyCode code) {
    switch(code){case 55:return kCGEventFlagMaskCommand;case 56:return kCGEventFlagMaskShift;case 58:return kCGEventFlagMaskAlternate;case 59:return kCGEventFlagMaskControl;default:return 0;}
}
static BOOL releaseKeys(NSArray<NSNumber *> *codes,CGEventFlags held) {
    BOOL ok=YES;
    for(NSNumber *number in codes.reverseObjectEnumerator){CGKeyCode code=number.unsignedShortValue;CGEventFlags flag=modifierFlag(code);if(flag)held&=~flag;if(!postKey(code,NO,held))ok=NO;}
    return ok;
}
static BOOL sendChord(NSString *text) {
    NSArray<NSNumber *> *codes=nil;CGEventFlags requested=0;if(!parseChord(text,&codes,&requested))return NO;(void)requested;
    NSMutableArray *sent=[NSMutableArray array];CGEventFlags held=0;BOOL downOK=YES;
    for(NSNumber *number in codes){CGKeyCode code=number.unsignedShortValue;CGEventFlags next=held|modifierFlag(code);
        if(!postKey(code,YES,next)){downOK=NO;break;}held=next;[sent addObject:number];}
    BOOL upOK=releaseKeys(sent,held);return downOK&&upOK;
}
static NSDictionary *validateTarget(NSDictionary *request,NSDictionary **windowOut,BOOL activate) {
    NSDictionary *window=cu_mac_window_for_id(request[@"window_id"]);if(!window)return fail(@"window_stale_or_invalid",NO);
    NSDictionary *expected=request[@"expected_bounds"];if(expected&&![expected isEqual:window[@"bounds"]])return fail(@"window_geometry_changed",NO);
    if(activate){NSDictionary *focusFailure=cu_mac_focus_window(window);if(focusFailure)return @{ @"ok":@NO, @"cause":focusFailure[@"cause"], @"effect_possible":focusFailure[@"effect_possible"] };}
    NSDictionary *after=cu_mac_window_for_id(request[@"window_id"]);if(!after||![window[@"bounds"] isEqual:after[@"bounds"]])return fail(@"window_geometry_changed",YES);
    if(windowOut)*windowOut=after;return nil;
}
static BOOL postMouse(CGEventType type,CGPoint point,CGMouseButton button,NSInteger clicks) {
    CGEventRef event=CGEventCreateMouseEvent(NULL,type,point,button);if(!event)return NO;
    if(clicks)CGEventSetIntegerValueField(event,kCGMouseEventClickState,clicks);mark(event);CGEventPost(kCGHIDEventTap,event);CFRelease(event);return YES;
}
static CGPoint currentMousePoint(void) { CGEventRef current=CGEventCreate(NULL);if(!current)return CGPointZero;CGPoint point=CGEventGetLocation(current);CFRelease(current);return point; }
static CGPoint targetPoint(NSDictionary *window,int x,int y) {
    NSDictionary *b=window[@"bounds"];return CGPointMake([b[@"x"] doubleValue]+x,[b[@"y"] doubleValue]+y);
}
static NSDictionary *sendText(NSString *text) {
    if(!text.length)return fail(@"empty_text",NO);NSUInteger units=text.length;if(units>8192)return fail(@"text_too_long",NO);BOOL possible=NO;
    for(NSUInteger i=0;i<units;){unichar ch=[text characterAtIndex:i];
        if(ch=='\r'||ch=='\n'){possible=YES;if(!postKey(56,YES,kCGEventFlagMaskShift)||!postKey(36,YES,kCGEventFlagMaskShift)||!postKey(36,NO,kCGEventFlagMaskShift)||!postKey(56,NO,0))return fail(@"partial_text_input",YES);if(ch=='\r'&&i+1<units&&[text characterAtIndex:i+1]=='\n')i++;i++;continue;}
        UniChar pair[2]={ch,0};UniCharCount count=1;if(CFStringIsSurrogateHighCharacter(ch)&&i+1<units&&CFStringIsSurrogateLowCharacter([text characterAtIndex:i+1]))pair[count++]=[text characterAtIndex:++i];
        possible=YES;if(!postTextUnit(pair,count,YES)||!postTextUnit(pair,count,NO))return fail(@"partial_text_input",YES);i++;
    }
    return @{@"ok":@YES,@"effect_possible":@YES};
}
static NSDictionary *releaseInput(NSDictionary *request) {
    if(!CGPreflightPostEventAccess())return fail(@"cleanup_input_unconfirmed",NO);
    NSString *action=request[@"release_action"];if([action isEqualToString:@"key"]){NSArray *codes=nil;CGEventFlags flags=0;if(!parseChord(request[@"key"],&codes,&flags))return fail(@"cleanup_input_unconfirmed",NO);
        return releaseKeys(codes,flags)?@{@"ok":@YES}:fail(@"cleanup_input_unconfirmed",YES);}
    if([action isEqualToString:@"type_text"]){NSString *text=request[@"text"];for(NSUInteger i=0;i<text.length;i++){unichar ch=[text characterAtIndex:i];if(ch=='\r'||ch=='\n'){if(!postKey(36,NO,kCGEventFlagMaskShift)||!postKey(56,NO,0))return fail(@"cleanup_input_unconfirmed",YES);if(ch=='\r'&&i+1<text.length&&[text characterAtIndex:i+1]=='\n')i++;continue;}UniChar unit=ch;if(!postTextUnit(&unit,1,NO))return fail(@"cleanup_input_unconfirmed",YES);}return @{@"ok":@YES};}
    NSString *button=request[@"button"]?:@"left";CGMouseButton b=[button isEqualToString:@"right"]?kCGMouseButtonRight:([button isEqualToString:@"middle"]?kCGMouseButtonCenter:kCGMouseButtonLeft);
    if([@[@"click",@"double_click",@"right_click",@"drag"] containsObject:action]){CGEventType up=b==kCGMouseButtonRight?kCGEventRightMouseUp:(b==kCGMouseButtonCenter?kCGEventOtherMouseUp:kCGEventLeftMouseUp);return postMouse(up,currentMousePoint(),b,0)?@{@"ok":@YES}:fail(@"cleanup_input_unconfirmed",YES);}
    return @{@"ok":@YES};
}
NSDictionary *cu_mac_input(NSDictionary *request) {
    NSString *action=request[@"action"];if([action isEqualToString:@"release_input"])return releaseInput(request);
    NSDictionary *window=nil;
    if([action isEqualToString:@"activate"]){NSDictionary *refusal=validateTarget(request,&window,YES);if(refusal)return refusal;return @{@"ok":@YES,@"window":window};}
    if(!CGPreflightPostEventAccess())return fail(@"post_event_permission_required",NO);
    NSDictionary *refusal=validateTarget(request,&window,YES);if(refusal)return refusal;
    NSDictionary *b=window[@"bounds"];int x=[request[@"x"] intValue],y=[request[@"y"] intValue];
    BOOL hasPoint=![action isEqualToString:@"key"]&&![action isEqualToString:@"type_text"];
    if(hasPoint&&(x<0||y<0||x>=[b[@"width"] intValue]||y>=[b[@"height"] intValue]))return fail(@"coordinate_outside_window",NO);
    CGPoint p=targetPoint(window,x,y);NSString *button=request[@"button"]?:@"left";CGMouseButton mb=[button isEqualToString:@"right"]?kCGMouseButtonRight:([button isEqualToString:@"middle"]?kCGMouseButtonCenter:kCGMouseButtonLeft);
    if([action isEqualToString:@"right_click"])mb=kCGMouseButtonRight;
    if([action isEqualToString:@"move"])return postMouse(kCGEventMouseMoved,p,kCGMouseButtonLeft,0)?@{@"ok":@YES}:fail(@"partial_mouse_input",YES);
    if([action isEqualToString:@"click"]||[action isEqualToString:@"double_click"]||[action isEqualToString:@"right_click"]){CGEventType down=mb==kCGMouseButtonRight?kCGEventRightMouseDown:(mb==kCGMouseButtonCenter?kCGEventOtherMouseDown:kCGEventLeftMouseDown);CGEventType up=mb==kCGMouseButtonRight?kCGEventRightMouseUp:(mb==kCGMouseButtonCenter?kCGEventOtherMouseUp:kCGEventLeftMouseUp);int count=[action isEqualToString:@"double_click"]?2:1;
        for(int i=1;i<=count;i++)if(!postMouse(down,p,mb,i)||!postMouse(up,p,mb,i))return fail(@"partial_mouse_input",YES);return @{@"ok":@YES};}
    if([action isEqualToString:@"drag"]){int tx=[request[@"to_x"] intValue],ty=[request[@"to_y"] intValue];if(tx<0||ty<0||tx>=[b[@"width"] intValue]||ty>=[b[@"height"] intValue])return fail(@"destination_outside_window",NO);CGPoint to=targetPoint(window,tx,ty);CGEventType down=mb==kCGMouseButtonRight?kCGEventRightMouseDown:(mb==kCGMouseButtonCenter?kCGEventOtherMouseDown:kCGEventLeftMouseDown);CGEventType up=mb==kCGMouseButtonRight?kCGEventRightMouseUp:(mb==kCGMouseButtonCenter?kCGEventOtherMouseUp:kCGEventLeftMouseUp);CGEventType drag=mb==kCGMouseButtonRight?kCGEventRightMouseDragged:(mb==kCGMouseButtonCenter?kCGEventOtherMouseDragged:kCGEventLeftMouseDragged);
        if(!postMouse(kCGEventMouseMoved,p,mb,0)||!postMouse(down,p,mb,1))return fail(@"partial_drag_input",YES);for(int i=1;i<=8;i++){CGPoint q=CGPointMake(p.x+(to.x-p.x)*i/8.0,p.y+(to.y-p.y)*i/8.0);if(!postMouse(drag,q,mb,1))return fail(@"partial_drag_input",YES);}if(!postMouse(up,to,mb,0))return fail(@"partial_drag_input",YES);return @{@"ok":@YES};}
    if([action isEqualToString:@"scroll"]){CGEventRef event=CGEventCreateScrollWheelEvent(NULL,kCGScrollEventUnitLine,2,(int32_t)-[request[@"delta_y"] intValue],(int32_t)[request[@"delta_x"] intValue]);if(!event)return fail(@"partial_mouse_input",NO);CGEventSetLocation(event,p);mark(event);CGEventPost(kCGHIDEventTap,event);CFRelease(event);return @{@"ok":@YES};}
    if([action isEqualToString:@"key"]){NSArray *codes=nil;CGEventFlags flags=0;if(!parseChord(request[@"key"],&codes,&flags))return fail(@"unsupported_key",NO);if(!sendChord(request[@"key"]))return fail(@"partial_key_input",YES);return @{@"ok":@YES};}
    if([action isEqualToString:@"type_text"])return sendText(request[@"text"]?:@"");
    return fail(@"unsupported_action",NO);
}
