// Windowless client callbacks share the browser's private handler state.
#ifndef GORMLIN_SHIM_FETCH_BROWSER_CALLBACKS_H
#define GORMLIN_SHIM_FETCH_BROWSER_CALLBACKS_H

static int fetch_handle(cef_browser_t* browser) {
  if (browser == NULL || browser->get_identifier == NULL) return 0;
  return shim_table_find_by_browser_id(browser->get_identifier(browser));
}

/* 1 when a and b are one native browser; is_same consumes a reference to b. */
static int same_browser(cef_browser_t* a, cef_browser_t* b) {
  if (a == NULL || b == NULL) return 0;
  b->base.add_ref(&b->base);
  return a->is_same(a, b);
}

/* The live agent page's exact lifecycle entry, or NULL for a stale, closing,
 * retired or non-agent incarnation. A browser id alone is not identity. */
static shim_lifecycle_browser_t* agent_entry(int handle, unsigned long long token,
                                             int open_only) {
  shim_slot_t* slot = shim_slot_get(handle);
  shim_lifecycle_browser_t* e = shim_lifecycle_find(token);
  if (slot == NULL || slot->retiring || slot->browser == NULL ||
      slot->context_kind != SHIM_CONTEXT_AGENT)
    return NULL;
  if (e == NULL || e->handle != handle || !e->created || e->retired ||
      e->kind != SHIM_CONTEXT_AGENT || e->browser == NULL)
    return NULL;
  if (open_only && (e->closing || e->declined)) return NULL;
  return same_browser(e->browser, slot->browser) ? e : NULL;
}

/* The live agent page of a callback's browser, closing ones included, or NULL. */
static shim_lifecycle_browser_t* agent_page(cef_browser_t* browser) {
  int h = fetch_handle(browser);
  shim_lifecycle_browser_t* e = h != 0 ? shim_lifecycle_find_browser(browser) : NULL;
  return e != NULL && agent_entry(h, e->token, 0) == e ? e : NULL;
}

int shim_agent_sibling_parent_ok(int handle, unsigned long long token) {
  return agent_entry(handle, token, 1) != NULL;
}

/* Address and title are delivered for the exact live agent incarnation only;
 * a callback whose browser is not the slot's current browser is discarded. */
static void agent_metadata(cef_browser_t* browser, int field, const cef_string_t* s,
                           int max_units) {
  int h = fetch_handle(browser);
  shim_slot_t* slot = shim_slot_get(h);
  shim_lifecycle_browser_t* e;
  int len;
  if (slot == NULL || slot->retiring || slot->context_kind != SHIM_CONTEXT_AGENT ||
      !same_browser(browser, slot->browser))
    return;
  e = shim_lifecycle_find_browser(browser);
  if (e == NULL || agent_entry(h, e->token, 0) != e) return;
  len = s != NULL && s->str != NULL ? (int)s->length : 0;
  if (len > max_units) len = max_units;
  goWindowlessMetadata(e->epoch, e->token, h, field, len > 0 ? s->str : NULL, len);
}

static void CEF_CALLBACK f_address_change(cef_display_handler_t* self,
                                          cef_browser_t* browser, cef_frame_t* frame,
                                          const cef_string_t* url) {
  (void)self;
  if (frame != NULL && frame->is_main(frame))
    agent_metadata(browser, 1, url, AGENT_ADDRESS_MAX_UNITS);
  if (frame) frame->base.release(&frame->base);
  if (browser) browser->base.release(&browser->base);
}

static void CEF_CALLBACK f_title_change(cef_display_handler_t* self,
                                        cef_browser_t* browser,
                                        const cef_string_t* title) {
  (void)self;
  agent_metadata(browser, 2, title, AGENT_TITLE_MAX_UNITS);
  if (browser) browser->base.release(&browser->base);
}

/* 1 keeps a page's console text and address out of cef.log: after a TOTP fill they can hold the code. */
static int CEF_CALLBACK f_console_message(cef_display_handler_t* self,
                                          cef_browser_t* browser,
                                          cef_log_severity_t level,
                                          const cef_string_t* message,
                                          const cef_string_t* source, int line) {
  (void)self; (void)level; (void)message; (void)source; (void)line;
  if (browser) browser->base.release(&browser->base);
  return 1;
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
static void fetch_popup_refused(cef_browser_t* browser) {
  int h = fetch_handle(browser);
  if (h != 0) shim_emit_event(h, SHIM_EV_FETCH_POPUP, NULL, 0);
}

/* Modified clicks can bypass on_before_popup and replace the source page. */
static int CEF_CALLBACK f_open_url_from_tab(
    cef_request_handler_t* self, cef_browser_t* browser, cef_frame_t* frame,
    const cef_string_t* target_url, cef_window_open_disposition_t disposition,
    int user_gesture) {
  int cancel = disposition != CEF_WOD_CURRENT_TAB;
  (void)self; (void)target_url; (void)user_gesture;
  if (cancel) fetch_popup_refused(browser);
  if (frame) frame->base.release(&frame->base);
  if (browser) browser->base.release(&browser->base);
  return cancel;
}

static int CEF_CALLBACK f_before_popup(
    cef_life_span_handler_t* self, cef_browser_t* browser, cef_frame_t* frame,
    int popup_id, const cef_string_t* target_url,
    const cef_string_t* target_frame_name,
    cef_window_open_disposition_t disposition, int user_gesture,
    const cef_popup_features_t* features, cef_window_info_t* window_info,
    cef_client_t** client, cef_browser_settings_t* settings,
    cef_dictionary_value_t** extra_info, int* no_javascript_access) {
  (void)self; (void)frame; (void)popup_id; (void)target_url;
  (void)target_frame_name; (void)disposition; (void)user_gesture;
  (void)features; (void)window_info; (void)client; (void)settings;
  (void)extra_info; (void)no_javascript_access;
  fetch_popup_refused(browser);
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
  if (g_fsites) shim_site_context_bind(g_fsites, slot->browser_id); /* its context's workers are its own */
}

static int CEF_CALLBACK f_do_close(cef_life_span_handler_t* self, cef_browser_t* browser) {
  (void)self; (void)browser;
  return 0; /* windowless: CEF destroys it */
}

static void CEF_CALLBACK f_before_close(cef_life_span_handler_t* self, cef_browser_t* browser) {
  int h;
  shim_lifecycle_browser_t* page;
  (void)self;
  h = fetch_handle(browser);
  if (h == 0) return;
  /* Before shim_table_free, which ends the slot that agent_page reads. */
  page = agent_page(browser);
  if (page != NULL) goCefAgentDownloadClosed(page->epoch, page->token, page->handle);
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
    if (h != 0 && !shim_fetch_frame_is_placeholder(h, frame)) shim_emit_event(h, SHIM_EV_FETCH_LOADEND, NULL, status);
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
  (void)self; (void)text;
  shim_fetch_capture_committed(browser, frame, (int)code, url);
  if (frame != NULL && frame->is_main(frame)) {
    h = fetch_handle(browser);
    if (h != 0 && !shim_fetch_placeholder_url(h, url)) shim_emit_event(h, SHIM_EV_FETCH_LOADERROR, NULL, (int)code);
  }
  if (frame) frame->base.release(&frame->base);
  if (browser) browser->base.release(&browser->base);
}

static int CEF_CALLBACK f_can_download(cef_download_handler_t* self,
                                       cef_browser_t* browser,
                                       const cef_string_t* url,
                                       const cef_string_t* method) {
  int h, allowed = 0;
  shim_lifecycle_browser_t* page = agent_page(browser);
  (void)self; (void)url; (void)method;
  if (page != NULL) allowed = goCefAgentDownloadAllowed(page->epoch, page->token, page->handle);
  h = fetch_handle(browser);
  if (h != 0 && !allowed) shim_emit_event(h, SHIM_EV_FETCH_DOWNLOAD, NULL, 0);
  if (browser) browser->base.release(&browser->base);
  return allowed; /* 1 only for an agent page with a store */
}

static int CEF_CALLBACK f_before_download(
    cef_download_handler_t* self, cef_browser_t* browser,
    cef_download_item_t* item, const cef_string_t* name,
    cef_before_download_callback_t* callback) {
  int h, held = 0;
  shim_lifecycle_browser_t* page = agent_page(browser);
  (void)self;
  h = fetch_handle(browser);
  if (page != NULL && item != NULL && callback != NULL) {
    held = shim_agent_download_before(page, item, name, callback);
    callback = NULL; /* Go holds it or has released it */
  }
  if (h != 0 && !held) shim_emit_event(h, SHIM_EV_FETCH_DOWNLOAD, NULL, 0);
  if (callback) callback->base.release(&callback->base);
  if (item) item->base.release(&item->base);
  if (browser) browser->base.release(&browser->base);
  return held; /* 0 is never continued: the download is cancelled */
}

static void CEF_CALLBACK f_download_updated(cef_download_handler_t* self,
                                            cef_browser_t* browser,
                                            cef_download_item_t* item,
                                            cef_download_item_callback_t* callback) {
  shim_lifecycle_browser_t* page = agent_page(browser);
  (void)self;
  if (page != NULL && item != NULL && callback != NULL)
    shim_agent_download_update(page, item, callback); /* takes callback */
  else if (callback)
    callback->base.release(&callback->base);
  if (item) item->base.release(&item->base);
  if (browser) browser->base.release(&browser->base);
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
#endif
