//go:build windows || darwin || linux

#include "shim_internal.h"
#include "shim_slot_state.h"
#include "include/capi/cef_cookie_capi.h"

/* A headless agent page's own request-context cookies, for a browser MCP
 * session bound to a persistent profile (agent_cookies.go). The manager is
 * the page's actual context's, never a secure or global profile's. Each
 * visitor and set callback holds its manager until CEF drops it. Every entry
 * runs on the CEF UI thread. */

extern void goCefAgentCookie(unsigned long long request, int count, int total, unsigned short* name, int name_len,
    unsigned short* value, int value_len, unsigned short* domain, int domain_len,
    unsigned short* path, int path_len, int secure, int httponly,
    long long creation, int has_expires, long long expires, int same_site, int priority);
extern void goCefAgentCookiesVisited(unsigned long long request, int count, int total, int capped, int incomplete);
extern void goCefAgentCookieSet(unsigned long long request, int index, int success);

#define AGENT_COOKIE_CAP 10000

typedef struct {
  cef_cookie_visitor_t api;
  LONG refs;
  uint64_t request;
  cef_cookie_manager_t* manager;
  int count, total, capped, incomplete, accepted;
} agent_visitor_t;

typedef struct {
  cef_set_cookie_callback_t api;
  LONG refs;
  uint64_t request;
  cef_cookie_manager_t* manager;
  int index;
  LONG completed;
} agent_set_t;

static LONG agent_ref_read(LONG* p) {
#ifdef _WIN32
  return InterlockedCompareExchange(p, 0, 0);
#else
  return __atomic_load_n(p, __ATOMIC_ACQUIRE);
#endif
}

static unsigned short* agent_str(const cef_string_t* s) {
  static unsigned short empty[1] = {0};
  return s != NULL && s->str != NULL ? (unsigned short*)s->str : empty;
}
static int agent_len(const cef_string_t* s) { return s != NULL && s->str != NULL ? (int)s->length : 0; }

/* The live agent page's cookie manager, add-ref'd, or NULL. */
static cef_cookie_manager_t* agent_manager(int handle) {
  shim_slot_t* slot = shim_slot_get(handle);
  cef_browser_t* br;
  cef_browser_host_t* host;
  cef_request_context_t* context;
  cef_cookie_manager_t* manager = NULL;
  if (slot == NULL || slot->retiring || slot->context_kind != SHIM_CONTEXT_AGENT) return NULL;
  br = shim_table_get(handle);
  if (br == NULL) return NULL;
  host = br->get_host(br);
  if (host == NULL) return NULL;
  context = host->get_request_context(host);
  host->base.release(&host->base);
  if (context == NULL) return NULL;
  if (context->get_cookie_manager != NULL) manager = context->get_cookie_manager(context, NULL);
  context->base.base.release(&context->base.base);
  return manager;
}

static void CEF_CALLBACK av_add_ref(cef_base_ref_counted_t* b) { InterlockedIncrement(&((agent_visitor_t*)b)->refs); }
static int CEF_CALLBACK av_release(cef_base_ref_counted_t* b) {
  agent_visitor_t* v = (agent_visitor_t*)b;
  if (InterlockedDecrement(&v->refs) != 0) return 0;
  goCefAgentCookiesVisited(v->request, v->count, v->total, v->capped, v->incomplete || !v->accepted);
  v->manager->base.release(&v->manager->base);
  free(v);
  return 1;
}
static int CEF_CALLBACK av_has_one(cef_base_ref_counted_t* b) { return agent_ref_read(&((agent_visitor_t*)b)->refs) == 1; }
static int CEF_CALLBACK av_has_any(cef_base_ref_counted_t* b) { return agent_ref_read(&((agent_visitor_t*)b)->refs) >= 1; }

static int CEF_CALLBACK agent_visit(cef_cookie_visitor_t* self, const cef_cookie_t* c, int count, int total, int* delete_cookie) {
  agent_visitor_t* v = (agent_visitor_t*)self;
  if (delete_cookie != NULL) *delete_cookie = 0;
  if (c == NULL || count != v->count || total <= count || (v->count > 0 && v->total != total)) {
    v->incomplete = 1;
    return 0;
  }
  v->total = total;
  if (total > AGENT_COOKIE_CAP) {
    v->capped = 1;
    return 0;
  }
  v->count++;
  goCefAgentCookie(v->request, count, total, agent_str(&c->name), agent_len(&c->name), agent_str(&c->value),
      agent_len(&c->value), agent_str(&c->domain), agent_len(&c->domain), agent_str(&c->path),
      agent_len(&c->path), c->secure, c->httponly, (long long)c->creation.val, c->has_expires,
      (long long)c->expires.val, (int)c->same_site, (int)c->priority);
  return 1;
}

/* 1 when the visit began; goCefAgentCookiesVisited then reports completion,
 * also when it did not begin. */
int shim_agent_cookies_visit(int handle, uint64_t request) {
  cef_cookie_manager_t* manager = agent_manager(handle);
  agent_visitor_t* v;
  int ok;
  if (manager == NULL) return 0;
  v = (agent_visitor_t*)calloc(1, sizeof(*v));
  if (v == NULL) {
    manager->base.release(&manager->base);
    return 0;
  }
  v->api.base.size = sizeof(cef_cookie_visitor_t);
  v->api.base.add_ref = av_add_ref;
  v->api.base.release = av_release;
  v->api.base.has_one_ref = av_has_one;
  v->api.base.has_at_least_one_ref = av_has_any;
  v->api.visit = agent_visit;
  v->refs = 1;
  v->request = request;
  v->manager = manager;
  v->api.base.add_ref(&v->api.base); /* consumed by the call */
  ok = manager->visit_all_cookies(manager, &v->api);
  v->accepted = ok;
  v->api.base.release(&v->api.base);
  return ok;
}

static void CEF_CALLBACK as_add_ref(cef_base_ref_counted_t* b) { InterlockedIncrement(&((agent_set_t*)b)->refs); }
static int CEF_CALLBACK as_release(cef_base_ref_counted_t* b) {
  agent_set_t* s = (agent_set_t*)b;
  if (InterlockedDecrement(&s->refs) != 0) return 0;
  if (agent_ref_read(&s->completed) == 0) goCefAgentCookieSet(s->request, s->index, 0);
  s->manager->base.release(&s->manager->base);
  free(s);
  return 1;
}
static int CEF_CALLBACK as_has_one(cef_base_ref_counted_t* b) { return agent_ref_read(&((agent_set_t*)b)->refs) == 1; }
static int CEF_CALLBACK as_has_any(cef_base_ref_counted_t* b) { return agent_ref_read(&((agent_set_t*)b)->refs) >= 1; }
static void CEF_CALLBACK agent_set_complete(cef_set_cookie_callback_t* self, int success) {
  agent_set_t* s = (agent_set_t*)self;
  InterlockedIncrement(&s->completed);
  goCefAgentCookieSet(s->request, s->index, success);
}

/* 1 when CEF accepted the cookie for setting; goCefAgentCookieSet reports the
 * result. As shim_secure_cookie_set: an empty domain is a host cookie of
 * url's host, and times are cef_basetime_t microseconds. */
int shim_agent_cookie_set(int handle, uint64_t request, int index,
    const unsigned short* url, int url_len, const unsigned short* name, int name_len,
    const unsigned short* value, int value_len, const unsigned short* domain, int domain_len,
    const unsigned short* path, int path_len, int secure, int httponly,
    long long creation, int has_expires, long long expires, int same_site, int priority) {
  cef_cookie_manager_t* manager = agent_manager(handle);
  agent_set_t* s;
  cef_string_t target;
  cef_cookie_t cookie;
  int ok;
  if (manager == NULL) return 0;
  s = (agent_set_t*)calloc(1, sizeof(*s));
  if (s == NULL) {
    manager->base.release(&manager->base);
    return 0;
  }
  s->api.base.size = sizeof(cef_set_cookie_callback_t);
  s->api.base.add_ref = as_add_ref;
  s->api.base.release = as_release;
  s->api.base.has_one_ref = as_has_one;
  s->api.base.has_at_least_one_ref = as_has_any;
  s->api.on_complete = agent_set_complete;
  s->refs = 1;
  s->request = request;
  s->manager = manager;
  s->index = index;
  memset(&cookie, 0, sizeof(cookie));
  cookie.size = sizeof(cookie);
  shim_set_str(&target, url, url_len);
  shim_set_str(&cookie.name, name, name_len);
  shim_set_str(&cookie.value, value, value_len);
  shim_set_str(&cookie.domain, domain, domain_len);
  shim_set_str(&cookie.path, path, path_len);
  cookie.secure = secure;
  cookie.httponly = httponly;
  cookie.creation.val = creation;
  cookie.has_expires = has_expires;
  cookie.expires.val = expires;
  cookie.same_site = (cef_cookie_same_site_t)same_site;
  cookie.priority = (cef_cookie_priority_t)priority;
  s->api.base.add_ref(&s->api.base); /* consumed by the call */
  ok = manager->set_cookie(manager, &target, &cookie, &s->api);
  s->api.base.release(&s->api.base);
  return ok;
}
