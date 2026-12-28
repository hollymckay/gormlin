//go:build windows || darwin || linux

/* The referrer of a link the person opened in a tab or window of its own.
 * Gormlin loads that address itself, so the page's referrer has to be put on
 * the first request. The click notes the page's address and referrer policy
 * under a number (UI thread); the new browser takes the number before it loads;
 * its main frame's request for that address takes the referrer (IO thread), and
 * CEF applies the policy to it. The policy is the one the page's own response
 * asked for. CEF tells neither a <meta name="referrer"> nor a link's own
 * rel="noreferrer" or referrerpolicy. */
#include "shim_navigation_private.h"
#include "shim_link_referrer.h"

enum { LINKS = 32, POLICIES = 64 }; /* the oldest is written over */
typedef struct { unsigned short* s; int n; } text_t;
static struct { int ticket, browser_id; text_t url, referrer; cef_referrer_policy_t policy; } links[LINKS];
static struct { int browser_id; text_t url; cef_referrer_policy_t policy; } policies[POLICIES];
static int next_ticket, next_policy;
static LONG held;

static void take(void) { while (InterlockedCompareExchange(&held, 1, 0) != 0) {} }
static void leave(void) { InterlockedCompareExchange(&held, 0, 1); }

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

/* The last policy of the list that is known, as the standard says. */
static cef_referrer_policy_t policy_of(const cef_string_t* header) {
  static const struct { const char* name; cef_referrer_policy_t policy; } known[] = {
    {"no-referrer", REFERRER_POLICY_NO_REFERRER},
    {"no-referrer-when-downgrade", REFERRER_POLICY_CLEAR_REFERRER_ON_TRANSITION_FROM_SECURE_TO_INSECURE},
    {"origin", REFERRER_POLICY_ORIGIN},
    {"origin-when-cross-origin", REFERRER_POLICY_ORIGIN_ONLY_ON_TRANSITION_CROSS_ORIGIN},
    {"same-origin", REFERRER_POLICY_CLEAR_REFERRER_ON_TRANSITION_CROSS_ORIGIN},
    {"strict-origin", REFERRER_POLICY_ORIGIN_CLEAR_ON_TRANSITION_FROM_SECURE_TO_INSECURE},
    {"strict-origin-when-cross-origin", REFERRER_POLICY_REDUCE_REFERRER_GRANULARITY_ON_TRANSITION_CROSS_ORIGIN},
    {"unsafe-url", REFERRER_POLICY_NEVER_CLEAR_REFERRER},
  };
  cef_referrer_policy_t found = REFERRER_POLICY_REDUCE_REFERRER_GRANULARITY_ON_TRANSITION_CROSS_ORIGIN; /* Chromium's own */
  char word[40];
  int n = 0, length = header != NULL ? (int)header->length : 0;
  for (int i = 0; i <= length; i++) {
    unsigned int c = i < length ? header->str[i] : ',';
    if (c == ',') {
      word[n < (int)sizeof(word) ? n : 0] = 0;
      for (size_t k = 0; k < sizeof(known) / sizeof(known[0]); k++)
        if (strcmp(word, known[k].name) == 0) found = known[k].policy;
      n = 0;
    } else if (c != ' ' && c != '\t' && n < (int)sizeof(word)) {
      word[n++] = (char)(c >= 'A' && c <= 'Z' ? c + 32 : c < 128 ? c : '?');
    }
  }
  return found;
}

void shim_link_policy_note(int browser_id, cef_request_t* request, cef_response_t* response) {
  if (request == NULL || response == NULL) return;
  static const unsigned short name[] = {'R','e','f','e','r','r','e','r','-','P','o','l','i','c','y'};
  cef_string_t header_name;
  shim_set_str(&header_name, name, 15);
  cef_string_userfree_t url = request->get_url(request), header = response->get_header_by_name(response, &header_name);
  if (web(url)) {
    take();
    int i = next_policy++ % POLICIES;
    policies[i].browser_id = browser_id;
    policies[i].policy = policy_of(header);
    put(&policies[i].url, url, bare(url));
    leave();
  }
  if (url != NULL) p_cef_string_userfree_utf16_free(url);
  if (header != NULL) p_cef_string_userfree_utf16_free(header);
}

int shim_link_referrer_note(cef_browser_t* browser, cef_frame_t* frame, const cef_string_t* url) {
  cef_string_userfree_t page = frame != NULL ? frame->get_url(frame) : NULL;
  int ticket = 0;
  if (web(page) && web(url)) {
    int id = browser_id(browser), n = bare(page);
    take();
    cef_referrer_policy_t policy = policy_of(NULL);
    for (int back = 1; back <= POLICIES && back <= next_policy; back++) {
      int i = (next_policy - back) % POLICIES;
      if (policies[i].browser_id != id || !same(&policies[i].url, page, n)) continue;
      policy = policies[i].policy;
      break;
    }
    ticket = ++next_ticket;
    int i = ticket % LINKS;
    links[i].ticket = ticket;
    links[i].browser_id = 0;
    links[i].policy = policy;
    put(&links[i].url, url, bare(url));
    put(&links[i].referrer, page, n);
    leave();
  }
  if (page != NULL) p_cef_string_userfree_utf16_free(page);
  return ticket;
}

void shim_link_referrer_bind(int ticket, int browser_id) {
  if (ticket <= 0) return;
  take();
  if (links[ticket % LINKS].ticket == ticket) links[ticket % LINKS].browser_id = browser_id;
  leave();
}

void shim_link_referrer_apply(int browser_id, cef_request_t* request) {
  cef_string_userfree_t url = request->get_url(request);
  int n = bare(url);
  text_t referrer = {0};
  cef_referrer_policy_t policy = REFERRER_POLICY_DEFAULT;
  take();
  for (int i = 0; i < LINKS; i++) {
    if (links[i].ticket == 0 || links[i].browser_id != browser_id || browser_id <= 0 || !same(&links[i].url, url, n)) continue;
    referrer = links[i].referrer; /* once: a reload keeps its own */
    policy = links[i].policy;
    links[i].referrer.s = NULL;
    links[i].referrer.n = links[i].ticket = 0;
    break;
  }
  leave();
  if (referrer.n > 0) {
    cef_string_t page;
    shim_set_str(&page, referrer.s, referrer.n);
    request->set_referrer(request, &page, policy);
  }
  free(referrer.s);
  if (url != NULL) p_cef_string_userfree_utf16_free(url);
}
