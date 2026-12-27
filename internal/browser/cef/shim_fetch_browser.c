//go:build windows || darwin || linux

#include "shim_internal.h"
#include "shim_slot_state.h"
#include "shim_fetch.h"
#include "shim_fetch_prefs.h"
#include "shim_site_policy.h"
#include "shim_agent_downloads.h"

/* Windowless browsers for the agent web_fetch tool and for headless agent browsing. Each one gets its own
 * client (so popups, downloads and rendering are decided here and the
 * daily-driver client is untouched) and an in-memory request context
 * (empty cache_path: no cookies, cache, logins or storage reach disk, and
 * nothing is shared with the content or shell profiles). A first page gets a
 * fresh context; an agent sibling gets its live parent page's actual context.
 * Events go to Go as SHIM_EV_FETCH_* and agent address/title through
 * goWindowlessMetadata; they never reach the tab fan-out. */

#define FETCH_VIEW_W 1280
#define FETCH_VIEW_H 800
/* Metadata copies are bounded here, before Go allocates for them. */
#define AGENT_ADDRESS_MAX_UNITS 8192
#define AGENT_TITLE_MAX_UNITS 1024

extern void goWindowlessMetadata(unsigned long long epoch, unsigned long long token,
                                 int handle, int field, const unsigned short* str,
                                 int len);

static cef_client_t* g_fclient = NULL;
static cef_render_handler_t* g_frender = NULL;
static cef_life_span_handler_t* g_flife = NULL;
static cef_load_handler_t* g_fload = NULL;
static cef_download_handler_t* g_fdownload = NULL;
static cef_request_handler_t* g_frequest = NULL;
static cef_request_context_handler_t* g_fsites = NULL; /* UI thread; borrowed for one browser's creation */
static cef_display_handler_t* g_fdisplay = NULL;

#include "shim_fetch_browser_callbacks.h"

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
FETCH_GETTER(f_get_display, cef_display_handler_t, g_fdisplay)

static void fetch_client_init(void) {
  if (g_fclient != NULL) return;
  g_fclient = (cef_client_t*)shim_rc_new(sizeof(cef_client_t));
  g_frender = (cef_render_handler_t*)shim_rc_new(sizeof(cef_render_handler_t));
  g_flife = (cef_life_span_handler_t*)shim_rc_new(sizeof(cef_life_span_handler_t));
  g_fload = (cef_load_handler_t*)shim_rc_new(sizeof(cef_load_handler_t));
  g_fdownload = (cef_download_handler_t*)shim_rc_new(sizeof(cef_download_handler_t));
  g_frequest = (cef_request_handler_t*)shim_rc_new(sizeof(cef_request_handler_t));
  g_fdisplay = (cef_display_handler_t*)shim_rc_new(sizeof(cef_display_handler_t));
  g_fdisplay->on_address_change = f_address_change;
  g_fdisplay->on_title_change = f_title_change;
  g_fdisplay->on_console_message = f_console_message;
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
  shim_fetch_capture_hooks(g_fload, g_frequest);
  g_fdownload->on_download_updated = f_download_updated;
  g_frequest->on_render_process_terminated = f_render_gone;
  g_frequest->on_open_urlfrom_tab = f_open_url_from_tab;
  g_fclient->get_render_handler = f_get_render;
  g_fclient->get_life_span_handler = f_get_life;
  g_fclient->get_load_handler = f_get_load;
  g_fclient->get_download_handler = f_get_download;
  g_fclient->get_request_handler = f_get_request;
  g_fclient->get_display_handler = f_get_display;
  g_fclient->on_process_message_received = shim_read_client_process_message;
}

/* 1 when browser's actual context is expected; consumes expected's reference. */
static int fetch_context_is(cef_browser_t* browser, cef_request_context_t* expected) {
  cef_browser_host_t* host = browser->get_host(browser);
  cef_request_context_t* actual = host != NULL ? host->get_request_context(host) : NULL;
  int same = 0;
  if (actual != NULL) {
    same = actual->is_same(actual, expected);
    expected = NULL;
    actual->base.base.release(&actual->base.base);
  }
  if (expected != NULL) expected->base.base.release(&expected->base.base);
  if (host != NULL) host->base.release(&host->base);
  return same;
}

/* One reference to the exact live agent parent's actual context, acquired only
 * after the parent is revalidated; NULL refuses with no fallback context. */
static cef_request_context_t* sibling_context(int parent, unsigned long long token) {
  shim_lifecycle_browser_t* e = agent_entry(parent, token, 1);
  cef_browser_host_t* host;
  cef_request_context_t* context;
  if (e == NULL) return NULL;
  host = e->browser->get_host(e->browser);
  if (host == NULL) return NULL;
  context = host->get_request_context(host);
  host->base.release(&host->base);
  return context;
}

/* parent is 0 for a first page, or the live agent page whose actual context a
 * sibling shares; parent_token names that page's exact lifecycle entry. */
static int create_windowless(const unsigned short* url, int url_len,
                             int kind, int parent, unsigned long long parent_token) {
  cef_request_context_settings_t rs;
  cef_request_context_t* context;
  cef_request_context_t* expected = NULL;
  cef_window_info_t wi;
  cef_browser_settings_t bs;
  cef_string_t u;
  cef_browser_t* browser;
  int handle, previous;
  shim_creation_begin();
  if (!p_cef_browser_host_create_browser_sync || !p_cef_request_context_create_context)
    return shim_creation_fail("cef_browser_create_api_unavailable");
  fetch_client_init();
  g_fsites = NULL;
  if (parent != 0) {
    if (!shim_agent_sibling_parent_ok(parent, parent_token))
      return shim_creation_fail("sibling_parent_unavailable");
    context = sibling_context(parent, parent_token);
    if (context == NULL) return shim_creation_fail("sibling_context_unavailable");
  } else {
    memset(&rs, 0, sizeof(rs));
    rs.size = sizeof(rs); /* cache_path left empty: in memory, nothing persisted */
    g_fsites = shim_site_context_handler(0);
    if (g_fsites == NULL) return shim_creation_fail("site_context_handler_allocation_failed");
    context = p_cef_request_context_create_context(&rs, g_fsites);
    if (context == NULL) return shim_creation_fail("fetch_context_create_failed");
  }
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
  if (parent != 0) {
    /* Kept to compare with the sibling's actual context, then consumed. */
    expected = context;
    expected->base.base.add_ref(&expected->base.base);
  }
  previous = g_pending_handle;
  g_pending_handle = handle;
  /* CEF consumes the client and context transfer references. Any retained
   * browser/lifespan references now own the reservation's final release. */
  browser = p_cef_browser_host_create_browser_sync(&wi, client, &u, &bs, NULL, context);
  g_fsites = NULL;
  g_pending_handle = previous;
  if (browser == NULL) {
    if (expected) expected->base.base.release(&expected->base.base);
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
  if (browser == NULL) {
    if (expected) expected->base.base.release(&expected->base.base);
    return shim_creation_fail("fetch_browser_retired_during_creation");
  }
  /* The retained creation result owns exact-key cleanup after either error. */
  if (!shim_fetch_context_isolated(browser)) {
    if (expected) expected->base.base.release(&expected->base.base);
    return shim_creation_fail("fetch_context_not_isolated");
  }
  if (expected && !fetch_context_is(browser, expected))
    return shim_creation_fail("sibling_context_not_shared");
  return handle;
}

int shim_create_fetch_browser(const unsigned short* url, int url_len) {
  return create_windowless(url, url_len, SHIM_CONTEXT_FETCH, 0, 0);
}

int shim_create_agent_browser(const unsigned short* url, int url_len) {
  return create_windowless(url, url_len, SHIM_CONTEXT_AGENT, 0, 0);
}

int shim_create_agent_sibling(int parent, unsigned long long parent_token,
                              const unsigned short* url, int url_len) {
  if (parent <= 0 || parent_token == 0) {
    shim_creation_begin();
    return shim_creation_fail("sibling_parent_unavailable");
  }
  return create_windowless(url, url_len, SHIM_CONTEXT_AGENT, parent,
                           parent_token);
}

void shim_close_fetch_browser(int handle) {
  cef_browser_t* br = shim_table_get(handle);
  if (br == NULL) return;
  shim_lifecycle_browser_t* entry=shim_lifecycle_find_browser(br);
  if(entry && (entry->kind==SHIM_CONTEXT_FETCH || entry->kind==SHIM_CONTEXT_AGENT))
    shim_lifecycle_close(entry->token,0,1);
}
