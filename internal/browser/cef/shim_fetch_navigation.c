//go:build windows || darwin || linux

#include "shim_internal.h"
#include "shim_fetch.h"
#include "shim_fetch_navigation.h"

/* A permitted replacement document displaces the page web_fetch asked for:
 * Chromium aborts the displaced load with ERR_ABORTED and ends that
 * navigation, so a one-shot fetch reported a failure and no document although
 * the replacement was loading (gormlin_bugs:812, packaged Linux trace
 * 52145178654). This slot-local record remembers the committed document and
 * the most recently permitted successor, so exactly that displacement is
 * suppressed and nothing else. A sequence it cannot attribute puts back the
 * abort the model would otherwise have seen: this record never turns an
 * unknown into a success.
 *
 * The read bridge is the other half of the same problem: the interactive
 * fallback reads a page 8 s after a load event that never fired, so during a
 * slow replacement that read captured the document being displaced and
 * web_fetch returned it as the fetched page. shim_fetch_read_blocked() says
 * when what the page shows is not the document the fetch asked for, and the
 * two places that begin a replacement drop reads already in flight.
 *
 * UI thread only, one record per slot, web_fetch browsers only (context_kind
 * FETCH); an agent browser is inert here. No CEF pointer is retained and no
 * record is touched after an event that can retire its slot. Addresses are
 * compared exactly and never logged. */

#define SHIM_FETCH_NAV_URL_UNITS 8192
#define SHIM_FETCH_NAV_ABORTED (-3) /* cef_errorcode_t ERR_ABORTED */

/* Implemented by shim_read_browser.c (the read side): it drops the in-flight
 * read origins of this exact native browser, UI thread only. The join moves
 * this prototype into shim_fetch_navigation.h. */
extern void shim_read_invalidate_fetch(int h);

struct shim_fetch_navigation {
  int current_valid; /* the committed document's address is known */
  int current_len;
  unsigned short current[SHIM_FETCH_NAV_URL_UNITS];
  int successor_seen; /* a permitted successor, distinct from current */
  int successor_len;
  unsigned short successor[SHIM_FETCH_NAV_URL_UNITS];
  int pending;      /* the displaced document's abort was suppressed */
  int end_skipped;  /* its paired aborted end was suppressed too */
  int read_blocked; /* a suppressed failure was restored: reads stay shut */
};

/* An address is evidence only when it is exactly known: a null, empty or
 * over-long one could match something it is not, so it settles nothing. */
static int nav_known(const cef_string_t* url) {
  return url != NULL && url->str != NULL && url->length > 0 &&
         url->length <= SHIM_FETCH_NAV_URL_UNITS;
}

static void nav_store(unsigned short* buf, int* buf_len, const cef_string_t* url) {
  int len = (int)url->length;
  memcpy(buf, url->str, (size_t)len * sizeof(unsigned short));
  *buf_len = len;
}

static int nav_same(const unsigned short* buf, int len, const cef_string_t* url) {
  int other = (int)url->length;
  return len > 0 && other == len &&
         memcmp(buf, url->str, (size_t)len * sizeof(unsigned short)) == 0;
}

/* This handle's record, created on first use; NULL when the handle is not a
 * live web_fetch browser and when the one allocation failed. Nothing is
 * suppressed without a record. */
static struct shim_fetch_navigation* nav_begin(int h) {
  shim_slot_t* slot = shim_slot_get(h);
  if (slot == NULL || slot->retiring || slot->context_kind != SHIM_CONTEXT_FETCH)
    return NULL;
  if (slot->fetch_navigation == NULL)
    slot->fetch_navigation = calloc(1, sizeof(struct shim_fetch_navigation));
  return slot->fetch_navigation;
}

/* A read only path: it never allocates, so a fetch that reported nothing
 * permitted has nothing to restore. */
static struct shim_fetch_navigation* nav_find(int h) {
  shim_slot_t* slot = shim_slot_get(h);
  if (slot == NULL || slot->retiring || slot->context_kind != SHIM_CONTEXT_FETCH)
    return NULL;
  return slot->fetch_navigation;
}

/* Drops the suppression without crediting it as a success. The read latch is
 * deliberately not cleared here: a restored failure stays failed for its slot. */
static void nav_settle(struct shim_fetch_navigation* nav) {
  nav->pending = 0;
  nav->end_skipped = 0;
  nav->successor_seen = 0;
  nav->successor_len = 0;
}

/* Puts the suppressed failure back on the wire. The fetch has then failed for
 * the model, so no read may look like its document afterwards: the latch is
 * set before the event because the host may retire this browser from it, and
 * nothing clears it later. Last: the host may close this browser from the
 * event. */
static void nav_restore_failure(int h, struct shim_fetch_navigation* nav) {
  nav->read_blocked = 1;
  shim_emit_event(h, SHIM_EV_FETCH_LOADERROR, NULL, SHIM_FETCH_NAV_ABORTED);
}

/* A navigation the checks permitted is the most recently allowed successor;
 * the same address as the committed document is a reload, not a successor. An
 * address that cannot be read (null, empty, over-long) is still a permitted
 * navigation: it cannot be recorded, so it drops any earlier successor and a
 * pending displacement fails closed rather than being explained by it. */
void shim_fetch_allowed(int h, const cef_string_t* url) {
  struct shim_fetch_navigation* nav = nav_begin(h);
  if (nav == NULL) return;
  if (nav->pending) {
    /* Another permitted navigation before the successor's own document, even
     * to the same address (an address is not navigation identity): the abort
     * can no longer be attributed to one replacement (a chain of permitted
     * redirects arrives like this), so the failure the model would have seen
     * is restored once and no new successor is recorded. */
    nav_settle(nav);
    nav_restore_failure(h, nav);
    return;
  }
  if (!nav_known(url)) {
    nav_settle(nav); /* no successor stays live across an unreadable one */
    return;
  }
  if (nav->current_valid && nav_same(nav->current, nav->current_len, url)) {
    nav_settle(nav);
    return;
  }
  nav_store(nav->successor, &nav->successor_len, url);
  nav->successor_seen = 1;
  /* A replacement is permitted over a document whose address is known: the
   * page still shows that document until the replacement commits, so a read
   * in flight now belongs to it and must not come back as this fetch's
   * document (a slow responder also delays the abort that would say so). */
  if (nav->current_valid) shim_read_invalidate_fetch(h);
}

/* A document starts loading in the main frame: the only observation that
 * confirms a permitted successor actually arrived. */
void shim_fetch_started(int h, const cef_string_t* url) {
  struct shim_fetch_navigation* nav = nav_begin(h);
  if (nav == NULL) return;
  if (!nav_known(url)) {
    /* A document of unknown address is now the committed one: the earlier
     * baseline and successor describe nothing, so a later abort cannot match
     * them, and a pending displacement is restored once rather than left to a
     * later start to erase. */
    int was_pending = nav->pending;
    nav_settle(nav);
    nav->current_valid = 0;
    nav->current_len = 0;
    if (was_pending) nav_restore_failure(h, nav);
    return;
  }
  if (nav->pending) {
    if (nav->successor_seen && nav_same(nav->successor, nav->successor_len, url)) {
      /* The replacement is now the committed document and the displacement
       * is explained: repeated replacements start over from here. */
      nav_settle(nav);
      nav_store(nav->current, &nav->current_len, url);
      nav->current_valid = 1;
      return;
    }
    /* Some other document started while the abort was unexplained: restore the
     * failure once, then keep this document as the committed baseline. */
    nav_settle(nav);
    nav_store(nav->current, &nav->current_len, url);
    nav->current_valid = 1;
    nav_restore_failure(h, nav);
    return;
  }
  /* A document started, so any earlier permitted successor is settled. */
  nav_settle(nav);
  nav_store(nav->current, &nav->current_len, url);
  nav->current_valid = 1;
}

/* Returns 1 to suppress the load error. Only the abort of the committed
 * document, with a distinct permitted successor already seen, is a
 * displacement rather than a real failure. */
int shim_fetch_defer_error(int h, int code, const cef_string_t* failed_url) {
  struct shim_fetch_navigation* nav = nav_find(h);
  if (nav == NULL) return 0;
  if (code == SHIM_FETCH_NAV_ABORTED && nav_known(failed_url) && nav->current_valid &&
      nav_same(nav->current, nav->current_len, failed_url)) {
    if (nav->pending) return 1; /* the same displaced abort reported twice */
    if (!nav->successor_seen) return 0;
    nav->pending = 1;
    nav->end_skipped = 0;
    /* The displaced document is aborting: a read already in flight belongs to
     * the page being replaced and must not come back as this fetch's document
     * (the 8 s fallback read that returned the displaced page). */
    shim_read_invalidate_fetch(h);
    return 1;
  }
  if (nav->pending) {
    /* Any other error while the displacement is unexplained (a different
     * address, another code, an unreadable address): put the suppressed
     * failure back once and let this one through, so no pending state is left
     * behind by an error. */
    nav_settle(nav);
    nav_restore_failure(h, nav);
  }
  return 0;
}

/* Returns 1 to suppress the load end. Only the end paired with a suppressed
 * abort is skipped silently; a successor's own end (after its start confirmed
 * it, pending is already clear) is never hidden. */
int shim_fetch_skip_end(int h, int status) {
  struct shim_fetch_navigation* nav = nav_find(h);
  if (nav == NULL || !nav->pending) return 0;
  if (status != SHIM_FETCH_NAV_ABORTED) {
    /* An end that is not the paired abort arrived before the successor's start
     * confirmed it: ambiguous, so the original failure is emitted first and
     * this end is suppressed. Success is never delivered while pending. */
    nav_settle(nav);
    /* Last: the host may close this browser from the event; the caller reads
     * nothing of the slot after this returns. */
    nav_restore_failure(h, nav);
    return 1;
  }
  if (nav->end_skipped) {
    /* A second aborted end while the displacement is unexplained: put the
     * suppressed failure back once and let this end through as well. */
    nav_settle(nav);
    nav_restore_failure(h, nav);
    return 0;
  }
  nav->end_skipped = 1;
  return 1;
}

/* The browser stopped loading. With a suppressed abort still unconfirmed, the
 * page the fetch asked for really did not arrive, so the failure is restored
 * once; after a settled load no successor is left for the next navigation. */
void shim_fetch_loading_ended(int h) {
  struct shim_fetch_navigation* nav = nav_find(h);
  if (nav == NULL) return;
  if (nav->pending) {
    nav_settle(nav);
    nav_restore_failure(h, nav);
    return;
  }
  nav->successor_seen = 0;
  nav->successor_len = 0;
}

/* Returns 1 while a read of this browser would not see the document the fetch
 * asked for, so the read bridge must refuse it: shim_read_context_eval answers
 * unavailable before it acquires a frame, and a result already on its way is
 * rejected instead of delivered. Three states block:
 *   - the displaced document's abort is suppressed: the replacement has not
 *     committed, so the page still shows the document that failed;
 *   - a distinct permitted successor is known over a committed document: the
 *     replacement is on its way even before its abort, and a slow responder
 *     shows the old document for longer than the 8 s interactive fallback
 *     waits;
 *   - the suppressed failure has been restored: the fetch already reported a
 *     failure to the model, so nothing read afterwards may look like its page.
 * Read only and nonallocating: a fetch that recorded nothing gets 0. */
int shim_fetch_read_blocked(int h) {
  struct shim_fetch_navigation* nav = nav_find(h);
  if (nav == NULL) return 0;
  if (nav->read_blocked || nav->pending) return 1;
  return nav->successor_seen && nav->current_valid;
}
