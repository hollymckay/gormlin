//go:build linux

#include "shim_internal.h"
#include <X11/Xatom.h>
#include <X11/Xutil.h>

/* The small window a page asks for (window.open with a size, a sign-in): the
 * popup is a Chrome child of this plain window, as in the frame on Windows
 * (shim_popup_frame_windows.c). Without it Chromium opened a whole browser
 * window with tabs, in a size of its own (seen Dec 28 2026).
 *
 * A connection of its own owns the frames and hears the window manager. */

#define FRAME_DEFAULT_W 900
#define FRAME_DEFAULT_H 700

typedef struct popup_frame {
  struct popup_frame* next;
  Window window;
  uint64_t token;
  int opener_id, popup_id, browser_id; /* browser_id -1: the popup is not there yet */
  int leaving;                         /* its popup is gone: destroyed once CEF's child is */
} popup_frame_t;

static Display* frames_display;
static Atom wm_take_focus, wm_delete, net_wm_name, utf8_string;
static popup_frame_t* frames;
static XErrorHandler previous_error;

/* A child can be gone before a request about it arrives. */
static int frame_error(Display* display, XErrorEvent* event) {
  if (display == frames_display) return 0;
  return previous_error ? previous_error(display, event) : 0;
}
static int quiets; /* a close asked for from inside the poll can come back in here */
static void quiet(void) {
  if (quiets++ == 0) previous_error = XSetErrorHandler(frame_error);
}
static void loud(void) {
  XSync(frames_display, False);
  if (--quiets > 0) return;
  XErrorHandler displaced = XSetErrorHandler(previous_error);
  if (displaced != frame_error) XSetErrorHandler(displaced);
}

static Window frame_child(Window frame) {
  Window root = 0, parent = 0, child = 0, *children = NULL;
  unsigned int count = 0;
  if (XQueryTree(frames_display, frame, &root, &parent, &children, &count) && count) child = children[0];
  if (children) XFree(children);
  return child;
}

static void frame_fit(popup_frame_t* f, int width, int height) {
  Window child = frame_child(f->window);
  if (child) XMoveResizeWindow(frames_display, child, 0, 0, (unsigned int)width, (unsigned int)height);
}

static int clamp(int value, int low, int high) { return value > high ? (high < low ? low : high) : value < low ? low : value; }

static int frames_open(void) {
  if (frames_display) return 1;
  Display* cef = p_cef_get_xdisplay ? p_cef_get_xdisplay() : NULL;
  frames_display = cef ? XOpenDisplay(DisplayString(cef)) : NULL;
  if (!frames_display) return 0;
  wm_take_focus = XInternAtom(frames_display, "WM_TAKE_FOCUS", False);
  wm_delete = XInternAtom(frames_display, "WM_DELETE_WINDOW", False);
  net_wm_name = XInternAtom(frames_display, "_NET_WM_NAME", False);
  utf8_string = XInternAtom(frames_display, "UTF8_STRING", False);
  return 1;
}

/* Gormlin's icon, as the main window has it (shim_views_icon.c). */
static void frame_icon(Window frame, Window shell) {
  Atom icon = XInternAtom(frames_display, "_NET_WM_ICON", False), type = None;
  int format = 0;
  unsigned long count = 0, more = 0;
  unsigned char* data = NULL;
  if (XGetWindowProperty(frames_display, shell, icon, 0, 1 << 20, False, XA_CARDINAL, &type, &format, &count, &more, &data) == Success &&
      type == XA_CARDINAL && format == 32 && count > 0)
    XChangeProperty(frames_display, frame, icon, XA_CARDINAL, 32, PropModeReplace, data, (int)count);
  if (data) XFree(data);
}

int shim_popup_frame_prepare(int opener_handle, int opener_id, int popup_id,
    const cef_popup_features_t* asked, cef_window_info_t* wi, unsigned int* error) {
  Window shell = (Window)(uintptr_t)shim_views_window_handle(), root, at;
  *error = 1;
  popup_frame_t* f = frames_open() ? calloc(1, sizeof(*f)) : NULL;
  if (!f) return 0;
  f->token = shim_lifecycle_window_reserve(SHIM_WINDOW_POPUP);
  if (!f->token) { free(f); return 0; }
  shim_lifecycle_window_profile(f->token, shim_profile_for_browser(shim_lifecycle_browser_key(opener_handle)));
  quiet();
  root = DefaultRootWindow(frames_display);
  int screen_w = DisplayWidth(frames_display, DefaultScreen(frames_display));
  int screen_h = DisplayHeight(frames_display, DefaultScreen(frames_display));
  int w = clamp(asked && asked->widthSet && asked->width > 0 ? asked->width : FRAME_DEFAULT_W, 100, screen_w);
  int h = clamp(asked && asked->heightSet && asked->height > 0 ? asked->height : FRAME_DEFAULT_H, 100, screen_h);
  /* Where the page asked, else in the middle of Gormlin's window; always on the screen. */
  XWindowAttributes over = {.width = screen_w, .height = screen_h};
  int x = 0, y = 0;
  if (XGetWindowAttributes(frames_display, shell, &over))
    XTranslateCoordinates(frames_display, shell, root, 0, 0, &x, &y, &at);
  x = clamp(asked && asked->xSet ? asked->x : x + (over.width - w) / 2, 0, screen_w - w);
  y = clamp(asked && asked->ySet ? asked->y : y + (over.height - h) / 2, 0, screen_h - h);
  f->window = XCreateSimpleWindow(frames_display, root, x, y, (unsigned int)w, (unsigned int)h, 0, 0,
                                  WhitePixel(frames_display, DefaultScreen(frames_display)));
  XSelectInput(frames_display, f->window, StructureNotifyMask);
  Atom protocols[] = {wm_delete, wm_take_focus};
  XSetWMProtocols(frames_display, f->window, protocols, 2);
  /* A transient window never goes behind the one it belongs to; a link's own window can. */
  if (popup_id <= 0 || !(popup_id & SHIM_LINK_WINDOW_ID)) XSetTransientForHint(frames_display, f->window, shell);
  XSizeHints size = {.flags = PPosition | PSize, .x = x, .y = y, .width = w, .height = h};
  XSetWMNormalHints(frames_display, f->window, &size);
  /* The child takes focus directly (ICCCM globally active). If the manager
   * focuses this frame on a click, the child has focus only under the pointer.
   * Opening the menu then takes that away and Chromium dismisses it (52354818123). */
  XWMHints hints = {.flags = InputHint, .input = False};
  XSetWMHints(frames_display, f->window, &hints);
  frame_icon(f->window, shell);
  loud(); /* CEF uses another connection: the window has to be there for it */
  shim_lifecycle_window_bind(f->token, (uintptr_t)f->window);
  f->opener_id = opener_id;
  f->popup_id = popup_id;
  f->browser_id = -1;
  f->next = frames;
  frames = f;
  wi->parent_window = (cef_window_handle_t)f->window;
  wi->bounds = (cef_rect_t){0, 0, w, h};
  wi->runtime_style = CEF_RUNTIME_STYLE_CHROME; /* must match the opener */
  *error = 0;
  return 1;
}

void* shim_popup_frame_adopt(cef_browser_t* browser, int opener_handle, int opener_id, int* popup_id) {
  shim_lifecycle_browser_t* entry = shim_lifecycle_find_browser(browser);
  (void)opener_handle;
  *popup_id = shim_lifecycle_popup_id(browser);
  for (popup_frame_t* f = frames; f; f = f->next) {
    if (f->browser_id >= 0 || f->leaving || f->opener_id != opener_id || f->popup_id != *popup_id) continue;
    f->browser_id = browser->get_identifier(browser);
    if (entry) entry->root_window_token = f->token; /* what a close with a running download hides */
    return f;
  }
  return NULL;
}

int shim_popup_frame_show(void* frame, cef_browser_t* browser, int opener_handle) {
  popup_frame_t* f = (popup_frame_t*)frame;
  (void)opener_handle;
  if (!shim_lifecycle_window_show_allowed(f->token)) return SHIM_POPUP_FRAME_FENCED;
  quiet();
  XMapRaised(frames_display, f->window);
  loud();
  shim_lifecycle_presented(browser);
  return SHIM_POPUP_FRAME_SHOWN;
}

void shim_popup_frame_title(void* frame, const cef_string_t* title) {
  popup_frame_t* f = (popup_frame_t*)frame;
  char text[256 * 4 + 1];
  int n = 0, length = title ? (int)title->length : 0;
  if (!f) return;
  for (int i = 0; i < length && i < 256; i++) {
    unsigned int c = title->str[i];
    if (c >= 0xD800 && c < 0xDC00 && i + 1 < length && (title->str[i + 1] & 0xFC00) == 0xDC00)
      c = 0x10000 + ((c - 0xD800) << 10) + (title->str[++i] - 0xDC00u);
    if (c < 0x80) text[n++] = (char)c;
    else {
      int more = c < 0x800 ? 1 : c < 0x10000 ? 2 : 3;
      static const unsigned char lead[] = {0, 0xC0, 0xE0, 0xF0};
      text[n++] = (char)(lead[more] | (c >> (6 * more)));
      while (more-- > 0) text[n++] = (char)(0x80 | ((c >> (6 * more)) & 0x3F));
    }
  }
  text[n] = 0;
  quiet();
  XStoreName(frames_display, f->window, text);
  XChangeProperty(frames_display, f->window, net_wm_name, utf8_string, 8, PropModeReplace, (const unsigned char*)text, n);
  loud();
}

/* Off the screen now; destroyed by the poll when CEF's child has left it. */
void shim_popup_frame_release(void* frame) {
  popup_frame_t* f = (popup_frame_t*)frame;
  if (!f || f->leaving) return;
  f->leaving = 1;
  quiet();
  XUnmapWindow(frames_display, f->window);
  loud();
  shim_lifecycle_changed();
}

void shim_popup_frame_abort(int opener_id, int popup_id, int opener_handle) {
  (void)opener_handle;
  for (popup_frame_t* f = frames; f; f = f->next)
    if (f->browser_id < 0 && f->opener_id == opener_id && (popup_id < 0 || f->popup_id == popup_id))
      shim_popup_frame_release(f);
}

static void frame_event(popup_frame_t* f, const XEvent* event) {
  if (event->type == ConfigureNotify) {
    frame_fit(f, event->xconfigure.width, event->xconfigure.height);
  } else if (event->type == ClientMessage && (Atom)event->xclient.data.l[0] == wm_take_focus) {
    Window child = frame_child(f->window);
    if (child) XSetInputFocus(frames_display, child, RevertToParent, (Time)event->xclient.data.l[1]);
  } else if (event->type == ClientMessage && (Atom)event->xclient.data.l[0] == wm_delete) {
    for (shim_lifecycle_browser_t* e = shim_lifecycle_browsers; e; e = e->next) {
      if (!e->browser || e->retired || e->browser_id != f->browser_id) continue;
      e->operator_close = 1;
      (void)shim_lifecycle_close(e->token, shim_lifecycle_attempt, 0); /* the page may ask first */
      return;
    }
  }
}

/* CEF UI thread, with every turn of the message loop. */
void shim_popup_frames_poll(void) {
  int leaving = 0;
  for (popup_frame_t* f = frames; f; f = f->next) leaving |= f->leaving;
  if (!frames || (!leaving && !XPending(frames_display))) return;
  quiet();
  while (XPending(frames_display)) {
    XEvent event;
    XNextEvent(frames_display, &event);
    for (popup_frame_t* f = frames; f; f = f->next)
      if (f->window == event.xany.window) { frame_event(f, &event); break; }
  }
  for (popup_frame_t** at = &frames; *at;) {
    popup_frame_t* f = *at;
    if (!f->leaving || frame_child(f->window)) { at = &f->next; continue; }
    *at = f->next;
    XDestroyWindow(frames_display, f->window);
    shim_lifecycle_window_retire(f->token);
    free(f);
  }
  loud();
}