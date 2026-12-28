//go:build windows || darwin || linux

#include "shim_internal.h"
#include "shim_presentation_trace.h"
#include "shim_secure_capture.h"
#include "shim_ext.h"
#if defined(__APPLE__)
#include "shim_mac_popup_window.h"
#endif

/*
 * Web-page popups (window.open, target=_blank), routed by CEF's declared
 * disposition. NEW_FOREGROUND_TAB and NEW_BACKGROUND_TAB from a content tab are
 * created as Gormlin tabs (shim_popup_tab_windows.c and its Mac and Linux
 * neighbours); the rest, NEW_POPUP among them, open in a plain Gormlin window
 * (shim_popup_frame_windows.c, shim_popup_frame_linux.c,
 * shim_mac_popup_window_darwin.m). Both keep window.opener, which SSO flows need.
 *
 * Each popup is tracked against its opener so Go can show it and so closing
 * the opener tab closes it. Popups are not in the slot table: their events
 * carry the opener's tab handle and the popup's native browser id.
 */

typedef shim_popup_projection_t popup_t;

static popup_t* popup_find(int browser_id) {
  if (browser_id < 0) return NULL;
  for (shim_lifecycle_browser_t* e=shim_lifecycle_browsers;e;e=e->next)
    if (e->popup.browser && e->popup.browser_id==browser_id) return &e->popup;
  return NULL;
}

/* Re-find after callbacks: close can synchronously retire another entry. */
static popup_t* popup_next(uint64_t after) {
  shim_lifecycle_browser_t* found=NULL;
  for (shim_lifecycle_browser_t* e=shim_lifecycle_browsers;e;e=e->next)
    if(e->popup.browser && e->token>after && (!found || e->token<found->token))found=e;
  return found?&found->popup:NULL;
}

static int link_window(const popup_t* p) {
  shim_lifecycle_browser_t* e = shim_lifecycle_find(p->key);
  return e != NULL && e->popup_id >= 0 && (e->popup_id & SHIM_LINK_WINDOW_ID) != 0;
}

/* The link's own window this one is, or was opened from; NULL for a tab's popup. */
static popup_t* own_window(popup_t* p) {
  while (p != NULL && !link_window(p)) p = popup_find(p->opener_browser_id);
  return p;
}

static int tab_lives(const shim_lifecycle_browser_t* e) {
  return e->handle > 0 && e->browser != NULL && e->kind == SHIM_CONTEXT_CONTENT && !e->retired && !e->closing && !e->kept &&
         !shim_ext_is_control(e->handle);
}

/* The tab this window's questions and downloads are shown with. For a link's own window and the popups it opened that is
 * the tab it came from while that lives, then any other tab of its profile, looked for each time: that one can close too. */
static int owner_of(popup_t* p) {
  popup_t* own = own_window(p);
  if (own == NULL) return p->opener_handle;
  int any = 0;
  for (shim_lifecycle_browser_t* e = shim_lifecycle_browsers; e != NULL; e = e->next) {
    if (!tab_lives(e)) continue;
    if (e->handle == own->opener_handle) return e->handle;
    any = e->handle;
  }
  return any;
}

/* Tab handle that owns this browser as a popup (through any chain), else 0. */
int shim_popup_opener_handle(int browser_id) {
  popup_t* p = popup_find(browser_id);
  return p != NULL ? owner_of(p) : 0;
}

/* A popup already in a Gormlin frame can open another one. */
int shim_popup_has_frame(int browser_id) {
  popup_t* p = popup_find(browser_id);
  return p != NULL && p->frame != NULL;
}

static void close_popup(popup_t* p, int force) {
  (void)force; /* Visible popup dismissal always honors matching Stay. */
  shim_lifecycle_browser_t* entry=shim_lifecycle_find_browser(p->browser);
  if(!entry)return;
  int id=p->browser_id; uint64_t key=entry->token;
  int requested=shim_lifecycle_close(entry->token,shim_lifecycle_attempt,0);
  // close_browser can synchronously re-enter Stay or BeforeClose. Never put
  // a latch back onto a cleared/reused popup record after that callback.
  p=popup_find(id);
  entry=shim_lifecycle_find(key);
  if(p && p->key==key && requested>0 && entry && !entry->retired && !entry->declined)p->closing=1;
}
void shim_popup_close_declined(int browser_id) {
 popup_t* p=popup_find(browser_id);if(p)p->closing=0;
}

/* Emits popup_opened with the target origin and path from the popup's request
 * (matched by the frame's popup id, else the opener's only pending request),
 * else CEF's main-frame URL. aux = browser id | url source << 24. */
static void emit_opened(cef_browser_t* browser, int opener_handle, int opener, int popup_id, int id) {
  static unsigned short buf[SHIM_POPUP_URL_CAP];
  cef_string_t target;
  cef_frame_t* frame;
  cef_string_userfree_t url = NULL;
  int n = shim_popup_request_take(opener, popup_id, buf);
  if (n >= 0) {
    shim_set_str(&target, buf, n);
    shim_emit_event(opener_handle, SHIM_EV_POPUP_OPENED, &target,
                    (id & 0xffffff) | ((popup_id < 0 ? 2 : own_window(popup_find(id)) ? 4 : 1) << 24));
    return;
  }
  frame = browser->get_main_frame(browser);
  if (frame != NULL) {
    url = frame->get_url(frame);
    frame->base.release(&frame->base);
  }
  shim_emit_event(opener_handle, SHIM_EV_POPUP_OPENED, url,
                  (id & 0xffffff) | ((url != NULL && url->length > 0 ? 3 : 0) << 24));
  if (url != NULL) p_cef_string_userfree_utf16_free(url);
}

/* A Secure popup whose frame failed the capture gate: reported refused on the
 * opener (with its target from the request, when known), never opened. */
static void emit_withheld(int opener_handle, int opener, int popup_id) {
  static unsigned short buf[SHIM_POPUP_URL_CAP];
  cef_string_t target;
  int n = shim_popup_request_take(opener, popup_id, buf);
  if (n >= 0) shim_set_str(&target, buf, n);
  shim_emit_event(opener_handle, SHIM_EV_POPUP_REFUSED, n >= 0 ? &target : NULL,
                  SHIM_POPUP_REFUSED_CAPTURE_WITHHELD);
}

/* Returns 1 when browser is a popup that is now tracked. */
int shim_popup_after_created(cef_browser_t* browser) {
  cef_browser_host_t* host;
  int id, opener, popup_id = -1;
  shim_lifecycle_browser_t* entry=shim_lifecycle_find_browser(browser);
  int ours = entry && entry->popup_id >= 0; /* a link's own window is no popup for CEF */
  if (browser == NULL || (!ours && !browser->is_popup(browser))) return 0;
  host = browser->get_host(browser);
  opener = host != NULL ? host->get_opener_identifier(host) : -1;
  if (host != NULL) host->base.release(&host->base);
  if (entry && entry->kind == SHIM_CONTEXT_PRIVATE && entry->popup_id >= 0)
    return shim_private_popup_adopt(entry, browser);
  if(entry){opener=entry->opener_id;popup_id=entry->popup_id;}
  if (entry && entry->secure_devtools) return 1; /* its owned frame has its own show path */
  int try_tab = 1;
#if defined(_WIN32)
  if (entry && entry->profile) try_tab = shim_popup_tab_reserved(opener, popup_id);
#endif
  if (try_tab && shim_popup_tab_adopt(browser, opener)) return 1; /* now a tab, not a popup */
  if(!entry) {
    // Never turn a missing admitted owner into a fake closed popup. The
    // process-level obligation blocks teardown and reports the lost reservation.
    shim_lifecycle_native_reservation_failed();
    return 1;
  }
  entry->popup_capacity_reserved=1;
  popup_t* p=&entry->popup;
  if(p->browser)return 1;
  id = browser->get_identifier(browser);
  browser->base.add_ref(&browser->base);
  p->key=entry->token; p->browser=browser; p->browser_id=id;
  p->opener_browser_id=opener;
  /* The popup owns its frame before anything can show it, so a capture loss
   * reported during the show finds this popup and its frame. */
  p->frame=shim_popup_frame_adopt(browser,p->opener_handle,opener,&popup_id);
  int shown = SHIM_POPUP_FRAME_SHOWN;
  const char* refusal = "capture_unprotected";
  if (p->frame) {
    shown = shim_popup_frame_show(p->frame, browser, p->opener_handle);
  }
#if defined(_WIN32)
  else if (entry->profile) {
    /* Views ignores window_info. Its native popup window is capture-gated by
     * the transient creation hook before Chromium's first show; confirm the
     * same exclusion as we adopt it, and retire it if readback failed. */
    host = browser->get_host(browser);
    HWND hwnd = host ? host->get_window_handle(host) : NULL;
    HWND root = hwnd ? GetAncestor(hwnd, GA_ROOT) : NULL;
    int protected = shim_secure_capture_hwnd_gate(root, entry->popup.opener_handle, id,
                                                   SHIM_SECURE_CAPTURE_POPUP_WINDOW);
    if (host) host->base.release(&host->base);
    if (!protected) {
      if (root && root != (HWND)(uintptr_t)shim_views_window_handle())
        shim_secure_transient_withhold(root, entry->profile);
      int hidden = hwnd && shim_window_native_hide((uintptr_t)hwnd);
      refusal = "capture_unprotected";
      shim_secure_surface_receipt("popup_window", (char*)refusal,
                                  hidden ? "show_refused" : "hide_unconfirmed",
                                  entry->profile, id, 0);
      shown = SHIM_POPUP_FRAME_REFUSED;
    } else shim_lifecycle_presented(browser);
  }
#endif
  if(shown==SHIM_POPUP_FRAME_FENCED){
    p->withheld=1;
    shim_popup_request_drop(opener,popup_id,0);
    int rc=shim_lifecycle_close(entry->token,shim_lifecycle_attempt,SHIM_LIFECYCLE_CLOSE_NEVER_SHOWN);
    if(rc<=0)shim_secure_surface_receipt("popup_window","secure_signed_out","close_failed",entry->profile,id,rc);
    return 1;
  }
  if(shown==SHIM_POPUP_FRAME_REFUSED){
    /* Never shown, so nothing to ask about leaving: retire it forcibly, no
     * beforeunload, and report it refused rather than opened. */
    p->withheld=1;p->closing=1;
    emit_withheld(p->opener_handle,opener,popup_id);
    int rc=shim_lifecycle_close(entry->token,shim_lifecycle_attempt,SHIM_LIFECYCLE_CLOSE_NEVER_SHOWN);
    shim_secure_surface_receipt("popup_window", (char*)refusal,
                                rc>0 ? "close_requested" : "close_failed", entry->profile, id, rc>0 ? 0 : rc);
    return 1;
  }
  emit_opened(browser,p->opener_handle,opener,popup_id,id);
  return 1;
}

/* Ends the questions of this browser's page and closes the popups it opened. */
static void close_dependents(int id) {
  shim_page_permission_browser_closed(id);
  shim_jsdialog_browser_closed(id);
  /* Pending descendants keep their exact reservation/URL/frame until CEF's
   * own abort or creation callback, including callbacks after this opener. */
  for(shim_lifecycle_browser_t* e=shim_lifecycle_browsers;e;e=e->next)
    if(e->opener_id==id && !e->created && !e->retired)e->close_on_created=1;
  uint64_t cursor=0;
  for(popup_t* child;(child=popup_next(cursor))!=NULL;) {
    cursor=child->key;
    if(child->opener_browser_id!=id)continue;
    if(link_window(child)){child->opener_browser_id=-1;child->opener_handle=0;} /* a window of its own stays */
    else close_popup(child,1);
  }
}

static void emit_closed(int opener_handle, int id) {
  shim_emit_event(opener_handle, SHIM_EV_POPUP_CLOSED, NULL, id);
  shim_presentation_event(SHIM_PRESENTATION_POPUP_CLOSED, opener_handle);
}

void shim_page_access_browser_kept(cef_browser_t* browser) {
  int id = browser->get_identifier(browser);
  close_dependents(id);
  popup_t* p = popup_find(id);
  if (p == NULL || p->withheld) return;
  p->withheld = p->closing = 1; /* closed for the person, and not reported again */
  emit_closed(owner_of(p), id);
}

/* Closes popups opened by this browser, then forgets it if it is a popup. */
void shim_page_access_browser_closing(cef_browser_t* browser) {
  int id = browser->get_identifier(browser);
  close_dependents(id);
  popup_t* p = popup_find(id);
  if (p == NULL) return;
  int owner=owner_of(p);
  popup_t closed=*p;
  memset(p,0,sizeof(*p)); /* Clear before any native/event reentry. */
  if(!closed.withheld)emit_closed(owner, id);
  shim_popup_frame_release(closed.frame);
  closed.browser->base.release(&closed.browser->base);
}

void shim_popup_address(cef_browser_t* browser, const cef_string_t* url) {
  popup_t* p = popup_find(browser->get_identifier(browser));
  if (p == NULL) return;
#if defined(__linux__)
  shim_lifecycle_bind_browser_window(shim_lifecycle_find_browser(browser)); /* it has its own window now */
#endif
  shim_emit_event(owner_of(p), SHIM_EV_POPUP_ADDRESS, url, p->browser_id);
}

void shim_popup_title(cef_browser_t* browser, const cef_string_t* title) {
#if defined(__APPLE__)
  shim_mac_popup_title(browser->get_identifier(browser), title);
#endif
  popup_t* p = popup_find(browser->get_identifier(browser));
  if (p == NULL) return;
  int handle=owner_of(p), id=p->browser_id;
  shim_popup_frame_title(p->frame, title);
  shim_emit_event(handle, SHIM_EV_POPUP_TITLE, title, id);
}

int shim_popup_tracked(int browser_id) { return popup_find(browser_id) != NULL; }

#if defined(_WIN32)
int shim_popup_capture_lost(int browser_id) {
  popup_t* p = popup_find(browser_id);
  if (p == NULL || p->withheld) return 0;
  shim_lifecycle_browser_t* entry = shim_lifecycle_find_browser(p->browser);
  if (entry == NULL) return 0;
  /* Supersedes an ordinary close waiting on Leave/Stay (shim_lifecycle_close). */
  p->closing = 1;
  int rc=shim_lifecycle_close(entry->token, shim_lifecycle_attempt, SHIM_LIFECYCLE_CLOSE_CAPTURE_LOST);
  if(rc<=0){ /* still open and hidden: drop the latch, so X can close it */
    shim_secure_surface_receipt("popup_window",rc==-2?"capture_lost_quit_declined":rc==-4?"capture_lost_no_browser_host":"capture_lost_browser_not_open","close_failed",entry->profile,browser_id,rc);
    if((p=popup_find(browser_id))!=NULL)p->closing=0;
  }
  return rc>0;
}
#endif

/* Shutdown: no popup may outlive the browser process's teardown. */
void shim_popup_close_all(void) {
  uint64_t cursor=0;
  for(popup_t* p;(p=popup_next(cursor))!=NULL;) {cursor=p->key;close_popup(p,1);}
}

/* The tab stays (final tab goes Home) but its popups close with it; a link's own window stays. Returns
 * how many popup closes were issued. CEF UI thread only. */
int shim_popup_close_for_opener(int handle) {
  int n = 0;
  if (handle <= 0) return 0;
  cef_browser_t* opener=shim_table_get(handle);
  int opener_id=opener?opener->get_identifier(opener):-1;
  for(shim_lifecycle_browser_t* e=shim_lifecycle_browsers;e;e=e->next)
    if(e->opener_id==opener_id && !e->created && !e->retired)e->close_on_created=1;
  uint64_t cursor=0;
  for(popup_t* p;(p=popup_next(cursor))!=NULL;) {
    cursor=p->key;
    if(p->opener_handle!=handle || p->closing || own_window(p))continue;
    close_popup(p,1);n++;
  }
  return n;
}

/* One popup window an app link left blank. 1 when its close was issued, 0
 * when it is not tracked or already closing. CEF UI thread only. */
int shim_popup_close_one(int browser_id) {
  popup_t* p = popup_find(browser_id);
  if (p == NULL || p->closing) return 0;
  close_popup(p, 1);
  return 1;
}

#if defined(_WIN32)
extern void goCefPopupWindowClose(int opener_handle, int browser_id, int outcome);

/* The operator closed a popup's frame (or CEF's teardown posted WM_CLOSE to
 * it). Returns 0 when no popup lives in it, so the frame destroys itself. */
int shim_popup_frame_close_requested(void* frame, int may_request) {
  uint64_t cursor=0;
  for(popup_t* p;(p=popup_next(cursor))!=NULL;) {
    cursor=p->key;
    if(p->frame!=frame)continue;
    int outcome = p->closing || !may_request ? 2 : 1;
    goCefPopupWindowClose(owner_of(p), p->browser_id, outcome);
    if (outcome == 1) {
      /* Marked before the ask, which can raise the page's beforeunload at
       * once; dropped again if no close is in progress afterwards. */
      uint64_t key = p->key;
      shim_lifecycle_browser_t* entry = shim_lifecycle_find(key);
      if (entry) entry->operator_close = 1;
      close_popup(p, 0); /* runs the page's beforeunload */
      entry = shim_lifecycle_find(key);
      if (entry && !entry->closing) entry->operator_close = 0;
    }
    return 1;
  }
  goCefPopupWindowClose(0, -1, 3);
  return 0;
}
#endif
