//go:build darwin && cgo

#import "native_mac.h"
#import <AppKit/AppKit.h>
#import <ApplicationServices/ApplicationServices.h>
#import <CommonCrypto/CommonDigest.h>
#import <unistd.h>

// Bounds of one inspect: nodes in the tree and characters of one element value.
#define CU_MAX_TREE_NODES 50000
#define CU_MAX_VALUE_CHARS 65536

static id axValue(AXUIElementRef element, CFStringRef key) {
    CFTypeRef value = NULL;
    AXError err = AXUIElementCopyAttributeValue(element, key, &value);
    if (err != kAXErrorSuccess || !value) return nil;
    return [(id)value autorelease];
}

static BOOL axFlag(AXUIElementRef element, CFStringRef key, BOOL fallback) {
    id value = axValue(element, key);
    return [value respondsToSelector:@selector(boolValue)] ? [value boolValue] : fallback;
}

static NSString *axString(AXUIElementRef element, CFStringRef key) {
    id value = axValue(element, key);
    return [value isKindOfClass:NSString.class] ? value : @"";
}

static BOOL axPoint(AXUIElementRef element,CGPoint *point) {
    id value=axValue(element,kAXPositionAttribute);if(!value||CFGetTypeID((__bridge CFTypeRef)value)!=AXValueGetTypeID())return NO;
    AXValueRef ref=(__bridge AXValueRef)value;return AXValueGetType(ref)==kAXValueCGPointType&&AXValueGetValue(ref,kAXValueCGPointType,point);
}

static BOOL axSize(AXUIElementRef element,CGSize *size) {
    id value=axValue(element,kAXSizeAttribute);if(!value||CFGetTypeID((__bridge CFTypeRef)value)!=AXValueGetTypeID())return NO;
    AXValueRef ref=(__bridge AXValueRef)value;return AXValueGetType(ref)==kAXValueCGSizeType&&AXValueGetValue(ref,kAXValueCGSizeType,size);
}

static NSArray *axActions(AXUIElementRef element) {
    CFArrayRef value=NULL;if(AXUIElementCopyActionNames(element,&value)!=kAXErrorSuccess||!value)return @[];
    return [(NSArray *)value autorelease];
}

static NSArray *axChildren(AXUIElementRef element,CFIndex start,CFIndex maximum,CFIndex *total) {
    CFIndex count=0;if(AXUIElementGetAttributeValueCount(element,kAXChildrenAttribute,&count)!=kAXErrorSuccess){if(total)*total=0;return @[];}
    if(total)*total=count;if(start<0||start>=count||maximum<=0)return @[];
    CFIndex requested=MIN(maximum,count-start);CFArrayRef values=NULL;
    if(AXUIElementCopyAttributeValues(element,kAXChildrenAttribute,start,requested,&values)!=kAXErrorSuccess||!values)return @[];
    return [(NSArray *)values autorelease];
}

static AXUIElementRef axWindow(NSDictionary *window, NSString **cause) {
    pid_t pid = [window[@"process_id"] intValue];
    AXUIElementRef app = AXUIElementCreateApplication(pid);
    if (!app) { *cause = @"accessibility_application_unavailable"; return NULL; }
    NSArray *windows = axValue(app, kAXWindowsAttribute);
    NSDictionary *bounds = window[@"bounds"];
    double x = [bounds[@"x"] doubleValue], y = [bounds[@"y"] doubleValue];
    double w = [bounds[@"width"] doubleValue], h = [bounds[@"height"] doubleValue];
    AXUIElementRef match = NULL;
    for (id item in windows) {
        if (CFGetTypeID((__bridge CFTypeRef)item) != AXUIElementGetTypeID()) continue;
        CGPoint p=CGPointZero;CGSize s=CGSizeZero;
        if(!axPoint((__bridge AXUIElementRef)item,&p)||!axSize((__bridge AXUIElementRef)item,&s))continue;
        if (fabs(p.x-x)>2 || fabs(p.y-y)>2 || fabs(s.width-w)>2 || fabs(s.height-h)>2) continue;
        if (match) { CFRelease(match); match = NULL; *cause = @"accessibility_window_mapping_ambiguous"; break; }
        match = (AXUIElementRef)CFRetain((__bridge CFTypeRef)item);
    }
    CFRelease(app);
    if (!match && !*cause) *cause = @"accessibility_window_mapping_unavailable";
    return match;
}

NSDictionary *cu_mac_focus_window(NSDictionary *window) {
    if(!AXIsProcessTrusted())return @{ @"cause":@"accessibility_permission_required", @"effect_possible":@NO };
    NSString *cause=nil;AXUIElementRef target=axWindow(window,&cause);if(!target)return @{ @"cause":cu_mac_cause(cause), @"effect_possible":@NO };
    pid_t pid=[window[@"process_id"] intValue];NSRunningApplication *app=[NSRunningApplication runningApplicationWithProcessIdentifier:pid];
    if(!app||app.terminated){CFRelease(target);return @{ @"cause":@"window_stale_or_invalid", @"effect_possible":@NO };}
    [app activateWithOptions:NSApplicationActivateIgnoringOtherApps];
    AXError raised=AXUIElementPerformAction(target,kAXRaiseAction);
    NSDate *deadline=[NSDate dateWithTimeIntervalSinceNow:1.0];BOOL focused=NO;
    while(deadline.timeIntervalSinceNow>0){AXUIElementRef application=AXUIElementCreateApplication(pid);id active=application?axValue(application,kAXFocusedWindowAttribute):nil;
        if(application)CFRelease(application);NSRunningApplication *frontmost=NSWorkspace.sharedWorkspace.frontmostApplication;
        if(active&&CFEqual((__bridge CFTypeRef)active,target)&&frontmost.processIdentifier==pid){focused=YES;break;}usleep(10000);}
    CFRelease(target);if(!focused)return @{ @"cause":raised==kAXErrorActionUnsupported?@"target_window_raise_unsupported":@"target_foreground_failed", @"effect_possible":@YES };return nil;
}

static NSString *fingerprint(AXUIElementRef element) {
    // An element is told apart by its role, subrole, identifier, title and description. One with
    // none of the last three (a table row) is told apart by its first child's title and
    // description, so a path that now leads to another message's row is not taken for the same row.
    NSString *identifier=axString(element,kAXIdentifierAttribute),*title=axString(element,kAXTitleAttribute),*description=axString(element,kAXDescriptionAttribute),*child=@"";
    if(!identifier.length&&!title.length&&!description.length){NSArray *first=axChildren(element,0,1,NULL);
        if(first.count==1&&CFGetTypeID((__bridge CFTypeRef)first[0])==AXUIElementGetTypeID()){AXUIElementRef c=(__bridge AXUIElementRef)first[0];child=[NSString stringWithFormat:@"%@\n%@",axString(c,kAXTitleAttribute),axString(c,kAXDescriptionAttribute)];}}
    NSString *identity=[NSString stringWithFormat:@"%@\n%@\n%@\n%@\n%@\n%@",axString(element,kAXRoleAttribute),axString(element,kAXSubroleAttribute),identifier,title,description,child];
    unsigned char digest[CC_SHA256_DIGEST_LENGTH];CC_SHA256(identity.UTF8String,(CC_LONG)strlen(identity.UTF8String),digest);
    NSMutableString *hex=[NSMutableString stringWithCapacity:CC_SHA256_DIGEST_LENGTH*2];for(int i=0;i<CC_SHA256_DIGEST_LENGTH;i++)[hex appendFormat:@"%02x",digest[i]];return hex;
}

static NSString *locator(NSString *windowID, NSArray<NSNumber *> *path, AXUIElementRef element) {
    NSMutableArray *indices=[NSMutableArray array];for(NSNumber *i in path)[indices addObject:i.stringValue];
    return [NSString stringWithFormat:@"ax:%@|%@|%@",windowID,[indices componentsJoinedByString:@","],fingerprint(element)];
}

static NSString *roleOf(AXUIElementRef e) {
    NSString *role = axString(e, kAXRoleAttribute);
    NSDictionary *roles = @{@"AXButton":@"button", @"AXTextField":@"edit", @"AXTextArea":@"text",
        @"AXCheckBox":@"checkbox", @"AXRadioButton":@"radio", @"AXPopUpButton":@"combobox",
        @"AXList":@"list", @"AXRow":@"row", @"AXMenu":@"menu", @"AXMenuItem":@"menuitem",
        @"AXTabGroup":@"tab", @"AXTabButton":@"tabitem", @"AXWindow":@"window", @"AXWebArea":@"document",
        @"AXScrollArea":@"pane", @"AXOutline":@"tree", @"AXSlider":@"slider", @"AXLink":@"link",
        @"AXStaticText":@"text", @"AXImage":@"image", @"AXGroup":@"group", @"AXTable":@"table",
        @"AXCell":@"cell", @"AXHeading":@"heading", @"AXToolbar":@"toolbar"};
    return roles[role] ?: @"element";
}

static NSDictionary *elementRecord(AXUIElementRef e, NSString *windowID, NSArray<NSNumber *> *path, NSString *parent, BOOL *truncated) {
    NSString *elementID = locator(windowID, path, e);
    CGPoint p=CGPointZero;CGSize s=CGSizeZero;CGRect r=CGRectZero;
    if(axPoint(e,&p)&&axSize(e,&s))r=CGRectMake(p.x,p.y,s.width,s.height);
    BOOL password = [axString(e, kAXSubroleAttribute) isEqualToString:@"AXSecureTextField"];
    NSMutableArray *patterns = [NSMutableArray array]; NSArray *actions = axActions(e);
    if ([actions containsObject:@"AXPress"]) { [patterns addObject:@"invoke"]; if([roleOf(e) isEqualToString:@"checkbox"]||[roleOf(e) isEqualToString:@"radio"]) [patterns addObject:@"toggle"]; }
    // A table row or list item is selected by setting its AXSelected attribute; few offer an AXSelect action.
    Boolean selectable=0;AXUIElementIsAttributeSettable(e,kAXSelectedAttribute,&selectable);
    if ([actions containsObject:@"AXSelect"] || selectable) [patterns addObject:@"select"];
    Boolean expandedSettable=0;AXUIElementIsAttributeSettable(e,kAXExpandedAttribute,&expandedSettable);if(expandedSettable)[patterns addObject:@"expand_collapse"];
    if ([actions containsObject:@"AXScrollToVisible"]) [patterns addObject:@"scroll_into_view"];
    if ([actions containsObject:@"AXIncrement"] || [actions containsObject:@"AXDecrement"]) [patterns addObject:@"scroll"];
    Boolean settable = 0; AXUIElementIsAttributeSettable(e,kAXValueAttribute,&settable);
    if (settable) [patterns addObject:@"value"];
    // Text the app shows is in three attributes: a control's title, a description (a row or an
    // unlabelled button), and the value (static text, which is how mail bodies and list cells
    // arrive). The value was recorded only for editable fields, so an inbox came back as rows
    // with no words in them (project lead, 2026-11-10).
    NSString *name=axString(e,kAXTitleAttribute); if(!name.length) name=axString(e,kAXDescriptionAttribute);
    NSString *description=axString(e,kAXHelpAttribute); if(!description.length) description=axString(e,kAXDescriptionAttribute);
    NSMutableDictionary *out = [@{@"id":elementID, @"parent_id":parent ?: @"", @"name":name,
		@"description":description,
        @"role":roleOf(e), @"automation_id":axString(e,kAXIdentifierAttribute), @"class_name":axString(e,kAXSubroleAttribute),
        @"patterns":patterns, @"bounds":@{@"x":@((int)floor(r.origin.x)), @"y":@((int)floor(r.origin.y)), @"width":@((int)ceil(r.size.width)), @"height":@((int)ceil(r.size.height))},
        @"enabled":@(axFlag(e,kAXEnabledAttribute,YES)), @"focused":@(axFlag(e,kAXFocusedAttribute,NO)),
        @"offscreen":((r.size.width<=0 || r.size.height<=0)?@YES:@NO), @"password":@(password)} mutableCopy];
    if (!password) {
        id raw=axValue(e,kAXValueAttribute);
        NSString *value=[raw isKindOfClass:NSString.class]?raw:([raw isKindOfClass:NSNumber.class]?[raw stringValue]:@"");
        if(value.length>CU_MAX_VALUE_CHARS){value=[value substringToIndex:CU_MAX_VALUE_CHARS];*truncated=YES;}
        if (settable || value.length) { out[@"value"]=value; out[@"read_only"]=settable?@NO:@YES; }
    }
    // The state an element is in, for the elements that have one: which row is selected, whether
    // an outline row is open, whether a checkbox is on.
    id selected=axValue(e,kAXSelectedAttribute); if([selected respondsToSelector:@selector(boolValue)]) out[@"selected"]=@([selected boolValue]);
    id expanded=axValue(e,kAXExpandedAttribute); if([expanded respondsToSelector:@selector(boolValue)]) out[@"expand_state"]=[expanded boolValue]?@"expanded":@"collapsed";
    if([out[@"role"] isEqualToString:@"checkbox"]||[out[@"role"] isEqualToString:@"radio"]){id checked=axValue(e,kAXValueAttribute);
        if([checked isKindOfClass:NSNumber.class])out[@"toggle_state"]=[checked intValue]==1?@"on":([checked intValue]==0?@"off":@"indeterminate");}
    return out;
}

static void walk(AXUIElementRef e, NSString *wid, NSArray<NSNumber *> *path, NSString *parent,
                 NSMutableArray *out, int max, BOOL *truncated, NSMutableSet *seen) {
    // An element is recorded once. Some apps report an element among its own descendants (a search
    // field whose child is the same search field); without this the walk nested it again and again
    // (project lead, 2026-11-10: the same Search Bar, repeatedly). AXUIElements compare by CFEqual.
    id identity=(__bridge id)e; if([seen containsObject:identity]) return; [seen addObject:identity];
    if (out.count >= max) { *truncated=YES; return; }
    NSDictionary *record=elementRecord(e,wid,path,parent,truncated); [out addObject:record];
    CFIndex total=0;NSArray *children=axChildren(e,0,max-(CFIndex)out.count,&total);if(total>(CFIndex)children.count)*truncated=YES;
    int index=0;
    for(id child in children){ if(out.count>=max){*truncated=YES;break;}if(CFGetTypeID((__bridge CFTypeRef)child)!=AXUIElementGetTypeID()){*truncated=YES;index++;continue;}
        NSMutableArray *next=[path mutableCopy];[next addObject:@(index++)];
        walk((__bridge AXUIElementRef)child,wid,next,record[@"id"],out,max,truncated,seen);
    }
}

NSDictionary *cu_mac_inspect(NSDictionary *request) {
    if(!AXIsProcessTrusted())return @{@"ok":@NO,@"cause":@"accessibility_permission_required"};
    NSString *cause=nil; NSDictionary *window=cu_mac_window_for_id(request[@"window_id"]);
    if(!window)return @{@"ok":@NO,@"cause":@"window_stale_or_invalid"};
    AXUIElementRef root=axWindow(window,&cause);if(!root)return @{@"ok":@NO,@"cause":cu_mac_cause(cause)};
    // With no max_nodes the whole tree is returned (project lead, 2026-11-10: an accessibility tree cut at
    // 300 nodes hides the rest of the app from the agent). CU_MAX_TREE_NODES bounds a runaway tree
    // and is reported as truncated if it is ever reached.
    int max=[request[@"max_nodes"] intValue];if(max==0)max=CU_MAX_TREE_NODES;if(max<1||max>CU_MAX_TREE_NODES){CFRelease(root);return @{@"ok":@NO,@"cause":@"max_nodes_out_of_range"};}
    NSMutableArray *elements=[NSMutableArray array];BOOL truncated=NO;walk(root,window[@"id"],@[],nil,elements,max,&truncated,[NSMutableSet set]);CFRelease(root);
    NSMutableDictionary *out=[@{@"ok":@YES,@"window":window,@"elements":elements} mutableCopy];if(truncated)out[@"truncated"]=@YES;
    return out;
}

static AXUIElementRef elementForLocator(NSDictionary *request, NSDictionary *window, NSString **cause) {
    NSString *raw=request[@"element_id"];NSArray *parts=[raw componentsSeparatedByString:@"|"];
    if(![raw hasPrefix:@"ax:"]||parts.count!=3){*cause=@"element_locator_invalid";return NULL;}
    if(![[parts[0] substringFromIndex:3] isEqualToString:window[@"id"]]){*cause=@"element_window_mismatch";return NULL;}
    AXUIElementRef root=axWindow(window,cause);if(!root)return NULL;AXUIElementRef current=root;
    NSString *path=parts[1];for(NSString *component in (path.length?[path componentsSeparatedByString:@","]:@[])){NSUInteger i=component.integerValue;CFIndex total=0;NSArray *children=axChildren(current,(CFIndex)i,1,&total);
        if(i>=total||children.count!=1||CFGetTypeID((__bridge CFTypeRef)children[0])!=AXUIElementGetTypeID()){CFRelease(current);*cause=@"element_missing_or_stale";return NULL;}
        // axChildren(current,i,1) returned the one child at index i, so it is element 0 of this array.
        AXUIElementRef next=(AXUIElementRef)CFRetain((__bridge CFTypeRef)children[0]);if(current!=root)CFRelease(current);current=next;
    }
    if(![fingerprint(current) isEqualToString:parts[2]]){
        CFRelease(current);*cause=@"element_identity_changed";return NULL;
    }
    return current;
}

static NSString *axErrorName(AXError err) {
    switch(err){case kAXErrorFailure:return @"kAXErrorFailure";case kAXErrorIllegalArgument:return @"kAXErrorIllegalArgument";
        case kAXErrorInvalidUIElement:return @"kAXErrorInvalidUIElement";case kAXErrorCannotComplete:return @"kAXErrorCannotComplete";
        case kAXErrorAttributeUnsupported:return @"kAXErrorAttributeUnsupported";case kAXErrorActionUnsupported:return @"kAXErrorActionUnsupported";
        case kAXErrorNotImplemented:return @"kAXErrorNotImplemented";case kAXErrorAPIDisabled:return @"kAXErrorAPIDisabled";
        case kAXErrorNoValue:return @"kAXErrorNoValue";default:return @"AXError";}
}

// What an action can change, as the accessibility API shows it: how many windows the app has on
// screen (an open menu is one), which element has the focus, the target's own selected, value
// and expanded state, and the selected rows of the table or outline the target is in.
static NSArray *axEffectSnapshot(pid_t pid, AXUIElementRef element) {
    NSUInteger windows=0;CFArrayRef list=CGWindowListCopyWindowInfo(kCGWindowListOptionOnScreenOnly,kCGNullWindowID);
    if(list){for(NSDictionary *w in (__bridge NSArray *)list)if([w[(__bridge id)kCGWindowOwnerPID] intValue]==pid)windows++;CFRelease(list);}
    AXUIElementRef app=AXUIElementCreateApplication(pid);id focus=app?axValue(app,kAXFocusedUIElementAttribute):nil;if(app)CFRelease(app);
    id rows=nil;AXUIElementRef at=element;
    for(int depth=0;depth<8&&!rows;depth++){id chosen=axValue(at,kAXSelectedRowsAttribute);if([chosen isKindOfClass:NSArray.class]){rows=chosen;break;}
        id parent=axValue(at,kAXParentAttribute);if(!parent||CFGetTypeID((__bridge CFTypeRef)parent)!=AXUIElementGetTypeID())break;at=(__bridge AXUIElementRef)parent;}
    id none=[NSNull null];
    return @[@(windows),focus?:none,axValue(element,kAXSelectedAttribute)?:none,axValue(element,kAXValueAttribute)?:none,axValue(element,kAXExpandedAttribute)?:none,rows?:none];
}

NSDictionary *cu_mac_ax_action(NSDictionary *request, NSDictionary *window) {
    if(!AXIsProcessTrusted())return @{@"ok":@NO,@"cause":@"accessibility_permission_required"};
    NSDictionary *expected=request[@"expected_bounds"];if(expected&&![expected isEqual:window[@"bounds"]])return @{@"ok":@NO,@"cause":@"window_geometry_changed"};
    NSString *cause=nil;AXUIElementRef e=elementForLocator(request,window,&cause);if(!e)return @{@"ok":@NO,@"cause":cu_mac_cause(cause)};
    NSDictionary *latest=cu_mac_window_for_id(window[@"id"]);if(!latest||![latest[@"bounds"] isEqual:window[@"bounds"]]){CFRelease(e);return @{@"ok":@NO,@"cause":@"window_geometry_changed"};}
    NSString *action=request[@"action"];NSString *native=nil;BOOL effect=YES;AXError err=kAXErrorActionUnsupported;
    pid_t pid=[window[@"process_id"] intValue];NSArray *before=axEffectSnapshot(pid,e);
    if([action isEqualToString:@"focus"])err=AXUIElementSetAttributeValue(e,kAXFocusedAttribute,kCFBooleanTrue);
    else if([action isEqualToString:@"set_value"]){Boolean settable=0;if(AXUIElementIsAttributeSettable(e,kAXValueAttribute,&settable)==kAXErrorSuccess&&settable){CFStringRef val=CFStringCreateWithCString(NULL,[request[@"text"] UTF8String],kCFStringEncodingUTF8);err=AXUIElementSetAttributeValue(e,kAXValueAttribute,val);if(val)CFRelease(val);}}
    else if([action isEqualToString:@"invoke"]||[action isEqualToString:@"toggle"])native=@"AXPress";
    else if([action isEqualToString:@"select"]){if([axActions(e) containsObject:@"AXSelect"])native=@"AXSelect";else err=AXUIElementSetAttributeValue(e,kAXSelectedAttribute,kCFBooleanTrue);}
    else if([action isEqualToString:@"expand"]||[action isEqualToString:@"collapse"]){CFBooleanRef value=[action isEqualToString:@"expand"]?kCFBooleanTrue:kCFBooleanFalse;Boolean settable=0;AXUIElementIsAttributeSettable(e,kAXExpandedAttribute,&settable);if(settable)err=AXUIElementSetAttributeValue(e,kAXExpandedAttribute,value);}
    else if([action isEqualToString:@"scroll_into_view"])native=@"AXScrollToVisible";
    if(native)err=AXUIElementPerformAction(e,(__bridge CFStringRef)native);
    if([action isEqualToString:@"scroll"]){int dx=[request[@"delta_x"] intValue],dy=[request[@"delta_y"] intValue];if(dx==0&&dy==0)err=kAXErrorSuccess;else {native=(dy<0||dx<0)?@"AXIncrement":@"AXDecrement";err=AXUIElementPerformAction(e,(__bridge CFStringRef)native);}}
    // An unrelated focus/window change cannot prove the requested effect. Keep
    // the native error and report possible effects without claiming success.
    NSString *message=nil;
    if(err!=kAXErrorSuccess){
        BOOL changed=![axEffectSnapshot(pid,e) isEqual:before];
        message=[NSString stringWithFormat:@"%@ answered %@ (%d). %@ This element offers: %@.",native?:action,axErrorName(err),(int)err,
            changed?@"Observed state changed, but the requested effect is unconfirmed.":@"The requested effect is unconfirmed.",[axActions(e) componentsJoinedByString:@", "]];
    }
    if(err==kAXErrorSuccess)effect=YES;else if(err==kAXErrorActionUnsupported||err==kAXErrorAttributeUnsupported||err==kAXErrorNotImplemented)cause=@"uia_pattern_unavailable";else cause=@"uia_action_failed";
    CFRelease(e);if(err==kAXErrorAPIDisabled)cause=@"accessibility_permission_required";NSMutableDictionary *out=[@{@"ok":(err==kAXErrorSuccess?@YES:@NO),@"effect_possible":((err!=kAXErrorActionUnsupported&&err!=kAXErrorAttributeUnsupported)?@YES:@NO)} mutableCopy];if(cause)out[@"cause"]=cause;if(message)out[@"message"]=message;if(!effect)out[@"effect_possible"]=@NO;return out;
}

AXUIElementRef cu_mac_ax_window(NSDictionary *window, NSString **cause) { return axWindow(window, cause); }
id cu_mac_ax_value(AXUIElementRef element, CFStringRef key) { return axValue(element, key); }
BOOL cu_mac_ax_point(AXUIElementRef element, CGPoint *point) { return axPoint(element, point); }
BOOL cu_mac_ax_size(AXUIElementRef element, CGSize *size) { return axSize(element, size); }
