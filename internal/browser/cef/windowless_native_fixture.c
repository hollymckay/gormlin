//go:build cefnativefixture && linux

#include "shim_internal.h"
#include "shim_fetch.h"

/* Offline native boundary for windowless_native_pages_test.go: fake CEF entry
 * points and fake browser, host, frame and request-context objects whose
 * references are counted. Compiled only with -tags cefnativefixture, so no
 * shipped build contains it. Every function runs on the test's UI goroutine. */

#define FX_MAX 64

typedef struct {
  int refs, add_refs, releases, acquired, destroyed, over_released, in_memory;
} fx_context_stats_t;
typedef struct {
  int creates, contexts, acquisitions, over_released, browsers;
} fx_counts_t;

typedef struct {
  cef_request_context_t api;
  int id;
  fx_context_stats_t s;
  cef_request_context_handler_t* handler; /* adopted from create_context */
} fx_context_t;

typedef struct fx_browser fx_browser_t;
typedef struct { cef_browser_host_t api; fx_browser_t* owner; } fx_host_t;
typedef struct { cef_frame_t api; } fx_frame_t;
struct fx_browser {
  cef_browser_t api;
  int serial, id, refs, over_released, close_requests, closed, destroyed;
  fx_context_t* context; /* the reference CEF adopted at creation */
  cef_client_t* client;  /* the reference CEF adopted at creation */
  fx_host_t host;
  fx_frame_t frame;
};

extern void goFixtureNotify(int kind, int serial);

static fx_context_t* contexts[FX_MAX + 1];
static fx_browser_t* browsers[FX_MAX + 1];
static fx_counts_t counts;
static int fail_next_create, reuse_id, next_id;

static void CEF_CALLBACK ctx_add(cef_base_ref_counted_t* b) {
  fx_context_t* c = (fx_context_t*)b;
  c->s.refs++;
  c->s.add_refs++;
}
static int CEF_CALLBACK ctx_release(cef_base_ref_counted_t* b) {
  fx_context_t* c = (fx_context_t*)b;
  c->s.releases++;
  if (c->s.refs <= 0) {
    c->s.over_released++;
    counts.over_released++;
    return 0;
  }
  if (--c->s.refs) return 0;
  c->s.destroyed = 1;
  if (c->handler) c->handler->base.release(&c->handler->base);
  c->handler = NULL;
  return 1;
}
static int CEF_CALLBACK ctx_one(cef_base_ref_counted_t* b) { return ((fx_context_t*)b)->s.refs == 1; }
static int CEF_CALLBACK ctx_any(cef_base_ref_counted_t* b) { return ((fx_context_t*)b)->s.refs > 0; }
static int CEF_CALLBACK ctx_is_same(cef_request_context_t* self, cef_request_context_t* other) {
  int same = self == other;
  if (other) other->base.base.release(&other->base.base);
  return same;
}
static cef_string_userfree_t CEF_CALLBACK ctx_cache_path(cef_request_context_t* self) {
  static const unsigned short disk[] = {'f', 'x'};
  cef_string_userfree_t path;
  if (((fx_context_t*)self)->s.in_memory) return NULL;
  path = calloc(1, sizeof(*path));
  if (path == NULL) return NULL;
  path->str = malloc(sizeof(disk));
  if (path->str) memcpy(path->str, disk, sizeof(disk));
  path->length = path->str ? 2 : 0;
  return path;
}
static void fx_userfree_free(void* p) {
  cef_string_userfree_t path = p;
  if (path == NULL) return;
  free(path->str);
  free(path);
}

static cef_request_context_t* fx_create_context(const cef_request_context_settings_t* settings,
                                                cef_request_context_handler_t* handler) {
  fx_context_t* c;
  if (counts.contexts >= FX_MAX || (c = calloc(1, sizeof(*c))) == NULL) {
    if (handler) handler->base.release(&handler->base);
    return NULL;
  }
  c->id = ++counts.contexts;
  c->s.refs = 1;
  c->s.in_memory = settings == NULL || settings->cache_path.length == 0;
  c->handler = handler;
  c->api.base.base.size = sizeof(cef_request_context_t);
  c->api.base.base.add_ref = ctx_add;
  c->api.base.base.release = ctx_release;
  c->api.base.base.has_one_ref = ctx_one;
  c->api.base.base.has_at_least_one_ref = ctx_any;
  c->api.is_same = ctx_is_same;
  c->api.is_sharing_with = ctx_is_same;
  c->api.get_cache_path = ctx_cache_path;
  contexts[c->id] = c;
  return &c->api;
}

static void CEF_CALLBACK br_add(cef_base_ref_counted_t* b) { ((fx_browser_t*)b)->refs++; }
static int CEF_CALLBACK br_release(cef_base_ref_counted_t* b) {
  fx_browser_t* br = (fx_browser_t*)b;
  if (br->refs <= 0) {
    br->over_released++;
    return 0;
  }
  if (--br->refs) return 0;
  br->destroyed = 1; /* memory is kept so a stale callback can still name it */
  return 1;
}
static int CEF_CALLBACK br_one(cef_base_ref_counted_t* b) { return ((fx_browser_t*)b)->refs == 1; }
static int CEF_CALLBACK br_any(cef_base_ref_counted_t* b) { return ((fx_browser_t*)b)->refs > 0; }
static int CEF_CALLBACK br_id(cef_browser_t* self) { return ((fx_browser_t*)self)->id; }
static int CEF_CALLBACK br_is_same(cef_browser_t* self, cef_browser_t* that) {
  int same = self == that;
  if (that) that->base.release(&that->base);
  return same;
}
/* The host and frame are part of their browser; their counts are not asserted. */
static void CEF_CALLBACK part_add(cef_base_ref_counted_t* b) { (void)b; }
static int CEF_CALLBACK part_release(cef_base_ref_counted_t* b) { (void)b; return 0; }
static int CEF_CALLBACK part_any(cef_base_ref_counted_t* b) { (void)b; return 1; }
static cef_browser_host_t* CEF_CALLBACK br_host(cef_browser_t* self) {
  return &((fx_browser_t*)self)->host.api;
}
static cef_request_context_t* CEF_CALLBACK host_context(cef_browser_host_t* self) {
  fx_context_t* c = ((fx_host_t*)self)->owner->context;
  if (c == NULL) return NULL;
  c->s.acquired++;
  counts.acquisitions++;
  c->api.base.base.add_ref(&c->api.base.base);
  return &c->api;
}
static void CEF_CALLBACK host_close(cef_browser_host_t* self, int force) {
  fx_browser_t* b = ((fx_host_t*)self)->owner;
  (void)force;
  b->close_requests++;
  goFixtureNotify(1, b->serial);
}
static cef_window_handle_t CEF_CALLBACK host_window(cef_browser_host_t* self) {
  (void)self;
  return 0;
}
static int CEF_CALLBACK frame_main(cef_frame_t* self) { (void)self; return 1; }

static void life_call(fx_browser_t* b, int created) {
  cef_life_span_handler_t* life = b->client->get_life_span_handler(b->client);
  if (life == NULL) return;
  b->api.base.add_ref(&b->api.base); /* CEF passes each callback its own reference */
  if (created) life->on_after_created(life, &b->api);
  else life->on_before_close(life, &b->api);
  life->base.release(&life->base);
}

static cef_browser_t* fx_create_browser(const cef_window_info_t* wi, cef_client_t* client,
                                        const cef_string_t* url, const cef_browser_settings_t* bs,
                                        cef_dictionary_value_t* extra, cef_request_context_t* context) {
  fx_browser_t* b;
  (void)wi; (void)url; (void)bs; (void)extra;
  counts.creates++;
  if (fail_next_create || counts.browsers >= FX_MAX || (b = calloc(1, sizeof(*b))) == NULL) {
    fail_next_create = 0;
    /* CEF consumes the client and context transfers on failure too. */
    if (client) client->base.release(&client->base);
    if (context) context->base.base.release(&context->base.base);
    return NULL;
  }
  b->serial = ++counts.browsers;
  b->id = reuse_id ? reuse_id : ++next_id;
  reuse_id = 0;
  b->refs = 1; /* CEF's own */
  b->context = (fx_context_t*)context;
  b->client = client;
  b->api.base.size = sizeof(cef_browser_t);
  b->api.base.add_ref = br_add;
  b->api.base.release = br_release;
  b->api.base.has_one_ref = br_one;
  b->api.base.has_at_least_one_ref = br_any;
  b->api.get_identifier = br_id;
  b->api.is_same = br_is_same;
  b->api.get_host = br_host;
  b->host.owner = b;
  b->host.api.base.size = sizeof(cef_browser_host_t);
  b->host.api.base.add_ref = part_add;
  b->host.api.base.release = part_release;
  b->host.api.base.has_at_least_one_ref = part_any;
  b->host.api.get_request_context = host_context;
  b->host.api.close_browser = host_close;
  b->host.api.get_window_handle = host_window;
  b->frame.api.base.size = sizeof(cef_frame_t);
  b->frame.api.base.add_ref = part_add;
  b->frame.api.base.release = part_release;
  b->frame.api.base.has_at_least_one_ref = part_any;
  b->frame.api.is_main = frame_main;
  browsers[b->serial] = b;
  life_call(b, 1);
  goFixtureNotify(2, b->serial);
  b->api.base.add_ref(&b->api.base); /* the returned reference */
  return &b->api;
}

void fx_install(void) {
  for (int i = 0; i <= FX_MAX; i++) contexts[i] = NULL, browsers[i] = NULL;
  memset(&counts, 0, sizeof(counts));
  fail_next_create = reuse_id = 0;
  p_cef_browser_host_create_browser_sync = fx_create_browser;
  p_cef_request_context_create_context = fx_create_context;
  p_cef_string_userfree_utf16_free = fx_userfree_free;
}

int fx_host_start(unsigned long long epoch) {
  static const unsigned short content[] = {'c'}, shell[] = {'s'};
  shim_lifecycle_initialize(epoch);
  return shim_contexts_start(content, 1, shell, 1);
}
void fx_host_stop(void) { shim_contexts_stop(); }
void fx_fail_next_create(void) { fail_next_create = 1; }
void fx_reuse_browser_id(int serial) { reuse_id = browsers[serial] ? browsers[serial]->id : 0; }
fx_counts_t fx_counts(void) { return counts; }
fx_context_stats_t fx_context_stats(int id) {
  fx_context_stats_t none = {0};
  return id > 0 && id <= FX_MAX && contexts[id] ? contexts[id]->s : none;
}
int fx_browser_context(int serial) {
  fx_browser_t* b = serial > 0 && serial <= FX_MAX ? browsers[serial] : NULL;
  return b && b->context ? b->context->id : 0;
}
int fx_browser_refs(int serial) {
  fx_browser_t* b = serial > 0 && serial <= FX_MAX ? browsers[serial] : NULL;
  return b ? b->refs + 1000 * b->over_released : -1;
}

/* BeforeClose, then CEF's own references, unless linger keeps the native
 * object (and its client) alive for a late callback until fx_destroy. */
void fx_destroy(int serial) {
  fx_browser_t* b = browsers[serial];
  if (b == NULL || b->client == NULL) return;
  cef_client_t* client = b->client;
  fx_context_t* context = b->context;
  b->client = NULL;
  client->base.release(&client->base);
  if (context) context->api.base.base.release(&context->api.base.base);
  b->api.base.release(&b->api.base);
}
void fx_finish_close(int serial, int linger) {
  fx_browser_t* b = browsers[serial];
  if (b == NULL || b->closed) return;
  b->closed = 1;
  life_call(b, 0);
  if (!linger) fx_destroy(serial);
}

/* Main-frame address (field 1) or title (field 2) through the browser's own
 * client; 0 when that client has no display handler. */
int fx_metadata(int serial, int field, const unsigned short* s, int n) {
  fx_browser_t* b = browsers[serial];
  cef_display_handler_t* display;
  cef_string_t value = {(char16_t*)s, (size_t)n, NULL};
  if (b == NULL || b->client == NULL || b->client->get_display_handler == NULL) return 0;
  display = b->client->get_display_handler(b->client);
  if (display == NULL) return 0;
  b->api.base.add_ref(&b->api.base);
  if (field == 1) {
    if (display->on_address_change) display->on_address_change(display, &b->api, &b->frame.api, &value);
  } else if (display->on_title_change) {
    display->on_title_change(display, &b->api, &value);
  }
  display->base.release(&display->base);
  return 1;
}
