//go:build windows || darwin || linux

#include "shim_internal.h"
#include "shim_slot_state.h"
#include "shim_fetch.h"

/* Windowless browsers for the agent web_fetch tool and for headless agent browsing. Each one gets its own
 * client (so popups, downloads and rendering are decided here and the
 * daily-driver client is untouched) and its own in-memory request context
 * (empty cache_path: no cookies, cache, logins or storage reach disk, and
 * nothing is shared with the content or shell profiles). Events go to Go as
 * SHIM_EV_FETCH_*; they never reach the tab fan-out. */

#define FETCH_VIEW_W 1280
#define FETCH_VIEW_H 800

static cef_client_t* g_fclient = NULL;
static cef_render_handler_t* g_frender = NULL;
static cef_life_span_handler_t* g_flife = NULL;
static cef_load_handler_t* g_fload = NULL;
static cef_download_handler_t* g_fdownload = NULL;
static cef_request_handler_t* g_frequest = NULL;

/* Accept-Language for one fetch's private browser. Chromium builds the
 * Accept-Language header (and navigator.languages) from the request context's
 * intl.accept_languages preference and overrides a header set on the request:
 * observed on CEF 158 with the TestFetchBrowserAcceptLanguage witness, where
 * set_header_by_name in on_before_resource_load and a set_preference call
 * right after create_context both left the page seeing en-US. Setting the
 * preference from the context's own on_request_context_initialized callback
 * works: CEF runs that callback on the UI thread after create_context returns
 * and before the new browser's first request (witness order, CEF 158). The
 * fetch tool checks navigator.languages on the loaded page and refuses a page
 * that did not get the requested language, so a wrong-language page is never
 * returned silently. */
#define FETCH_LANGUAGE_MAX_UNITS 256

typedef struct {
  cef_request_context_handler_t handler;
  unsigned short language[FETCH_LANGUAGE_MAX_UNITS];
  int language_len;
} fetch_language_context_t;

/* intl.accept_languages is a plain comma list (Chromium adds the q values),
 * so the q parts of the caller's Accept-Language value are dropped and the
 * language order is kept. Returns 1 when the preference was set. */
static int fetch_apply_language_pref(cef_request_context_t* context,
                                     const unsigned short* language,
                                     int language_len) {
  static const unsigned short kPref[] = {'i', 'n', 't', 'l', '.', 'a', 'c', 'c',
                                         'e', 'p', 't', '_', 'l', 'a', 'n', 'g',
                                         'u', 'a', 'g', 'e', 's'};
  unsigned short list[FETCH_LANGUAGE_MAX_UNITS];
  int n = 0, skipping = 0, ok;
  cef_string_t name, value, error;
  cef_value_t* v;
  for (int i = 0; i < language_len && n < FETCH_LANGUAGE_MAX_UNITS; i++) {
    unsigned short c = language[i];
    if (c == ';') { skipping = 1; continue; }
    if (c == ',') { skipping = 0; if (n > 0 && list[n - 1] != ',') list[n++] = ','; continue; }
    if (skipping || c == ' ') continue;
    list[n++] = c;
  }
  while (n > 0 && list[n - 1] == ',') n--;
  if (n == 0 || context->base.set_preference == NULL || p_cef_value_create == NULL)
    return 0;
  v = p_cef_value_create();
  if (v == NULL) return 0;
  shim_set_str(&name, kPref, (int)(sizeof(kPref) / sizeof(kPref[0])));
  shim_set_str(&value, list, n);
  v->set_string(v, &value);
  memset(&error, 0, sizeof(error));
  /* set_preference consumes v's only reference (see shim_profile_prefs.c). */
  ok = context->base.set_preference(&context->base, &name, v, &error);
  if (error.dtor != NULL) error.dtor(error.str);
  return ok ? 1 : 0;
}

/* UI thread, once the fetch's own request context is ready. */
static void CEF_CALLBACK f_language_context_initialized(
    cef_request_context_handler_t* self, cef_request_context_t* request_context) {
  fetch_language_context_t* c = (fetch_language_context_t*)self;
  if (request_context == NULL) return;
  (void)fetch_apply_language_pref(request_context, c->language, c->language_len);
  request_context->base.base.release(&request_context->base.base);
}
static int fetch_handle(cef_browser_t* browser) {
  if (browser == NULL || browser->get_identifier == NULL) return 0;
  return shim_table_find_by_browser_id(browser->get_identifier(browser));
}

static void CEF_CALLBACK f_view_rect(cef_render_handler_t* self,
                                     cef_browser_t* browser, cef_rect_t* rect) {
  (void)self;
  (void)browser;
  rect->x = 0;
  rect->y = 0;
  rect->width = FETCH_VIEW_W;
  rect->height = FETCH_VIEW_H;
  if (browser) browser->base.release(&browser->base);
}

static void CEF_CALLBACK f_paint(cef_render_handler_t* self, cef_browser_t* browser,
                                 cef_paint_element_type_t type, size_t n,
                                 cef_rect_t const* dirty, const void* buffer,
                                 int width, int height) {
  (void)self; (void)n; (void)dirty;
  /* web_fetch never uses pixels; only agent browsers keep their last frame. */
  if (type == PET_VIEW) shim_agent_store_frame(fetch_handle(browser), buffer, width, height);
  if (browser) browser->base.release(&browser->base);
}

/* Lifespan backing hooks borrow their arguments from shim_lifecycle_client.
 * Other installed handlers are direct CEF callbacks and consume each incoming
 * RefPtr once, independently of the slot/census references retained below. */
static int CEF_CALLBACK f_before_popup(
    cef_life_span_handler_t* self, cef_browser_t* browser, cef_frame_t* frame,
    int popup_id, const cef_string_t* target_url,
    const cef_string_t* target_frame_name,
    cef_window_open_disposition_t disposition, int user_gesture,
    const cef_popup_features_t* features, cef_window_info_t* window_info,
    cef_client_t** client, cef_browser_settings_t* settings,
    cef_dictionary_value_t** extra_info, int* no_javascript_access) {
  int h;
  (void)self; (void)frame; (void)popup_id; (void)target_url;
  (void)target_frame_name; (void)disposition; (void)user_gesture;
  (void)features; (void)window_info; (void)client; (void)settings;
  (void)extra_info; (void)no_javascript_access;
  h = fetch_handle(browser);
  if (h != 0) shim_emit_event(h, SHIM_EV_FETCH_POPUP, NULL, 0);
  return 1; /* cancel: popups are refused */
}

static void CEF_CALLBACK f_after_created(cef_life_span_handler_t* self,
                                         cef_browser_t* browser) {
  shim_slot_t* slot;
  (void)self;
  if (g_pending_handle == 0 || browser == NULL) return;
  slot = shim_slot_get(g_pending_handle);
  if (!slot || slot->retiring || slot->browser != NULL) return;
  browser->base.add_ref(&browser->base);
  slot->browser = browser;
  slot->browser_id = browser->get_identifier(browser);
}

static int CEF_CALLBACK f_do_close(cef_life_span_handler_t* self,
                                   cef_browser_t* browser) {
  (void)self;
  (void)browser;
  return 0; /* windowless: CEF destroys it */
}

static void CEF_CALLBACK f_before_close(cef_life_span_handler_t* self,
                                        cef_browser_t* browser) {
  int h;
  (void)self;
  h = fetch_handle(browser);
  if (h == 0) return;
  shim_table_free(h);
  shim_emit_event(h, SHIM_EV_FETCH_CLOSED, NULL, 0);
}

static void CEF_CALLBACK f_load_end(cef_load_handler_t* self,
                                    cef_browser_t* browser, cef_frame_t* frame,
                                    int status) {
  int h;
  (void)self;
  if (frame != NULL && frame->is_main(frame)) {
    h = fetch_handle(browser);
    if (h != 0) shim_emit_event(h, SHIM_EV_FETCH_LOADEND, NULL, status);
  }
  if (frame) frame->base.release(&frame->base);
  if (browser) browser->base.release(&browser->base);
}

static void CEF_CALLBACK f_load_error(cef_load_handler_t* self,
                                      cef_browser_t* browser, cef_frame_t* frame,
                                      cef_errorcode_t code,
                                      const cef_string_t* text,
                                      const cef_string_t* url) {
  int h;
  (void)self; (void)text; (void)url;
  if (frame != NULL && frame->is_main(frame)) {
    h = fetch_handle(browser);
    if (h != 0) shim_emit_event(h, SHIM_EV_FETCH_LOADERROR, NULL, (int)code);
  }
  if (frame) frame->base.release(&frame->base);
  if (browser) browser->base.release(&browser->base);
}

static int CEF_CALLBACK f_can_download(cef_download_handler_t* self,
                                       cef_browser_t* browser,
                                       const cef_string_t* url,
                                       const cef_string_t* method) {
  int h;
  (void)self; (void)url; (void)method;
  h = fetch_handle(browser);
  if (h != 0) shim_emit_event(h, SHIM_EV_FETCH_DOWNLOAD, NULL, 0);
  if (browser) browser->base.release(&browser->base);
  return 0;
}

static int CEF_CALLBACK f_before_download(
    cef_download_handler_t* self, cef_browser_t* browser,
    cef_download_item_t* item, const cef_string_t* name,
    cef_before_download_callback_t* callback) {
  int h;
  (void)self; (void)item; (void)name; (void)callback;
  h = fetch_handle(browser);
  if (h != 0) shim_emit_event(h, SHIM_EV_FETCH_DOWNLOAD, NULL, 0);
  if (callback) callback->base.release(&callback->base);
  if (item) item->base.release(&item->base);
  if (browser) browser->base.release(&browser->base);
  return 0; /* never continued: the download is cancelled */
}

static void CEF_CALLBACK f_render_gone(cef_request_handler_t* self,
                                       cef_browser_t* browser,
                                       cef_termination_status_t status,
                                       int error_code,
                                       const cef_string_t* error_string) {
  int h;
  (void)self; (void)error_code; (void)error_string;
  h = fetch_handle(browser);
  if (h != 0) shim_emit_event(h, SHIM_EV_FETCH_RENDERGONE, NULL, (int)status);
  if (browser) browser->base.release(&browser->base);
}

/* Getters transfer one reference to CEF. */
#define FETCH_GETTER(name, type, global)                  \
  static type* CEF_CALLBACK name(cef_client_t* self) {    \
    (void)self;                                           \
    global->base.add_ref(&global->base);                  \
    return global;                                        \
  }
FETCH_GETTER(f_get_render, cef_render_handler_t, g_frender)
FETCH_GETTER(f_get_life, cef_life_span_handler_t, g_flife)
FETCH_GETTER(f_get_load, cef_load_handler_t, g_fload)
FETCH_GETTER(f_get_download, cef_download_handler_t, g_fdownload)
FETCH_GETTER(f_get_request, cef_request_handler_t, g_frequest)

static void fetch_client_init(void) {
  if (g_fclient != NULL) return;
  g_fclient = (cef_client_t*)shim_rc_new(sizeof(cef_client_t));
  g_frender = (cef_render_handler_t*)shim_rc_new(sizeof(cef_render_handler_t));
  g_flife = (cef_life_span_handler_t*)shim_rc_new(sizeof(cef_life_span_handler_t));
  g_fload = (cef_load_handler_t*)shim_rc_new(sizeof(cef_load_handler_t));
  g_fdownload = (cef_download_handler_t*)shim_rc_new(sizeof(cef_download_handler_t));
  g_frequest = (cef_request_handler_t*)shim_rc_new(sizeof(cef_request_handler_t));
  g_frender->get_view_rect = f_view_rect;
  g_frender->on_paint = f_paint;
  g_flife->on_before_popup = f_before_popup;
  g_flife->on_after_created = f_after_created;
  g_flife->do_close = f_do_close;
  g_flife->on_before_close = f_before_close;
  g_fload->on_load_end = f_load_end;
  g_fload->on_load_error = f_load_error;
  g_fdownload->can_download = f_can_download;
  g_fdownload->on_before_download = f_before_download;
  g_frequest->on_render_process_terminated = f_render_gone;
  g_fclient->get_render_handler = f_get_render;
  g_fclient->get_life_span_handler = f_get_life;
  g_fclient->get_load_handler = f_get_load;
  g_fclient->get_download_handler = f_get_download;
  g_fclient->get_request_handler = f_get_request;
  g_fclient->on_process_message_received = shim_read_client_process_message;
}

static int create_windowless(const unsigned short* url, int url_len,
                             const unsigned short* language, int language_len,
                             int kind) {
  cef_request_context_settings_t rs;
  cef_request_context_t* context;
  fetch_language_context_t* language_context = NULL;
  cef_window_info_t wi;
  cef_browser_settings_t bs;
  cef_string_t u;
  cef_browser_t* browser;
  int handle, previous;
  int language_units = 0;
  shim_creation_begin();
  if (!p_cef_browser_host_create_browser_sync ||
      !p_cef_request_context_create_context)
    return shim_creation_fail("cef_browser_create_api_unavailable");
  fetch_client_init();
  memset(&rs, 0, sizeof(rs));
  rs.size = sizeof(rs); /* cache_path left empty: in memory, nothing persisted */
  if (language != NULL && language_len > 0) {
    language_units = language_len > FETCH_LANGUAGE_MAX_UNITS
                         ? FETCH_LANGUAGE_MAX_UNITS
                         : language_len;
    language_context = (fetch_language_context_t*)shim_nav_rc_new(
        sizeof(cef_request_context_handler_t), sizeof(*language_context));
    if (language_context == NULL)
      return shim_creation_fail("fetch_language_handler_allocation_failed");
    memcpy(language_context->language, language,
           (size_t)language_units * sizeof(unsigned short));
    language_context->language_len = language_units;
    language_context->handler.on_request_context_initialized =
        f_language_context_initialized;
    /* The create call adopts one reference; ours is released below. */
    language_context->handler.base.add_ref(&language_context->handler.base);
  }
  context = p_cef_request_context_create_context(
      &rs, language_context != NULL ? &language_context->handler : NULL);
  if (language_context != NULL)
    language_context->handler.base.release(&language_context->handler.base);
  if (context == NULL) return shim_creation_fail("fetch_context_create_failed");
  if (language_units > 0) (void)fetch_apply_language_pref(context, language, language_units);
  handle = shim_table_alloc();
  if (handle == 0) {
    context->base.base.release(&context->base.base);
    return 0;
  }
  shim_slot_get(handle)->context_kind = kind;
  memset(&wi, 0, sizeof(wi));
  wi.size = sizeof(wi);
  wi.runtime_style = CEF_RUNTIME_STYLE_ALLOY;
  wi.windowless_rendering_enabled = 1;
  wi.bounds.width = FETCH_VIEW_W;
  wi.bounds.height = FETCH_VIEW_H;
  memset(&bs, 0, sizeof(bs));
  bs.size = sizeof(bs);
  bs.windowless_frame_rate = kind == SHIM_CONTEXT_AGENT ? 10 : 5;
  if (kind == SHIM_CONTEXT_AGENT) bs.background_color = 0xFFFFFFFFu; /* opaque white page background */
  shim_set_str(&u, url, url_len);
  cef_client_t* client=shim_lifecycle_client_for(g_fclient,handle,kind);
  if(!client){context->base.base.release(&context->base.base);shim_table_free(handle);return 0;}
  previous = g_pending_handle;
  g_pending_handle = handle;
  /* CEF consumes the client and context transfer references. Any retained
   * browser/lifespan references now own the reservation's final release. */
  browser = p_cef_browser_host_create_browser_sync(&wi, client, &u, &bs,
                                                   NULL, context);
  g_pending_handle = previous;
  if (browser == NULL) {
    shim_table_free(handle);
    return shim_creation_fail("cef_fetch_browser_creation_failed");
  }
  {
    shim_slot_t* slot = shim_slot_get(handle);
    if (slot && !slot->retiring && slot->browser == NULL) {
      slot->browser = browser; /* keeps the returned reference */
      slot->browser_id = browser->get_identifier(browser);
    } else {
      browser->base.release(&browser->base);
    }
  }
  browser = shim_table_get(handle);
  if (browser == NULL) return shim_creation_fail("fetch_browser_retired_during_creation");
  if (!shim_fetch_context_isolated(browser)) {
    /* The retained creation result owns exact-key cleanup after this error. */
    return shim_creation_fail("fetch_context_not_isolated");
  }
  return handle;
}

int shim_create_fetch_browser(const unsigned short* url, int url_len,
                              const unsigned short* language,
                              int language_len) {
  return create_windowless(url, url_len, language, language_len,
                           SHIM_CONTEXT_FETCH);
}

int shim_create_agent_browser(const unsigned short* url, int url_len) {
  return create_windowless(url, url_len, NULL, 0, SHIM_CONTEXT_AGENT);
}

void shim_close_fetch_browser(int handle) {
  cef_browser_t* br = shim_table_get(handle);
  if (br == NULL) return;
  shim_lifecycle_browser_t* entry=shim_lifecycle_find_browser(br);
  if(entry && (entry->kind==SHIM_CONTEXT_FETCH || entry->kind==SHIM_CONTEXT_AGENT))
    shim_lifecycle_close(entry->token,0,1);
}
