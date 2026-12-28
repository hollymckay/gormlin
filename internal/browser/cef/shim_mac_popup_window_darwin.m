//go:build darwin

#import <AppKit/AppKit.h>
#include "shim_mac_popup_window.h"
#include "include/capi/views/cef_fill_layout_capi.h"
#include "shim_mac_page_window.h"
#include "shim_secure_capture.h"
#include "shim_download.h"

#define POPUP_WINDOWS_MAX 128
typedef struct {
  cef_window_delegate_t api;
  uint64_t token;
  int browser_id, opener_handle, closing, destroyed;
  cef_runtime_style_t style;
  cef_window_t* window;
  cef_browser_view_t* view;
} popup_window_t;

static popup_window_t* g_popup_windows[POPUP_WINDOWS_MAX];

static int popup_registry_add(popup_window_t* popup) {
  for (int i = 0; i < POPUP_WINDOWS_MAX; ++i)
    if (!g_popup_windows[i]) { g_popup_windows[i] = popup; return 1; }
  return 0;
}

static void popup_registry_remove(popup_window_t* popup) {
  for (int i = 0; i < POPUP_WINDOWS_MAX; ++i)
    if (g_popup_windows[i] == popup) g_popup_windows[i] = NULL;
}

void shim_lifecycle_bind_browser_window(shim_lifecycle_browser_t* entry) {
  if (!entry || !entry->window_token || entry->window_bound || !entry->browser ||
      ![NSThread isMainThread]) return;
  cef_browser_host_t* host = entry->browser->get_host(entry->browser);
  NSView* view = host && host->get_window_handle
      ? (NSView*)host->get_window_handle(host) : nil;
  if (host) host->base.release(&host->base);
  NSWindow* window = view ? [view window] : nil;
  if (!window) return;
  shim_lifecycle_window_bind(entry->window_token, (uintptr_t)window);
  entry->window_bound = 1;
}

static cef_runtime_style_t CEF_CALLBACK popup_runtime_style(
    cef_window_delegate_t* self) {
  return ((popup_window_t*)self)->style;
}

/* CEF asks a delegate it gets from C for each of these and takes a missing
 * answer for no: the window had no buttons and no edge to pull. */
static int CEF_CALLBACK popup_window_allows(cef_window_delegate_t* self, cef_window_t* window) {
  (void)self;
  if (window) window->base.base.base.release(&window->base.base.base);
  return 1;
}

/* As large as the page asked for its content to be (800 by 600 when it did not
 * ask), and no larger than its screen. Where the page asked, wholly on the
 * screen that place is on; in the middle of the active one when it did not ask,
 * or no screen is there. A page counts from the top left of the first screen,
 * Cocoa from its bottom left. */
static void popup_window_place(cef_window_t* window, const shim_lifecycle_browser_t* entry) {
  int width = entry->popup_width, height = entry->popup_height, asked = 0;
  NSView* view = (NSView*)window->get_window_handle(window);
  NSWindow* native = [view window];
  NSSize outer = [native frameRectForContentRect:NSMakeRect(0, 0, width > 0 ? width : 800,
                                                            height > 0 ? height : 600)].size;
  NSRect free = [[NSScreen mainScreen] visibleFrame];
  CGFloat x = entry->popup_x_set ? entry->popup_x : NSMidX(free);
  CGFloat y = entry->popup_y_set ? NSMaxY([[[NSScreen screens] firstObject] frame]) - entry->popup_y : NSMidY(free);
  if (entry->popup_x_set || entry->popup_y_set) {
    for (NSScreen* at in [NSScreen screens]) {
      NSRect all = [at frame];
      if (x < NSMinX(all) || x >= NSMaxX(all) || y <= NSMinY(all) || y > NSMaxY(all)) continue;
      free = [at visibleFrame];
      asked = 1;
      break;
    }
  }
  CGFloat w = MIN(outer.width, NSWidth(free)), h = MIN(outer.height, NSHeight(free));
  cef_size_t size = {(int)w, (int)h};
  window->center_window(window, &size);
  if (!asked) return;
  if (!entry->popup_x_set) x = NSMidX(free) - w / 2;
  if (!entry->popup_y_set) y = NSMidY(free) + h / 2; /* the window's upper edge */
  x = MAX(NSMinX(free), MIN(x, NSMaxX(free) - w));
  y = MIN(NSMaxY(free), MAX(y, NSMinY(free) + h));
  [native setFrame:NSMakeRect(x, y - h, w, h) display:NO];
}

static void CEF_CALLBACK popup_window_created(cef_window_delegate_t* self,
                                               cef_window_t* window) {
  popup_window_t* popup = (popup_window_t*)self;
  popup->api.base.base.base.add_ref(&popup->api.base.base.base); /* delegate stack guard */
  window->base.base.base.add_ref(&window->base.base.base); /* callback stack guard */
  if (!popup->window && !popup->destroyed) {
    window->base.base.base.add_ref(&window->base.base.base);
    popup->window = window; /* retain before reentrant BeforeClose */
  }
  cef_browser_t* browser = popup->view ? popup->view->get_browser(popup->view) : NULL;
  if (browser) {
    shim_lifecycle_browser_t* entry = shim_lifecycle_find_browser(browser);
    shim_lifecycle_bind_browser_window(entry);
    browser->base.release(&browser->base);
  }
  (void)window;
  window->base.base.base.release(&window->base.base.base);
  window->base.base.base.release(&window->base.base.base); /* incoming CEF transfer */
  popup->api.base.base.base.release(&popup->api.base.base.base);
}

static int CEF_CALLBACK popup_can_close(cef_window_delegate_t* self,
                                        cef_window_t* window) {
  popup_window_t* popup = (popup_window_t*)self;
  popup->api.base.base.base.add_ref(&popup->api.base.base.base); /* callback stack guard */
  if (popup->closing) {
    if (window) window->base.base.base.release(&window->base.base.base);
    popup->api.base.base.base.release(&popup->api.base.base.base);
    return 1;
  }
  popup->closing = 1; /* Guard synchronous OnBeforeClose re-entry. */
  cef_browser_t* browser = popup->view ? popup->view->get_browser(popup->view) : NULL;
  cef_browser_host_t* host = browser ? browser->get_host(browser) : NULL;
  shim_lifecycle_browser_t* entry = browser ? shim_lifecycle_find_browser(browser) : NULL;
  int allowed = 0;
  if (shim_download_keeps(entry)) shim_lifecycle_close(entry->token, 0, 0); /* hides this window, or asks its page */
  else allowed = host ? host->try_close_browser(host) : 1;
  if (host) host->base.release(&host->base);
  if (browser) browser->base.release(&browser->base);
  if (!allowed) popup->closing = 0;
  (void)window;
  if (window) window->base.base.base.release(&window->base.base.base);
  popup->api.base.base.base.release(&popup->api.base.base.base);
  return allowed;
}

/* macOS gives the keyboard to no window when a popup's closes, and the next click
 * into the page only woke the app up (seen Dec 28 2026). The page that opened it
 * takes the keyboard, or Gormlin's window when that page is not on the screen. */
static void popup_hand_key_back(int opener_handle) {
  dispatch_async(dispatch_get_main_queue(), ^{
    if (![NSApp isActive] || [NSApp keyWindow]) return;
    shim_mac_page_window_make_key(opener_handle);
    if (![NSApp keyWindow]) shim_mac_shell_take_key("popup_closed");
  });
}

void shim_mac_popup_hidden(int browser_id) { popup_hand_key_back(shim_popup_opener_handle(browser_id)); }

static void CEF_CALLBACK popup_window_destroyed(cef_window_delegate_t* self,
                                                 cef_window_t* window) {
  popup_window_t* popup = (popup_window_t*)self;
  popup->api.base.base.base.add_ref(&popup->api.base.base.base); /* callback stack guard */
  popup->destroyed = 1;
  shim_lifecycle_window_retire(popup->token);
  popup->token = 0;
  shim_mac_page_receipt("popup_window_destroyed", 0, popup->browser_id,
      0, 0, 0, 0, 0, "cef_on_window_destroyed");
  popup_hand_key_back(popup->opener_handle);
  popup_registry_remove(popup);
  cef_window_t* owned_window = popup->window;
  cef_browser_view_t* owned_view = popup->view;
  popup->window = NULL;
  popup->view = NULL;
  if (owned_view) owned_view->base.base.release(&owned_view->base.base);
  if (owned_window) owned_window->base.base.base.release(&owned_window->base.base.base);
  if (window) window->base.base.base.release(&window->base.base.base);
  popup->api.base.base.base.release(&popup->api.base.base.base); /* registry owner */
  popup->api.base.base.base.release(&popup->api.base.base.base); /* callback stack guard */
  (void)window;
}

static void popup_close_window(popup_window_t* popup) {
  cef_window_t* window = popup ? popup->window : NULL;
  if (!window) return;
  window->base.base.base.add_ref(&window->base.base.base);
  if (!window->is_closed(window)) window->close(window);
  window->base.base.base.release(&window->base.base.base);
}

/* No window was made: nothing is left that could block the app from quitting. */
static int popup_window_failed(shim_lifecycle_browser_t* entry, popup_window_t* popup,
                               const char* cause) {
  if (entry->window_token) shim_lifecycle_window_retire(entry->window_token);
  entry->window_token = 0;
  if (popup) {
    popup->token = 0;
    popup_registry_remove(popup);
    if (popup->view) popup->view->base.base.release(&popup->view->base.base);
    popup->view = NULL;
    popup->api.base.base.base.release(&popup->api.base.base.base); /* registry owner */
    popup->api.base.base.base.release(&popup->api.base.base.base); /* local create ref */
  }
  shim_mac_page_receipt("popup_window_failed", entry->handle, entry->browser_id,
      0, 0, 0, 0, 0, cause);
  return 0;
}

/* 0: the popup has no window (popup_window_failed has said why). */
static int popup_native_window_create(shim_lifecycle_browser_t* entry,
                                      cef_browser_view_t* view, int is_devtools) {
  if (!entry->window_token) {
    /* Exact tab adoption can fail only after before_popup reserved the
     * asynchronous browser creation. If it falls back here, take its native
     * window token before this callback permits any window effect. */
    entry->window_token = shim_lifecycle_window_reserve(SHIM_WINDOW_POPUP);
    if (entry->window_token)
      shim_lifecycle_window_profile(entry->window_token, entry->profile);
    if (!entry->window_token)
      return popup_window_failed(entry, NULL, "popup_window_reservation_missing");
  }
  popup_window_t* popup = (popup_window_t*)shim_nav_rc_new(
      sizeof(cef_window_delegate_t), sizeof(popup_window_t));
  if (!popup)
    return popup_window_failed(entry, NULL, "popup_window_delegate_allocation_failed");
  popup->token = entry->window_token;
  popup->browser_id = entry->browser_id;
  popup->opener_handle = entry->popup.opener_handle;
  popup->style = view->get_runtime_style
      ? view->get_runtime_style(view) : CEF_RUNTIME_STYLE_DEFAULT;
  popup->view = view;
  view->base.base.add_ref(&view->base.base);
  popup->api.get_window_runtime_style = popup_runtime_style;
  popup->api.on_window_created = popup_window_created;
  popup->api.on_window_destroyed = popup_window_destroyed;
  popup->api.can_close = popup_can_close;
  popup->api.with_standard_window_buttons = popup_window_allows;
  popup->api.can_resize = popup_window_allows;
  popup->api.can_maximize = popup_window_allows;
  popup->api.can_minimize = popup_window_allows;
  popup->api.base.base.base.add_ref(&popup->api.base.base.base); /* registry owner */
  if (!popup_registry_add(popup))
    return popup_window_failed(entry, popup, "popup_window_registry_full");

  popup->api.base.base.base.add_ref(&popup->api.base.base.base); /* CEF call ref */
  cef_window_t* returned = p_cef_window_create_top_level(&popup->api);
  /* A window that was made has been through popup_window_created, which keeps it. */
  if (!returned && !popup->window && !popup->destroyed)
    return popup_window_failed(entry, popup, "cef_window_create_returned_null");
  if (returned && (popup->window || popup->destroyed))
    returned->base.base.base.release(&returned->base.base.base);
  else if (returned) popup->window = returned;
  if (popup->destroyed) {
    popup->api.base.base.base.release(&popup->api.base.base.base);
    return 1;
  }
  cef_window_t* window = popup->window;
  window->base.base.base.add_ref(&window->base.base.base); /* setup stack guard */
  cef_fill_layout_t* layout = window->base.set_to_fill_layout(&window->base);
  if (layout) layout->base.base.release(&layout->base.base);
  if (!popup->destroyed) {
    view->base.base.add_ref(&view->base.base); /* add_child_view consumes this ref */
    window->base.add_child_view(&window->base, &view->base);
    popup->browser_id = entry->browser_id; /* a link's own window makes its browser only here */
  }
  if (!popup->destroyed) popup_window_place(window, entry);
  /* The one native show gate, sign-out first: a popup or DevTools window of a
   * profile a sign-out has hidden is never ordered in, before or after its
   * bind, and is closed. */
  int show_allowed = shim_profile_show_allowed(entry->profile);
  /* Then capture: a secure tab's popup window asks to be left out of screen
   * capture and reads it back before it is shown; Go decides. On macOS Go
   * shows it either way (requested, not proven). On a no it would never be
   * shown: it closes, and Go tells the operator why. */
  if (!popup->destroyed && show_allowed && entry->kind == SHIM_CONTEXT_SECURE) {
    NSView* content = window->get_window_handle ? (NSView*)window->get_window_handle(window) : nil;
    int opener = entry->handle > 0 ? entry->handle : shim_popup_opener_handle(entry->browser_id);
    if (!shim_mac_secure_capture_gate(content ? (void*)[content window] : NULL, opener,
                                      entry->browser_id, SHIM_SECURE_CAPTURE_POPUP_WINDOW)) {
      popup->closing = 1;
      popup_close_window(popup);
      shim_mac_page_receipt("popup_window_withheld", entry->handle, entry->browser_id,
          0, 0, 0, 0, 0, "secure_capture_exclusion_not_read_back");
    }
  }
  if (!popup->destroyed && show_allowed && !popup->closing) window->show(window);
  if (!popup->destroyed) shim_lifecycle_bind_browser_window(entry);
  if (!popup->destroyed && (entry->retired || !show_allowed)) {
    popup->closing = 1;
    popup_close_window(popup);
  }
  window->base.base.base.release(&window->base.base.base);
  if (popup->destroyed) {
    popup->api.base.base.base.release(&popup->api.base.base.base);
    return 1;
  }
  shim_mac_page_receipt("popup_window_created", entry->handle, entry->browser_id,
      0, 0, 0, 0, 0, is_devtools ? "cef_views_devtools" : "cef_views_popup");
  popup->api.base.base.base.release(&popup->api.base.base.base); /* local create ref */
  return 1;
}

/* A popup that got no window cannot be refused any more, and CEF stops the app
 * when its view is in no window at the next step (chrome_browser_delegate.cc
 * AddWebContents; seen Dec 28 2026). It is put into a window that is never shown
 * and closed with it on the next turn of the main loop. The delegate is static:
 * the lack of memory may be what brought the popup here. */
static cef_window_delegate_t g_unseen;
static cef_runtime_style_t g_unseen_style;
static void CEF_CALLBACK unseen_add_ref(cef_base_ref_counted_t* self) { (void)self; }
static int CEF_CALLBACK unseen_release(cef_base_ref_counted_t* self) { (void)self; return 0; }
static int CEF_CALLBACK unseen_has_refs(cef_base_ref_counted_t* self) { (void)self; return 1; }
static cef_runtime_style_t CEF_CALLBACK unseen_style(cef_window_delegate_t* self) {
  (void)self;
  return g_unseen_style;
}

static void popup_close_unseen(cef_browser_view_t* view) {
  g_unseen.base.base.base.size = sizeof(g_unseen);
  g_unseen.base.base.base.add_ref = unseen_add_ref;
  g_unseen.base.base.base.release = unseen_release;
  g_unseen.base.base.base.has_one_ref = unseen_has_refs;
  g_unseen.base.base.base.has_at_least_one_ref = unseen_has_refs;
  g_unseen.get_window_runtime_style = unseen_style;
  g_unseen.can_close = popup_window_allows;
  g_unseen_style = view->get_runtime_style(view);
  cef_window_t* window = p_cef_window_create_top_level(&g_unseen);
  view->base.base.add_ref(&view->base.base); /* add_child_view consumes this ref */
  window->base.add_child_view(&window->base, &view->base);
  shim_lifecycle_callbacks++; /* cef_shutdown waits for this as for a callback */
  dispatch_async(dispatch_get_main_queue(), ^{
    window->close(window);
    window->base.base.base.release(&window->base.base.base);
    shim_lifecycle_callbacks--;
    shim_lifecycle_changed();
  });
}

/* CEF calls this before on_after_created, so the popup is not adopted yet and
 * has no slot to give a window to. Its view must outlive this callback: CEF
 * holds it only weakly and stops the app when it is gone at the next step
 * (chrome_browser_host_impl.cc Attach, NotifyBrowserCreated; Dec 27 2026). The
 * reservation keeps it, and shim_mac_popup_place gives it its window. */
int CEF_CALLBACK shim_mac_popup_view_created(cef_browser_view_delegate_t* self,
    cef_browser_view_t* browser_view, cef_browser_view_t* popup_view, int is_devtools) {
  cef_browser_t* browser = popup_view->get_browser(popup_view);
  shim_lifecycle_browser_t* entry = browser ? shim_lifecycle_reservation(browser) : NULL;
  (void)self;
  if (entry) {
    entry->popup_view = popup_view; /* takes the callback's reference */
    entry->popup_is_devtools = is_devtools;
  } else {
    shim_mac_page_receipt("popup_window_failed", 0, browser ? browser->get_identifier(browser) : 0,
        0, 0, 0, 0, 0, "popup_reservation_missing");
    popup_close_unseen(popup_view);
    popup_view->base.base.release(&popup_view->base.base);
  }
  if (browser) browser->base.release(&browser->base);
  if (browser_view) browser_view->base.base.release(&browser_view->base.base);
  return 1; /* never CEF's own window: it would pass the sign-out and capture checks by */
}

/* From on_after_created, once the popup is adopted: a tab gets its page window,
 * any other popup a window of its own, which then keeps the view. A private one
 * that was not adopted is being closed already (shim_private_popup_adopt). */
void shim_mac_popup_place(shim_lifecycle_browser_t* entry) {
  cef_browser_view_t* view = entry->popup_view;
  if (!view) return;
  entry->popup_view = NULL;
  int private_popup = entry->kind == SHIM_CONTEXT_PRIVATE && entry->popup_id >= 0;
  int placed = entry->handle > 0 ? shim_mac_page_window_for_popup(entry->handle, view)
      : !private_popup && popup_native_window_create(entry, view, entry->popup_is_devtools);
  if (!placed) {
    if (private_popup && entry->handle > 0)
      shim_private_popup_refused(entry->popup.opener_handle, NULL, "popup_window_creation_failed");
    entry->close_on_created = 0; /* closed with the unseen window */
    popup_close_unseen(view);
  }
  view->base.base.release(&view->base.base);
}

int shim_mac_link_window_place(shim_lifecycle_browser_t* entry, cef_browser_view_t* view) {
  return popup_native_window_create(entry, view, 0);
}

void shim_mac_popup_title(int browser_id, const cef_string_t* title) {
  for (int i = 0; i < POPUP_WINDOWS_MAX; ++i) {
    popup_window_t* popup = g_popup_windows[i];
    if (popup && popup->browser_id == browser_id && popup->window)
      popup->window->set_title(popup->window, title);
  }
}

void shim_mac_popup_browser_before_close(cef_browser_t* browser) {
  shim_lifecycle_browser_t* entry = browser ? shim_lifecycle_find_browser(browser) : NULL;
  if (!entry || !entry->window_token) return;
  for (int i = 0; i < POPUP_WINDOWS_MAX; ++i) {
    popup_window_t* popup = g_popup_windows[i];
    if (!popup || popup->token != entry->window_token || !popup->window || popup->closing)
      continue;
    popup->closing = 1;
    popup_close_window(popup);
    shim_mac_page_receipt("popup_window_close_after_before_close", entry->handle,
        entry->browser_id, 0, 0, 0, 0, 0, "on_window_destroyed_will_retire_token");
    return;
  }
}
