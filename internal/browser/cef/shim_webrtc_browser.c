//go:build windows || darwin || linux

/* The browser process's half of the WebRTC rule (shim_webrtc.h). UI thread. */
#include "shim_navigation_private.h"
#include "shim_webrtc.h"
#include "shim_download.h"

extern void goCefWebRTC(int browser_id, unsigned long long nonce, int ruled, int attempt);

static shim_lifecycle_browser_t* find_entry(int browser_id) {
  for (shim_lifecycle_browser_t* e = shim_lifecycle_browsers; e; e = e->next)
    if (e->created && !e->retired && e->browser_id == browser_id) return e;
  return NULL;
}

/* value 0 clears the browser's entry. */
static int write_rule(int browser_id, LONG value) {
  int slot = -1;
  if (shim_rtc_rules == NULL) return 0;
  for (int i = 0; i < 256; i++) {
    LONG v = shim_life_atomic_load(&shim_rtc_rules->rules[i]);
    if (v >> 2 == browser_id) { slot = i; break; }
    if (v == 0 && slot < 0) slot = i;
  }
  if (slot < 0) return value == 0;
  shim_life_atomic_store(&shim_rtc_rules->rules[slot], value);
  return 1;
}

void shim_rtc_arm(int armed) {
  if (shim_rtc_rules != NULL) shim_life_atomic_store(&shim_rtc_rules->armed, armed != 0);
}

int shim_rtc_rule(int browser_id) {
  int rule = shim_rtc_lookup(browser_id);
  return rule < 0 ? SHIM_RTC_ALLOW : rule;
}

int shim_rtc_set(int browser_id, int rule) {
  shim_lifecycle_browser_t* e = find_entry(browser_id);
  int before = shim_rtc_rule(browser_id);
  if (e == NULL) return rule != SHIM_RTC_DENY;
  if (rule == SHIM_RTC_PAGE && before != SHIM_RTC_DENY) return 1;
  /* A document on its way was started for someone else. */
  if (rule == SHIM_RTC_DENY && before != SHIM_RTC_DENY && e->rtc_navigating)
    e->browser->stop_load(e->browser);
  /* A popup's entry stays: without one its opener's rule is its own. */
  return write_rule(browser_id, rule == SHIM_RTC_ALLOW && e->opener_id <= 0 ? 0 : (LONG)(browser_id * 4 + rule));
}

/* A popup's first document exists in its opener's renderer before the host can
 * write a rule for it, so the popup carries its opener's name. */
void shim_rtc_popup(cef_browser_t* opener, cef_dictionary_value_t** extra) {
  cef_string_t key;
  shim_lifecycle_browser_t* o = shim_lifecycle_find_browser(opener);
  if (o == NULL || o->kind == SHIM_CONTEXT_SECURE || extra == NULL) return; /* no agent drives those */
  if (*extra == NULL && p_cef_dictionary_value_create != NULL) *extra = p_cef_dictionary_value_create();
  if (*extra == NULL) return;
  shim_set_str(&key, SHIM_RTC_OPENER, SHIM_RTC_OPENER_LEN);
  (*extra)->set_int(*extra, &key, browser_id(opener));
}

void shim_rtc_created(shim_lifecycle_browser_t* e) {
  e->rtc_fresh = e->opener_id <= 0;
  if (e->opener_id > 0)
    write_rule(e->browser_id, (LONG)(e->browser_id * 4 +
        (shim_rtc_rule(e->opener_id) == SHIM_RTC_DENY ? SHIM_RTC_DENY : SHIM_RTC_ALLOW)));
}

void shim_rtc_forget(int browser_id) { write_rule(browser_id, 0); }

typedef struct { int value, sent; unsigned long long nonce; } check_t;
static void check_frame(cef_frame_t* frame, void* arg) {
  check_t* c = (check_t*)arg;
  if (frame->is_valid(frame) && shim_rtc_send(frame, PID_RENDERER, SHIM_RTC_CHECK, c->value, c->nonce)) c->sent++;
}

/* No page script ever ran in a tab that has only been empty, or in a page of
 * ours. */
static int hosts_no_page(shim_lifecycle_browser_t* e) {
  if (e->rtc_fresh) return 1;
  cef_frame_t* frame = e->browser->get_main_frame(e->browser);
  int ours = shim_frame_url_has_prefix(frame, "gormlin://");
  if (frame != NULL) frame->base.release(&frame->base);
  return ours;
}

int shim_rtc_check(int browser_id, int neutralise, unsigned long long nonce) {
  shim_lifecycle_browser_t* e = find_entry(browser_id);
  check_t c = {neutralise ? SHIM_RTC_NEUTRALISE : SHIM_RTC_LOOK, 0, nonce};
  if (e == NULL) return 0;
  if (hosts_no_page(e)) c.value = SHIM_RTC_TRUST;
  shim_each_frame(e->browser, check_frame, &c);
  return c.sent;
}

int shim_rtc_unsettled(int browser_id) {
  int n = 0;
  for (int i = 0; shim_rtc_docs != NULL && i < 2048; i++) {
    LONG doc = shim_life_atomic_load(&shim_rtc_docs->docs[i].doc);
    if (doc == 0) continue;
    if ((unsigned int)GetTickCount64() - (unsigned int)shim_life_atomic_load(&shim_rtc_docs->docs[i].beat) > SHIM_RTC_DEAD_MS)
      shim_life_atomic_store(&shim_rtc_docs->docs[i].doc, 0);
    else
      n += doc == (LONG)(browser_id * 4);
  }
  return n;
}

int shim_rtc_browser_message(cef_browser_t* browser, cef_frame_t* frame,
    cef_process_id_t source, cef_process_message_t* message) {
  int args[4];
  unsigned long long nonce;
  if (source != PID_RENDERER || browser == NULL || frame == NULL ||
      !shim_rtc_receive(message, args, &nonce)) return 0;
  goCefWebRTC(browser_id(browser), nonce, args[1], args[0] == SHIM_RTC_ATTEMPT);
  return 1;
}

/* --- navigation --- */

void shim_rtc_navigating(cef_browser_t* browser, cef_request_t* request) {
  shim_lifecycle_browser_t* e = shim_lifecycle_find_browser(browser);
  cef_string_userfree_t url = e != NULL && request != NULL ? request->get_url(request) : NULL;
  if (url == NULL) return;
  e->rtc_navigating = !shim_utf16_has_prefix((const unsigned short*)url->str, (int)url->length, "about:blank");
  if (e->rtc_navigating) e->rtc_fresh = 0;
  p_cef_string_userfree_utf16_free((void*)url);
}

void shim_rtc_loaded(cef_browser_t* browser) {
  shim_lifecycle_browser_t* e = shim_lifecycle_find_browser(browser);
  if (e != NULL) e->rtc_navigating = 0;
}

/* The page driving left behind is gone; the next one is nobody's. */
void shim_rtc_committed(cef_browser_t* browser) {
  shim_lifecycle_browser_t* e = shim_lifecycle_find_browser(browser);
  if (e == NULL) return;
  e->rtc_navigating = 0;
  if (shim_rtc_rule(e->browser_id) == SHIM_RTC_PAGE) shim_rtc_set(e->browser_id, SHIM_RTC_ALLOW);
}

/* A document can still arrive unruled: one Chromium was restoring from memory
 * as the rule came. Every arrival is asked. */
void CEF_CALLBACK shim_rtc_frame_attached(cef_frame_handler_t* self,
    cef_browser_t* browser, cef_frame_t* frame, int reattached) {
  (void)self; (void)reattached;
  shim_download_frame_attached(browser, frame);
  if (frame != NULL && shim_rtc_rule(browser_id(browser)) == SHIM_RTC_DENY)
    shim_rtc_send(frame, PID_RENDERER, SHIM_RTC_CHECK, SHIM_RTC_NEUTRALISE, 0);
  if (frame != NULL) frame->base.release(&frame->base);
  if (browser != NULL) browser->base.release(&browser->base);
}
