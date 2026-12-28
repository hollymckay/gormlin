//go:build windows || darwin || linux

/* Find in page: cef_browser_host_t::find reports through the client's find
 * handler. Results carry counts only; the searched text never leaves the
 * shim. Also holds the hard reload (cache-bypassing) call. */
#include "shim_internal.h"
#include "shim_find.h"

static cef_find_handler_t* g_find = NULL;

static void CEF_CALLBACK on_find_result(cef_find_handler_t* self,
                                        cef_browser_t* browser, int identifier,
                                        int count, const cef_rect_t* rect,
                                        int active_ordinal, int final_update) {
  (void)self;
  (void)rect;
  (void)identifier;
  if (browser == NULL) return;
  int handle = shim_table_find_by_browser_id(browser->get_identifier(browser));
  /* CEF handed this callback its own browser reference (find_handler cpptoc);
   * the lookup above was its last use (gormlin_bugs:591). */
  browser->base.release(&browser->base);
  if (handle == 0) return;
  /* From the moment a search starts, Chromium drops the answers to the ones
   * before it (FindTabHelper::DidReceiveFindReply), so what arrives here
   * answers the last search started. Go may have an older answer in its queue. */
  goCefFindResult(handle, shim_slot_get(handle)->find_search, count,
                  active_ordinal, final_update);
}

static cef_find_handler_t* CEF_CALLBACK get_find_handler(cef_client_t* self) {
  (void)self;
  if (g_find == NULL) return NULL;
  g_find->base.add_ref(&g_find->base);
  return g_find;
}

void shim_find_install(cef_client_t* client) {
  if (client == NULL) return;
  g_find = (cef_find_handler_t*)shim_rc_new(sizeof(cef_find_handler_t));
  if (g_find == NULL) return;
  g_find->on_find_result = on_find_result;
  client->get_find_handler = get_find_handler;
}

void shim_find_start(int handle, int search, const unsigned short* text,
                     int len, int forward, int find_next) {
  cef_browser_t* br = shim_table_get(handle);
  if (br == NULL) return;
  cef_browser_host_t* host = br->get_host(br);
  if (host == NULL) return;
  cef_string_t query = {0};
  shim_set_str(&query, text, len);
  shim_slot_get(handle)->find_search = search;
  host->find(host, &query, forward, 0, find_next);
  host->base.release(&host->base);
}

void shim_find_stop(int handle) {
  cef_browser_t* br = shim_table_get(handle);
  if (br == NULL) return;
  cef_browser_host_t* host = br->get_host(br);
  if (host == NULL) return;
  host->stop_finding(host, 0);
  host->base.release(&host->base);
}

void shim_reload_ignore_cache(int handle) {
  cef_browser_t* br = shim_table_get(handle);
  if (br != NULL) br->reload_ignore_cache(br);
}
