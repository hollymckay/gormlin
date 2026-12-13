//go:build windows || darwin || linux

#include "shim_internal.h"
#include "shim_slot_state.h"
#include "shim_fetch_language.h"

/* Accept-Language for one fetch's private browser. Chromium builds the
 * Accept-Language header from the request context's intl.accept_languages
 * preference and overrides a header set on the request. Measured on CEF 158
 * with the TestFetchBrowserAcceptLanguage witness: set_header_by_name in
 * on_before_resource_load and set_preference right after create_context both
 * left the page seeing en-US, and setting the preference from the context's
 * on_request_context_initialized callback raced the browser's first request
 * (ja once, then en-US 5 of 5). So a language fetch's browser is created on an
 * about:blank placeholder and loads its URL only after the callback has set
 * the preference. Witness after that change, waiting for the load end as the
 * fetch tool does: 40 of 40 runs saw Accept-Language ja-JP,ja;q=0.9 with one
 * load end and no load error; navigator.languages followed in 36 of 40, so
 * the tool reports it and never refuses on it. The
 * placeholder's own load events are kept out of the fetch's event stream. */
#define FETCH_LANGUAGE_MAX_UNITS 256

struct shim_fetch_language {
  cef_request_context_handler_t handler;
  unsigned short language[FETCH_LANGUAGE_MAX_UNITS];
  int language_len;
  int initialized; /* the context ran on_request_context_initialized */
  int handle;      /* fetch browser waiting for the language, 0 when none */
  unsigned short url[4100];
  int url_len;
};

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

/* A language fetch's browser starts on about:blank and loads its URL only
 * once the context's language preference is set, because Chromium reads that
 * preference for the request (the witness saw en-US whenever the page's own
 * request raced the init callback). Releases the reference create_windowless
 * kept for this. UI thread. */
static void fetch_language_navigate(shim_fetch_language_t* c) {
  cef_browser_t* browser = shim_table_get(c->handle);
  c->handle = 0;
  if (browser != NULL && browser->get_main_frame != NULL) {
    cef_frame_t* frame = browser->get_main_frame(browser);
    if (frame != NULL) {
      cef_string_t u;
      shim_set_str(&u, c->url, c->url_len);
      frame->load_url(frame, &u);
      frame->base.release(&frame->base);
    }
  }
  c->handler.base.release(&c->handler.base);
}

/* UI thread, once the fetch's own request context is ready. */
static void CEF_CALLBACK f_language_context_initialized(
    cef_request_context_handler_t* self, cef_request_context_t* request_context) {
  shim_fetch_language_t* c = (shim_fetch_language_t*)self;
  if (request_context == NULL) return;
  (void)fetch_apply_language_pref(request_context, c->language, c->language_len);
  request_context->base.base.release(&request_context->base.base);
  c->initialized = 1;
  if (c->handle != 0) fetch_language_navigate(c);
}

/* The about:blank placeholder's own load events are not the fetch's. */
int shim_fetch_placeholder_url(int h, const cef_string_t* url) {
  static const unsigned short kBlank[] = {'a', 'b', 'o', 'u', 't', ':', 'b', 'l', 'a', 'n', 'k'};
  shim_slot_t* slot = shim_slot_get(h);
  if (slot == NULL || !slot->fetch_language || url == NULL || url->str == NULL) return 0;
  if (url->length != sizeof(kBlank) / sizeof(kBlank[0])) return 0;
  return memcmp(url->str, kBlank, sizeof(kBlank)) == 0;
}

static const unsigned short kFetchBlank[] = {'a', 'b', 'o', 'u', 't', ':', 'b', 'l', 'a', 'n', 'k'};


shim_fetch_language_t* shim_fetch_language_new(const unsigned short* language, int language_len,
                                               const unsigned short* url, int url_len) {
  shim_fetch_language_t* c;
  if (language == NULL || language_len <= 0) return NULL;
  c = (shim_fetch_language_t*)shim_nav_rc_new(sizeof(cef_request_context_handler_t), sizeof(*c));
  if (c == NULL) return NULL;
  c->language_len = language_len > FETCH_LANGUAGE_MAX_UNITS ? FETCH_LANGUAGE_MAX_UNITS : language_len;
  memcpy(c->language, language, (size_t)c->language_len * sizeof(unsigned short));
  c->url_len = url_len > (int)(sizeof(c->url) / sizeof(c->url[0])) ? (int)(sizeof(c->url) / sizeof(c->url[0])) : url_len;
  memcpy(c->url, url, (size_t)c->url_len * sizeof(unsigned short));
  c->handler.on_request_context_initialized = f_language_context_initialized;
  /* One reference for create_context to adopt, one kept until the URL is
   * loaded (fetch_language_navigate) or creation fails (shim_fetch_language_drop). */
  c->handler.base.add_ref(&c->handler.base);
  return c;
}

cef_request_context_handler_t* shim_fetch_language_handler(shim_fetch_language_t* c) {
  return c != NULL ? &c->handler : NULL;
}

void shim_fetch_language_drop(shim_fetch_language_t* c) {
  if (c != NULL) c->handler.base.release(&c->handler.base);
}

void shim_fetch_language_attach(shim_fetch_language_t* c, int handle) {
  if (c == NULL) return;
  c->handle = handle;
  if (c->initialized) fetch_language_navigate(c);
}

void shim_fetch_initial_url(shim_fetch_language_t* c, cef_string_t* u, const unsigned short* url, int url_len) {
  if (c != NULL)
    shim_set_str(u, kFetchBlank, (int)(sizeof(kFetchBlank) / sizeof(kFetchBlank[0])));
  else
    shim_set_str(u, url, url_len);
}

int shim_fetch_frame_is_placeholder(int h, cef_frame_t* frame) {
  cef_string_userfree_t url = frame != NULL && frame->get_url != NULL ? frame->get_url(frame) : NULL;
  int placeholder = shim_fetch_placeholder_url(h, url);
  if (url != NULL && p_cef_string_userfree_utf16_free != NULL)
    p_cef_string_userfree_utf16_free((void*)url);
  return placeholder;
}