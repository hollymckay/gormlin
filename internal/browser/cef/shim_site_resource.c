//go:build windows || darwin || linux

/* The site check's native half: resource handlers that can hold a request
 * while Go resolves its host, the request-context handler service workers
 * reach, and the settlement of held requests. CEF hands each callback its own
 * reference to every ref-counted argument; each releases it once, on every
 * exit (CALLBACK_REFS.md). */
#include "shim_navigation_private.h"
#include "shim_ext.h"
#include "shim_page_access_internal.h"
#include "shim_link_referrer.h"
#include "include/capi/cef_task_capi.h"

extern int goCefSiteCheck(int browser_id, int private_scope, int hop,
                          unsigned short* url, int len,
                          unsigned short* initiator, int initiator_len,
                          void* callback);
extern void goCefSiteFrameOrigin(unsigned long long token, unsigned short* url, int len);

int (*p_cef_post_task)(cef_thread_id_t, cef_task_t*);
static LONG site_active, site_callbacks;

void shim_site_set_active(int active) { shim_life_atomic_store(&site_active, active != 0); }
int shim_site_active(void) { return shim_life_atomic_load(&site_active) != 0; }
int shim_site_callbacks(void) { return (int)shim_life_atomic_load(&site_callbacks); }

static void release_args(cef_browser_t* browser, cef_frame_t* frame,
                         cef_request_t* request) {
  if (request != NULL) request->base.release(&request->base);
  if (frame != NULL) frame->base.release(&frame->base);
  if (browser != NULL) browser->base.release(&browser->base);
}

/* --- UI-thread hooks --- */

int shim_site_refused(cef_browser_t* browser, const cef_string_t* url, int hop) {
  return shim_site_active() && browser != NULL && url != NULL &&
         goCefSiteCheck(browser_id(browser), 0, hop, (unsigned short*)url->str,
                        (int)url->length, NULL, 0, NULL) == SHIM_SITE_DENY;
}

int shim_site_request_refused(cef_browser_t* browser, cef_frame_t* frame,
                              cef_request_t* request, int is_redirect) {
  if (!shim_site_active() || request == NULL) return 0;
  cef_string_userfree_t url = request->get_url(request);
  int refused = shim_site_refused(browser, url,
      !frame_is_main(frame) ? SHIM_SITE_FRAME :
      is_redirect ? SHIM_SITE_REDIRECT : SHIM_SITE_NAVIGATION);
  if (url != NULL) p_cef_string_userfree_utf16_free((void*)url);
  return refused;
}

/* --- IO-thread request check --- */

/* CEF calls this for the request and again for each redirect it follows. */
static cef_return_value_t CEF_CALLBACK site_before_resource_load(
    cef_resource_request_handler_t* self, cef_browser_t* browser,
    cef_frame_t* frame, cef_request_t* request, cef_callback_t* callback) {
  shim_site_request_t* site = &((shim_site_handler_t*)self)->site;
  int redirected = site->loads++ > 0, verdict = SHIM_SITE_ALLOW;
  if (!redirected && site->hop == SHIM_SITE_NAVIGATION && request != NULL) shim_link_referrer_apply(site->browser_id, request);
  if (shim_site_active() && request != NULL && callback != NULL) {
    cef_string_userfree_t url = request->get_url(request);
    if (url != NULL) {
      int hop = redirected && site->hop == SHIM_SITE_NAVIGATION ? SHIM_SITE_REDIRECT : site->hop;
      /* Taken before Go can hand the callback to another thread. */
      callback->base.add_ref(&callback->base);
      InterlockedIncrement(&site_callbacks);
      verdict = goCefSiteCheck(site->browser_id, site->private_scope, hop,
                               (unsigned short*)url->str, (int)url->length,
                               site->initiator, site->initiator_len, callback);
      if (verdict != SHIM_SITE_PENDING) {
        callback->base.release(&callback->base);
        InterlockedDecrement(&site_callbacks);
      }
      p_cef_string_userfree_utf16_free((void*)url);
    }
  }
  if (callback != NULL) callback->base.release(&callback->base);
  release_args(browser, frame, request);
  return verdict == SHIM_SITE_DENY ? RV_CANCEL
       : verdict == SHIM_SITE_PENDING ? RV_CONTINUE_ASYNC : RV_CONTINUE;
}

void shim_site_request_init(shim_site_handler_t* h, cef_browser_t* browser,
                            int hop, const cef_string_t* initiator) {
  int truncated = 0;
  h->site.hop = hop;
  h->site.browser_id = browser_id(browser);
  h->site.initiator_len = copy_string(initiator, h->site.initiator, &truncated);
  if (truncated) h->site.initiator_len = 0;
  h->handler.on_before_resource_load = site_before_resource_load;
}

cef_resource_request_handler_t* shim_site_handler(cef_browser_t* browser,
    cef_frame_t* frame, int is_navigation, const cef_string_t* initiator) {
  if (!shim_site_active()) return NULL;
  shim_site_handler_t* h = (shim_site_handler_t*)shim_nav_rc_new(
      sizeof(cef_resource_request_handler_t), sizeof(*h));
  if (h == NULL) return NULL;
  shim_site_request_init(h, browser, !is_navigation ? SHIM_SITE_RESOURCE :
      frame_is_main(frame) ? SHIM_SITE_NAVIGATION : SHIM_SITE_FRAME, initiator);
  shim_file_serve(&h->handler); /* CEF asks one handler: a gated page's file comes from it too */
  return &h->handler;
}

/* --- request contexts: worker requests --- */

cef_resource_request_handler_t* shim_site_worker_request(cef_browser_t* browser,
    cef_frame_t* frame, cef_request_t* request, const cef_string_t* initiator,
    int private_scope, int browser_id) {
  shim_site_handler_t* h = NULL;
  /* A request with a browser was already offered to that browser's client. */
  if (browser == NULL && shim_site_active())
    h = (shim_site_handler_t*)shim_nav_rc_new(
        sizeof(cef_resource_request_handler_t), sizeof(*h));
  if (h != NULL) {
    shim_site_request_init(h, NULL, SHIM_SITE_WORKER, initiator);
    h->site.browser_id = browser_id;
    h->site.private_scope = private_scope;
  }
  release_args(browser, frame, request);
  return h != NULL ? &h->handler : NULL;
}

typedef struct {
  cef_request_context_handler_t handler;
  LONG browser_id;
  int private_scope;
} site_context_handler_t;

static cef_resource_request_handler_t* CEF_CALLBACK context_resource_handler(
    cef_request_context_handler_t* self, cef_browser_t* browser,
    cef_frame_t* frame, cef_request_t* request, int is_navigation,
    int is_download, const cef_string_t* request_initiator,
    int* disable_default_handling) {
  site_context_handler_t* h = (site_context_handler_t*)self;
  (void)is_navigation; (void)is_download; (void)disable_default_handling;
  return shim_site_worker_request(browser, frame, request, request_initiator,
      h->private_scope, (int)shim_life_atomic_load(&h->browser_id));
}

cef_request_context_handler_t* shim_site_context_handler(int private_scope) {
  site_context_handler_t* h = (site_context_handler_t*)shim_nav_rc_new(
      sizeof(cef_request_context_handler_t), sizeof(*h));
  if (h == NULL) return NULL;
  h->private_scope = private_scope;
  h->handler.get_resource_request_handler = context_resource_handler;
  return &h->handler;
}

void shim_site_context_bind(cef_request_context_handler_t* handler, int browser_id) {
  if (handler != NULL)
    shim_life_atomic_store(&((site_context_handler_t*)handler)->browser_id, browser_id);
}

/* --- settlement --- */

typedef struct {
  cef_task_t task;
  cef_callback_t* callback;
  int allow;
} site_decision_t;

static void site_settle(cef_callback_t* callback, int allow) {
  if (allow) callback->cont(callback);
  else callback->cancel(callback);
  callback->base.release(&callback->base);
  InterlockedDecrement(&site_callbacks);
}

static void CEF_CALLBACK site_decide_execute(cef_task_t* self) {
  site_decision_t* d = (site_decision_t*)self;
  site_settle(d->callback, d->allow);
}

/* Any thread. The IO-thread task runs after the hook that held the request
 * returned RV_CONTINUE_ASYNC. A task CEF will not take is settled here, so the
 * request is never left to CEF's default for a dropped callback (continue). */
void shim_site_decide(void* callback, int allow) {
  site_decision_t* d = p_cef_post_task != NULL
      ? (site_decision_t*)shim_nav_rc_new(sizeof(cef_task_t), sizeof(*d)) : NULL;
  if (d != NULL) {
    d->callback = (cef_callback_t*)callback;
    d->allow = allow;
    d->task.execute = site_decide_execute;
    /* CEF adopts the task's reference whether or not it takes the task. */
    if (p_cef_post_task(TID_IO, &d->task)) return;
  }
  site_settle((cef_callback_t*)callback, allow);
}

/* --- frame origins, read once when an agent starts driving a tab --- */

/* visit borrows its frame. */
int shim_each_frame(cef_browser_t* browser, void (*visit)(cef_frame_t*, void*), void* arg) {
  if (browser == NULL || p_cef_string_list_alloc == NULL ||
      p_cef_string_list_size == NULL || p_cef_string_list_value == NULL ||
      p_cef_string_list_free == NULL) return 0;
  cef_string_list_t ids = p_cef_string_list_alloc();
  if (ids == NULL) return 0;
  browser->get_frame_identifiers(browser, ids);
  size_t n = p_cef_string_list_size(ids);
  for (size_t i = 0; i < n; i++) {
    cef_string_t id;
    memset(&id, 0, sizeof(id));
    if (!p_cef_string_list_value(ids, i, &id)) continue;
    cef_frame_t* frame = browser->get_frame_by_identifier(browser, &id);
    if (id.dtor != NULL) id.dtor(id.str);
    if (frame == NULL) continue;
    visit(frame, arg);
    frame->base.release(&frame->base);
  }
  p_cef_string_list_free(ids);
  return 1;
}

static void frame_origin(cef_frame_t* frame, void* token) {
  cef_string_userfree_t url = frame->get_url(frame);
  if (url == NULL) return;
  goCefSiteFrameOrigin(*(unsigned long long*)token, (unsigned short*)url->str, (int)url->length);
  p_cef_string_userfree_utf16_free((void*)url);
}
int shim_site_frame_origins(int handle, unsigned long long token) {
  return shim_each_frame(shim_table_get(handle), frame_origin, &token);
}
