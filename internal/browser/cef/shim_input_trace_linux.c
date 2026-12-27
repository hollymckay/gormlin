//go:build linux

#include "shim_linux_private.h"
#include "shim_views_private.h"
#include "shim_input_trace_linux.h"
#include "shim_window_return.h"
#include <dlfcn.h>

/* XInput2 declarations, mirrored from <X11/extensions/XI2.h> and
 * XInput2.h so the build needs no libXi headers; libXi itself is loaded at
 * runtime, and a system without it reports the observer unavailable. */
enum { TRACE_XI_RAW_KEY_PRESS = 13, TRACE_XI_RAW_KEY_RELEASE = 14,
       TRACE_XI_RAW_BUTTON_PRESS = 15, TRACE_XI_RAW_BUTTON_RELEASE = 16,
       TRACE_XI_ALL_MASTER_DEVICES = 1 };
typedef struct { int deviceid; int mask_len; unsigned char* mask; } trace_xi_mask_t;
/* The leading fields of XIRawEvent, in its order. */
typedef struct {
  int type; unsigned long serial; Bool send_event; Display* display;
  int extension; int evtype; Time time; int deviceid; int sourceid; int detail;
} trace_xi_raw_t;
typedef Status (*trace_xi_select_fn)(Display*, Window, trace_xi_mask_t*, int);
typedef Status (*trace_xi_version_fn)(Display*, int*, int*);

static Display* g_trace;   /* owned; main thread only */
static int g_trace_opcode;
static int g_trace_state;  /* 0 not tried, 1 ready, -1 unavailable */
static const char* g_trace_cause = "not_opened";
static Atom g_net_active;
static int g_trace_x_error;

const char* shim_input_trace_linux_cause(void) { return g_trace_cause; }

static int trace_x_error(Display* dpy, XErrorEvent* event) {
  (void)dpy; (void)event;
  g_trace_x_error = 1; /* a window went away mid-query; drop that event */
  return 0;
}

static int unavailable(const char* cause) {
  g_trace_cause = cause;
  g_trace_state = -1;
  return -1;
}

int shim_input_trace_linux_open(void) {
  if (g_trace_state != 0) return g_trace_state;
  Display* cef = p_cef_get_xdisplay ? p_cef_get_xdisplay() : NULL;
  const char* name = cef ? DisplayString(cef) : NULL;
  if (!name) return unavailable("cef_x_display_unavailable");
  void* xi = dlopen("libXi.so.6", RTLD_NOW | RTLD_LOCAL);
  if (!xi) return unavailable("libXi_so_6_not_loadable");
  trace_xi_select_fn select_events = (trace_xi_select_fn)dlsym(xi, "XISelectEvents");
  trace_xi_version_fn query_version = (trace_xi_version_fn)dlsym(xi, "XIQueryVersion");
  if (!select_events || !query_version) return unavailable("libXi_symbols_missing");
  Display* dpy = XOpenDisplay(name);
  if (!dpy) return unavailable("observer_x_connection_failed");
  int first_event = 0, first_error = 0;
  if (!XQueryExtension(dpy, "XInputExtension", &g_trace_opcode, &first_event, &first_error)) {
    XCloseDisplay(dpy);
    return unavailable("xinput_extension_missing");
  }
  int major = 2, minor = 2; /* 2.1+ delivers raw events during grabs too */
  if (query_version(dpy, &major, &minor) != Success || major < 2) {
    XCloseDisplay(dpy);
    return unavailable("xinput2_unsupported");
  }
  unsigned char bits[4] = {0};
  const int events[] = { TRACE_XI_RAW_KEY_PRESS, TRACE_XI_RAW_KEY_RELEASE,
                         TRACE_XI_RAW_BUTTON_PRESS, TRACE_XI_RAW_BUTTON_RELEASE };
  for (unsigned int i = 0; i < sizeof(events) / sizeof(events[0]); ++i)
    bits[events[i] >> 3] |= (unsigned char)(1u << (events[i] & 7));
  trace_xi_mask_t mask = { TRACE_XI_ALL_MASTER_DEVICES, (int)sizeof(bits), bits };
  select_events(dpy, DefaultRootWindow(dpy), &mask, 1);
  XFlush(dpy);
  g_net_active = XInternAtom(dpy, "_NET_ACTIVE_WINDOW", False);
  g_trace = dpy;
  g_trace_state = 1;
  g_trace_cause = "";
  return 1;
}

static Window active_window(void) {
  Atom type = None;
  int format = 0;
  unsigned long count = 0, after = 0;
  unsigned char* data = NULL;
  Window out = 0;
  if (XGetWindowProperty(g_trace, DefaultRootWindow(g_trace), g_net_active, 0, 1,
                         False, AnyPropertyType, &type, &format, &count, &after,
                         &data) == Success && data) {
    if (format == 32 && count == 1) out = (Window)((unsigned long*)data)[0];
    XFree(data);
  }
  return out;
}

static int page_for(Window w) {
  if (!w) return 0;
  for (int handle = shim_table_next(0); handle; handle = shim_table_next(handle)) {
    shim_slot_t* slot = shim_slot_get(handle);
    if (!slot || !shim_kind_is_page(slot->context_kind)) continue;
    shim_linux_native_t* state = shim_linux_native(handle);
    if (state && state->browser && w == state->browser)
      return handle;
  }
  return 0;
}

/* Whether a raw event addresses Gormlin: keys while a Gormlin window has
 * focus; buttons and wheel inside the shell's bounds, or anywhere while it is
 * active (Chromium menus and popups are their own top-levels). A window
 * stacked over an inactive Gormlin can be counted as Gormlin's; that only
 * adds a receipt, it never touches the event. */
static int trace_target(int kind, int* handle, unsigned long long* native) {
  Window shell = (Window)(uintptr_t)shim_views_window_handle();
  if (!shell) return 0;
  Window focus = 0;
  int revert = 0;
  XGetInputFocus(g_trace, &focus, &revert);
  int active = focus == shell || active_window() == shell;
  int page = page_for(focus);
  if (kind == 3 || kind == 4) {
    if (page) { *handle = page; *native = focus; return 2; }
    *native = shell;
    return active ? 4 : 0;
  }
  Window root = 0, child = 0, gr = 0;
  int rx = 0, ry = 0, wx = 0, wy = 0, gx = 0, gy = 0;
  unsigned int buttons = 0, width = 0, height = 0, border = 0, depth = 0;
  if (XQueryPointer(g_trace, shell, &root, &child, &rx, &ry, &wx, &wy, &buttons) &&
      XGetGeometry(g_trace, shell, &gr, &gx, &gy, &width, &height, &border, &depth) &&
      wx >= 0 && wy >= 0 && (unsigned int)wx < width && (unsigned int)wy < height) {
    page = page_for(child);
    if (page) { *handle = page; *native = child; return 2; }
    *handle = g_shell_handle > 0 ? g_shell_handle : 0;
    *native = child ? child : shell;
    return 1;
  }
  *native = shell;
  return active ? 4 : 0;
}

int shim_input_trace_linux_poll(shim_input_trace_event_t* out, int cap) {
  if (g_trace_state != 1 || !out || cap <= 0) return 0;
  int n = 0;
  while (n < cap && XPending(g_trace) > 0) {
    XEvent event;
    XNextEvent(g_trace, &event);
    XGenericEventCookie* cookie = &event.xcookie;
    if (cookie->type != GenericEvent || cookie->extension != g_trace_opcode) continue;
    if (!XGetEventData(g_trace, cookie)) continue;
    const trace_xi_raw_t* raw = (const trace_xi_raw_t*)cookie->data;
    int wheel = raw->detail >= 4 && raw->detail <= 7; /* X wheel = buttons 4-7 */
    int kind = 0;
    switch (cookie->evtype) {
      case TRACE_XI_RAW_KEY_PRESS: kind = 3; break;
      case TRACE_XI_RAW_KEY_RELEASE: kind = 4; break;
      case TRACE_XI_RAW_BUTTON_PRESS: kind = wheel ? 5 : 1; break;
      case TRACE_XI_RAW_BUTTON_RELEASE: kind = wheel ? 0 : 2; break;
    }
    unsigned long when = (unsigned long)raw->time;
    XFreeEventData(g_trace, cookie);
    if (!kind) continue;
    int handle = 0;
    unsigned long long native = 0;
    g_trace_x_error = 0;
    XErrorHandler previous = XSetErrorHandler(trace_x_error);
    int role = trace_target(kind, &handle, &native);
    XSetErrorHandler(previous);
    if (!role || g_trace_x_error) continue;
    /* The person pressed inside a page: the keys that follow are the page's. */
    if (kind == 1 && role == 2) shim_linux_page_takes_keyboard(handle);
    out[n].kind = kind;
    out[n].role = role;
    out[n].handle = handle;
    out[n].server_ms = when;
    out[n].native = native;
    ++n;
  }
  return n;
}
