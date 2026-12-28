//go:build windows || darwin || linux

/* CEF's LoadURL takes no referrer. LoadRequest from a fresh tab kills its
 * renderer (bad IPC 213, Linux run 52347747076). Set the HTTP referrer in
 * OnBeforeResourceLoad instead. This does not set document.referrer.
 * CEF tells the host a response header, not a meta tag or a link's policy. */
#include "shim_navigation_private.h"
#include "shim_link_referrer.h"
#include "shim_utf16.h"
#include "shim_webrtc.h"

enum { LINKS = 32, RESPONSES = 256 }; /* in flight between callbacks */
#define DEFAULT_POLICY REFERRER_POLICY_REDUCE_REFERRER_GRANULARITY_ON_TRANSITION_CROSS_ORIGIN
typedef struct { unsigned short* s; int n; } text_t;
typedef struct {
  int ticket, browser_id, sent, committed;
  text_t url, referrer;
  cef_referrer_policy_t policy;
} link_t;
static link_t clicks[LINKS]; /* UI thread, until the new browser is ready */
static unsigned next_ticket;

typedef struct {
  int browser_id, main;
  text_t frame, url;
  cef_referrer_policy_t policy;
} response_t;
static response_t responses[RESPONSES];
static unsigned next_response;
static LONG held; /* responses and the links loaded by live browsers, on IO and UI */
typedef struct load_t { link_t link; struct load_t* next; } load_t;
static load_t* loads;

/* A committed frame keeps its policy across pushState and the back-forward cache.
 * CEF destroys its wrapper on leaving the page, even for a cached frame.
 * Back restores the same frame identifier without a response (52351637505).
 * Keep the last 256 detached policies separately from the live frames. */
typedef struct document_t {
  int browser_id;
  text_t frame;
  cef_referrer_policy_t policy;
  struct document_t* next;
} document_t;
static document_t* documents;
static document_t detached[RESPONSES];
static unsigned next_detached;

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

/* The last recognized policy in the list wins. */
static cef_referrer_policy_t policy_of(const cef_string_t* header) {
  static const struct { const char* name; cef_referrer_policy_t policy; } known[] = {
    {"no-referrer", REFERRER_POLICY_NO_REFERRER},
    {"no-referrer-when-downgrade", REFERRER_POLICY_CLEAR_REFERRER_ON_TRANSITION_FROM_SECURE_TO_INSECURE},
    {"origin", REFERRER_POLICY_ORIGIN},
    {"origin-when-cross-origin", REFERRER_POLICY_ORIGIN_ONLY_ON_TRANSITION_CROSS_ORIGIN},
    {"same-origin", REFERRER_POLICY_CLEAR_REFERRER_ON_TRANSITION_CROSS_ORIGIN},
    {"strict-origin", REFERRER_POLICY_ORIGIN_CLEAR_ON_TRANSITION_FROM_SECURE_TO_INSECURE},
    {"strict-origin-when-cross-origin", DEFAULT_POLICY},
    {"unsafe-url", REFERRER_POLICY_NEVER_CLEAR_REFERRER},
  };
  cef_referrer_policy_t found = DEFAULT_POLICY;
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

void shim_link_policy_note(int id, cef_frame_t* frame, cef_request_t* request, cef_response_t* response) {
  if (!frame || !request || !response) return;
  cef_string_t name;
  shim_set_str(&name, SHIM_UTF16_LITERAL("Referrer-Policy"), 15);
  cef_string_userfree_t url = request->get_url(request);
  if (web(url)) {
    cef_string_userfree_t key = frame->get_identifier(frame), header = response->get_header_by_name(response, &name);
    int main = frame_is_main(frame);
    cef_referrer_policy_t policy = policy_of(header);
    take();
    response_t* r = &responses[next_response++ % RESPONSES];
    r->browser_id = id;
    r->main = main;
    r->policy = policy;
    put(&r->frame, key, key ? (int)key->length : 0);
    put(&r->url, url, bare(url));
    leave();
    if (key) p_cef_string_userfree_utf16_free(key);
    if (header) p_cef_string_userfree_utf16_free(header);
  }
  if (url) p_cef_string_userfree_utf16_free(url);
}

static document_t** document(const cef_string_t* key) {
  document_t** p = &documents;
  while (*p && !same(&(*p)->frame, key, (int)key->length)) p = &(*p)->next;
  return p;
}

void shim_link_frame_gone(cef_frame_t* frame) {
  cef_string_userfree_t key = frame->get_identifier(frame);
  if (!key) return;
  document_t** p = document(key);
  if (*p) {
    document_t* old = *p;
    *p = old->next;
    document_t* saved = &detached[next_detached++ % RESPONSES];
    free(saved->frame.s);
    *saved = *old;
    saved->next = NULL;
    free(old);
  }
  p_cef_string_userfree_utf16_free(key);
}

static void forget_load(int id);

/* The response names the old render frame. Commit may replace it (even on
 * reload, run 52348330536). Match the exact frame when retained, otherwise
 * consume the matching navigation response of the same browser and frame kind. */
void shim_link_policy_page(cef_browser_t* browser, cef_frame_t* frame, cef_transition_type_t transition) {
  cef_string_userfree_t key = frame->get_identifier(frame), url = frame->get_url(frame);
  int id = browser_id(browser), main = frame_is_main(frame), n = bare(url);
  if (main && !shim_url_is_blank(url)) {
    int forget = 0;
    take();
    for (load_t* load = loads; load; load = load->next) {
      link_t* l = &load->link;
      if (l->browser_id != id) continue;
      forget = !same(&l->url, url, n) || (l->committed && (transition & TT_SOURCE_MASK) != TT_RELOAD);
      l->committed = 1;
      break;
    }
    leave();
    if (forget) forget_load(id);
  }
  if (key && web(url)) {
    document_t** p = document(key);
    response_t* match = NULL;
    take();
    for (unsigned back = 1; back <= RESPONSES; back++) {
      response_t* r = &responses[(next_response - back) % RESPONSES];
      if (r->browser_id != id || r->main != main || !same(&r->url, url, n)) continue;
      if (same(&r->frame, key, (int)key->length)) { match = r; break; }
      if (!match && !*p) match = r;
    }
    if (match) {
      if (!*p) {
        *p = calloc(1, sizeof(**p));
        if (*p) put(&(*p)->frame, key, (int)key->length);
      }
      if (*p) { (*p)->browser_id = id; (*p)->policy = match->policy; }
      match->browser_id = 0;
      put(&match->url, NULL, 0);
      put(&match->frame, NULL, 0);
    }
    leave();
    if (!*p) {
      for (unsigned i = 0; i < RESPONSES; i++) {
        document_t* saved = &detached[i];
        if (saved->browser_id != id || !same(&saved->frame, key, (int)key->length)) continue;
        *p = malloc(sizeof(**p));
        if (*p) { **p = *saved; memset(saved, 0, sizeof(*saved)); }
        break;
      }
    }
  }
  if (key) p_cef_string_userfree_utf16_free(key);
  if (url) p_cef_string_userfree_utf16_free(url);
}

int shim_link_referrer_note(cef_browser_t* browser, cef_frame_t* frame, const cef_string_t* url) {
  cef_string_userfree_t page = frame ? frame->get_url(frame) : NULL;
  int ticket = 0;
  (void)browser;
  /* Blink's OutgoingReferrerUrl walks only srcdoc parents. Stop at the
   * first other document, even about:blank: its writer is not necessarily
   * its parent. The address and response policy come from the same frame. */
  cef_frame_t* owner = NULL;
  while (bare(page) == 12 && shim_utf16_has_prefix((const unsigned short*)page->str, 12, "about:srcdoc")) {
    cef_frame_t* parent = frame->get_parent(frame);
    p_cef_string_userfree_utf16_free(page);
    if (owner) owner->base.release(&owner->base);
    owner = frame = parent;
    page = frame ? frame->get_url(frame) : NULL;
  }
  if (web(page) && web(url)) {
    cef_string_userfree_t key = frame->get_identifier(frame);
    document_t* d = key ? *document(key) : NULL;
    if (++next_ticket > 0x3fffffff) next_ticket = 1; /* shifted left once in the event */
    ticket = (int)next_ticket;
    link_t* l = &clicks[ticket % LINKS];
    l->ticket = ticket;
    l->policy = d ? d->policy : DEFAULT_POLICY;
    put(&l->url, url, bare(url));
    put(&l->referrer, page, bare(page));
    if (key) p_cef_string_userfree_utf16_free(key);
  }
  if (page) p_cef_string_userfree_utf16_free(page);
  if (owner) owner->base.release(&owner->base);
  return ticket;
}

int shim_link_referrer_load(cef_browser_t* browser, const cef_string_t* url, int ticket) {
  cef_frame_t* frame = browser->get_main_frame(browser);
  if (!frame) return 0;
  shim_lifecycle_browser_t* e = shim_lifecycle_find_browser(browser);
  if (e) e->initial_target = !shim_url_is_blank(url);
  if (ticket > 0) {
    link_t* l = &clicks[ticket % LINKS];
    if (l->ticket == ticket && same(&l->url, url, bare(url))) {
      load_t* load = calloc(1, sizeof(*load));
      if (!load) { frame->base.release(&frame->base); return 0; }
      load->link = *l;
      load->link.browser_id = browser_id(browser);
      memset(l, 0, sizeof(*l));
      take();
      load->next = loads;
      loads = load;
      leave();
    }
  }
  frame->load_url(frame, url);
  frame->base.release(&frame->base);
  return 1;
}

void shim_link_forget(int id) {
  forget_load(id);
  for (unsigned i = 0; i < RESPONSES; i++) {
    if (detached[i].browser_id != id) continue;
    free(detached[i].frame.s);
    memset(&detached[i], 0, sizeof(detached[i]));
  }
}

static void forget_load(int id) {
  take();
  load_t** p = &loads;
  while (*p && (*p)->link.browser_id != id) p = &(*p)->next;
  if (*p) {
    load_t* old = *p;
    *p = old->next;
    free(old->link.url.s);
    free(old->link.referrer.s);
    free(old);
  }
  leave();
}

/* Only the first request of this navigation. Chromium handles redirects. */
void shim_link_request(int id, cef_request_t* request) {
  cef_string_userfree_t url = request->get_url(request);
  int reload = (request->get_transition_type(request) & TT_SOURCE_MASK) == TT_RELOAD;
  take();
  for (load_t* load = loads; load; load = load->next) {
    link_t* l = &load->link;
    if (l->browser_id != id) continue;
    if ((!l->sent || reload) && same(&l->url, url, bare(url))) {
      cef_string_t ref;
      shim_set_str(&ref, l->referrer.s, l->referrer.n);
      request->set_referrer(request, &ref, l->policy);
      l->sent = 1;
    }
    break;
  }
  leave();
  if (url) p_cef_string_userfree_utf16_free(url);
}
