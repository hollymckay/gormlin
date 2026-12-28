//go:build windows || darwin || linux

/* The referrer of a link the person opened in a tab or window of its own.
 * Gormlin loads that address itself, and CEF's own load call takes no referrer.
 * Chromium's Page.navigate does, and keeps it with the page as a clicked link
 * does: a reload sends it again and document.referrer has it. Chromium applies
 * the policy. The click notes the page's address and referrer policy under a
 * number, and the new browser loads the link with that number. The policy is
 * the one the page's own response asked for; it stays with the document when
 * the page gives itself another address (history.pushState). CEF tells neither a
 * <meta name="referrer"> nor a link's own rel="noreferrer" or referrerpolicy. */
#include "shim_navigation_private.h"
#include "shim_link_referrer.h"
#include "shim_utf16.h"
#include "shim_webmcp.h"
#include "shim_webrtc.h"

enum { LINKS = 32, POLICIES = 64 }; /* the oldest is written over */
typedef struct { unsigned short* s; int n; } text_t;
static struct { int ticket; text_t url, referrer; const char* policy; } links[LINKS]; /* UI thread */
static struct { int browser_id; text_t url; const char* policy; } policies[POLICIES]; /* under held */
static int next_ticket, next_policy;
static LONG held;

static void take(void) { while (!shim_rtc_claim(&held, 1)) {} }
static void leave(void) { shim_life_atomic_store(&held, 0); }

/* Without a fragment: a page's address changes by it, its document does not. */
static int bare(const cef_string_t* s) {
  int n = 0;
  while (s != NULL && s->str != NULL && n < (int)s->length && s->str[n] != '#') n++;
  return n;
}

static void put(text_t* to, const cef_string_t* from, int n) {
  free(to->s);
  to->s = n > 0 ? malloc((size_t)n * sizeof(*to->s)) : NULL;
  to->n = to->s != NULL ? n : 0;
  if (to->s != NULL) memcpy(to->s, from->str, (size_t)n * sizeof(*to->s));
}

static int same(const text_t* a, const cef_string_t* b, int n) {
  return n > 0 && a->n == n && memcmp(a->s, b->str, (size_t)n * sizeof(*a->s)) == 0;
}

static int web(const cef_string_t* s) {
  return s != NULL && (shim_utf16_has_prefix((const unsigned short*)s->str, (int)s->length, "http://") ||
                       shim_utf16_has_prefix((const unsigned short*)s->str, (int)s->length, "https://"));
}

/* The last policy of the list that is known, as the standard says, in Page.navigate's word for it. */
static const char* policy_of(const cef_string_t* header) {
  static const char* const known[][2] = {
    {"no-referrer", "noReferrer"},
    {"no-referrer-when-downgrade", "noReferrerWhenDowngrade"},
    {"origin", "origin"},
    {"origin-when-cross-origin", "originWhenCrossOrigin"},
    {"same-origin", "sameOrigin"},
    {"strict-origin", "strictOrigin"},
    {"strict-origin-when-cross-origin", "strictOriginWhenCrossOrigin"},
    {"unsafe-url", "unsafeUrl"},
  };
  const char* found = "strictOriginWhenCrossOrigin"; /* Chromium's own */
  char word[40];
  int n = 0, length = header != NULL ? (int)header->length : 0;
  for (int i = 0; i <= length; i++) {
    unsigned int c = i < length ? header->str[i] : ',';
    if (c == ',') {
      word[n < (int)sizeof(word) ? n : 0] = 0;
      for (size_t k = 0; k < sizeof(known) / sizeof(known[0]); k++)
        if (strcmp(word, known[k][0]) == 0) found = known[k][1];
      n = 0;
    } else if (c != ' ' && c != '\t' && n < (int)sizeof(word)) {
      word[n++] = (char)(c >= 'A' && c <= 'Z' ? c + 32 : c < 128 ? c : '?');
    }
  }
  return found;
}

/* Under held. */
static void policy_add(int browser_id, const cef_string_t* url, const char* policy) {
  int i = next_policy++ % POLICIES;
  policies[i].browser_id = browser_id;
  policies[i].policy = policy;
  put(&policies[i].url, url, bare(url));
}

/* Under held: the newest for this address, Chromium's own when none is known. */
static const char* policy_at(int browser_id, const cef_string_t* url) {
  for (int back = 1; back <= POLICIES && back <= next_policy; back++) {
    int i = (next_policy - back) % POLICIES;
    if (policies[i].browser_id == browser_id && same(&policies[i].url, url, bare(url))) return policies[i].policy;
  }
  return policy_of(NULL);
}

void shim_link_policy_note(int browser_id, cef_request_t* request, cef_response_t* response) {
  if (request == NULL || response == NULL) return;
  static const unsigned short name[] = {'R','e','f','e','r','r','e','r','-','P','o','l','i','c','y'};
  cef_string_t header_name;
  shim_set_str(&header_name, name, 15);
  cef_string_userfree_t url = request->get_url(request), header = response->get_header_by_name(response, &header_name);
  if (web(url)) {
    take();
    policy_add(browser_id, url, policy_of(header));
    leave();
  }
  if (url != NULL) p_cef_string_userfree_utf16_free(url);
  if (header != NULL) p_cef_string_userfree_utf16_free(header);
}

void shim_link_policy_page(cef_browser_t* browser, cef_frame_t* frame) {
  shim_lifecycle_browser_t* e = shim_lifecycle_find_browser(browser);
  cef_string_userfree_t url = frame->get_url(frame);
  if (e != NULL) {
    take();
    e->link_policy = policy_at(e->browser_id, url);
    leave();
  }
  if (url != NULL) p_cef_string_userfree_utf16_free(url);
}

/* Back shows a page out of Chromium's memory, at the address it had last and with no response. */
void shim_link_policy_moved(cef_browser_t* browser, const cef_string_t* url) {
  shim_lifecycle_browser_t* e = shim_lifecycle_find_browser(browser);
  if (e == NULL || e->link_policy == NULL || !web(url)) return;
  take();
  if (strcmp(policy_at(e->browser_id, url), e->link_policy) != 0) policy_add(e->browser_id, url, e->link_policy);
  leave();
}

int shim_link_referrer_note(cef_browser_t* browser, cef_frame_t* frame, const cef_string_t* url) {
  cef_string_userfree_t page = frame != NULL ? frame->get_url(frame) : NULL;
  int ticket = 0;
  if (web(page) && web(url)) {
    int n = bare(page);
    shim_lifecycle_browser_t* e = frame->is_main(frame) ? shim_lifecycle_find_browser(browser) : NULL;
    const char* policy = e != NULL && e->link_policy != NULL ? e->link_policy : policy_of(NULL);
    ticket = ++next_ticket;
    int i = ticket % LINKS;
    links[i].ticket = ticket;
    links[i].policy = policy;
    put(&links[i].url, url, (int)url->length);
    put(&links[i].referrer, page, n);
  }
  if (page != NULL) p_cef_string_userfree_utf16_free(page);
  return ticket;
}

static int set(cef_dictionary_value_t* params, const char* name, const unsigned short* s, int n) {
  unsigned short key[32];
  cef_string_t k, v;
  int length = 0;
  while (name[length] != 0 && length < 32) { key[length] = (unsigned char)name[length]; length++; }
  shim_set_str(&k, key, length);
  shim_set_str(&v, s, n);
  return params->set_string(params, &k, &v);
}

static int set_word(cef_dictionary_value_t* params, const char* name, const char* word) {
  unsigned short s[32];
  int n = 0;
  while (word[n] != 0 && n < 32) { s[n] = (unsigned char)word[n]; n++; }
  return set(params, name, s, n);
}

int shim_link_referrer_load(cef_browser_t* browser, const cef_string_t* url, int ticket) {
  int i = ticket % LINKS, loads = 0;
  if (ticket <= 0 || links[i].ticket != ticket || !same(&links[i].url, url, (int)url->length)) {
    cef_frame_t* frame = browser->get_main_frame(browser);
    if (frame == NULL) return 0;
    frame->load_url(frame, url);
    frame->base.release(&frame->base);
    return 1;
  }
  cef_browser_host_t* host = browser->get_host(browser);
  cef_dictionary_value_t* params = p_cef_dictionary_value_create != NULL ? p_cef_dictionary_value_create() : NULL;
  if (host != NULL && params != NULL && set(params, "url", url->str, (int)url->length) &&
      set(params, "referrer", links[i].referrer.s, links[i].referrer.n) &&
      set_word(params, "referrerPolicy", links[i].policy) && set_word(params, "transitionType", "link")) {
    cef_string_t method;
    shim_set_str(&method, SHIM_UTF16_LITERAL("Page.navigate"), 13);
    loads = host->execute_dev_tools_method(host, 0, &method, params) != 0; /* CEF adopts params */
  } else if (params != NULL) {
    params->base.release(&params->base);
  }
  if (host != NULL) host->base.release(&host->base);
  return loads;
}
