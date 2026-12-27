#ifndef CEF_SHIM_FETCH_NAVIGATION_H
#define CEF_SHIM_FETCH_NAVIGATION_H

/* A one-shot web_fetch page that replaces itself (gormlin_bugs:812): the
 * displaced document's ERR_ABORTED and its paired end are held back only while
 * a permitted successor is pending, and restored if the successor never
 * commits (shim_fetch_navigation.c). Include after shim_internal.h.
 *
 * Every function runs on the CEF UI thread, takes the slot handle first and is
 * inert unless that slot is a live, non-retiring SHIM_CONTEXT_FETCH browser.
 * The record is slot-local (slot->fetch_navigation, freed with the slot) and
 * no function keeps a CEF pointer or a slot pointer across an event. */
struct shim_fetch_navigation;

/* A main-frame navigation both policy checks permitted (request URL). */
void shim_fetch_allowed(int h, const cef_string_t* url);
/* A nonplaceholder main-frame document started loading. */
void shim_fetch_started(int h, const cef_string_t* url);
/* Returns 1 when this load error is the displaced document's abort and must
 * not be emitted; 0 to emit it as usual. */
int shim_fetch_defer_error(int h, int code, const cef_string_t* failed_url);
/* Returns 1 when this load end must not be emitted; 0 to emit it as usual. */
int shim_fetch_skip_end(int h, int status);
/* The browser stopped loading (before the host is told). */
void shim_fetch_loading_ended(int h);
/* 1 when a read of this web_fetch slot must not run or deliver: a navigation
 * is pending, a distinct successor is permitted over a committed document, or
 * a fail-closed restore latched the slot. Nonallocating; 0 without a record
 * (shim_fetch_navigation.c, gormlin_bugs:812). */
int shim_fetch_read_blocked(int h);
/* Drops the in-flight read origins of this slot's native browser so the
 * displaced document's results are rejected (shim_read_browser.c). */
void shim_read_invalidate_fetch(int h);

#endif
