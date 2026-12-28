//go:build windows || darwin || linux

/* User-initiated downloads are saved without a dialog to the file Go names
 * (goCefDownloadTarget: the Admin download folder or the system Downloads
 * folder, with a free file name). When Go refuses, the download is cancelled
 * at its first update and the Downloads view shows why; when no target
 * authority is installed, CEF's native Save As dialog asks instead.
 * Observations carry the file name and saved path (the Downloads view lists
 * them and opens or reveals the file) but never the source URL. The Downloads view is the only
 * downloads UI: Chrome's bubble is kept closed by the content-profile
 * preference in shim_profile_prefs.c. Callbacks run on the CEF thread,
 * and shim_download_cancel is only called through Host.Do, which runs there
 * too, so the cancel table needs no lock.
 *
 * Secure and Private downloads never receive a save destination. Both the
 * initial request hook and the attachment/target callbacks check the mode:
 * not every attachment is preceded by CanDownload. */
#include "shim_internal.h"
#include "shim_download.h"
#include "shim_secure.h"
#include "include/capi/cef_command_handler_capi.h"
#include "include/cef_command_ids.h"
#include <stdio.h>

extern void goCefDownloadRefused(int handle, int stage, int refusal);

int shim_download_boundary(cef_browser_t* browser, int* handle) {
  int id, actual_kind = 0;
  *handle = 0;
  if (browser == NULL || browser->get_identifier == NULL)
    return SHIM_DOWNLOAD_CONTEXT_UNKNOWN;
  id = browser->get_identifier(browser);
  int owned = shim_table_find_by_browser_id(id);
  shim_lifecycle_browser_t* entry = shim_lifecycle_find_browser(browser);
  if (owned == 0 && entry != NULL && entry->opener_id > 0)
    owned = shim_table_find_by_browser_id(entry->opener_id);
  if (owned == 0) owned = shim_popup_opener_handle(id);
  shim_slot_t* slot = owned != 0 ? shim_slot_get(owned) : NULL;
  *handle = owned;
  /* The actual request context also covers attachments that arrive before a
   * pending popup or Chrome extension window has a lifecycle entry or slot. */
  cef_browser_host_t* host = browser->get_host != NULL ? browser->get_host(browser) : NULL;
  cef_request_context_t* actual = host != NULL && host->get_request_context != NULL
      ? host->get_request_context(host) : NULL;
  if (host != NULL) host->base.release(&host->base);
  if (actual != NULL) {
    static const int kinds[] = {SHIM_CONTEXT_PRIVATE, SHIM_CONTEXT_SECURE,
                                SHIM_CONTEXT_CONTENT, SHIM_CONTEXT_SHELL};
    for (size_t i = 0; i < sizeof(kinds) / sizeof(kinds[0]); i++) {
      cef_request_context_t* expected = shim_context_for_kind(kinds[i]);
      if (expected == NULL) continue;
      if (actual->is_same != NULL) {
        expected->base.base.add_ref(&expected->base.base);
        if (actual->is_same(actual, expected)) {
          actual_kind = kinds[i];
          break;
        }
      }
      if (actual->is_sharing_with != NULL) {
        expected->base.base.add_ref(&expected->base.base);
        if (actual->is_sharing_with(actual, expected)) {
          actual_kind = kinds[i];
          break;
        }
      }
    }
    /* An otherwise unowned off-the-record browser (e.g. native incognito
     * before adoption) cannot be given a desktop Downloads destination. */
    if (actual_kind == 0 && actual->get_cache_path != NULL) {
      cef_string_userfree_t path = actual->get_cache_path(actual);
      if (path == NULL || path->length == 0) actual_kind = SHIM_CONTEXT_PRIVATE;
      if (path != NULL) p_cef_string_userfree_utf16_free(path);
    }
    actual->base.base.release(&actual->base.base);
  }
  return shim_download_policy(slot != NULL ? slot->context_kind : 0,
                              entry != NULL ? entry->kind : 0, actual_kind);
}

void shim_download_report_refusal(int refusal, int handle, int stage,
                                  cef_download_item_t* item, const cef_string_t* url) {
  if (refusal != SHIM_DOWNLOAD_SECURE) {
    /* No URL, filename, or path ever crosses Go for a Private refusal. */
    goCefDownloadRefused(handle, stage, refusal);
    return;
  }
  cef_string_userfree_t own = NULL;
  if (url == NULL && item != NULL && item->get_url != NULL) url = own = item->get_url(item);
  goCefSecureDownloadRefused(handle, stage, url != NULL ? (unsigned short*)url->str : NULL,
                             url != NULL ? (int)url->length : 0);
  if (own != NULL && p_cef_string_userfree_utf16_free != NULL)
    p_cef_string_userfree_utf16_free((void*)own);
}

/* Save Page is a Chromium browser command, not necessarily a download
 * callback. Stop it before Chromium starts a SavePackage or presents UI. */
int shim_download_gate_save_page(cef_browser_t* browser, int command_id) {
  if (command_id != IDC_SAVE_PAGE) return 0;
  int handle;
  int refusal = shim_download_boundary(browser, &handle);
  if (refusal == SHIM_DOWNLOAD_ALLOWED) return 0;
  shim_download_report_refusal(refusal, handle, SHIM_DOWNLOAD_SAVE_PAGE, NULL, NULL);
  return 1;
}

static cef_command_handler_t* g_native_save_page_gate;

static int CEF_CALLBACK save_page_command(cef_command_handler_t* self,
    cef_browser_t* browser, int command_id, cef_window_open_disposition_t disposition) {
  (void)self; (void)disposition;
  int handled = shim_download_gate_save_page(browser, command_id);
  if (browser != NULL) browser->base.release(&browser->base);
  return handled;
}

static cef_command_handler_t* CEF_CALLBACK get_native_save_page_gate(cef_client_t* client) {
  (void)client;
  if (g_native_save_page_gate != NULL)
    g_native_save_page_gate->base.add_ref(&g_native_save_page_gate->base);
  return g_native_save_page_gate;
}

/* The native default client has no Gormlin shortcut handler. It still needs
 * the same browser-command gate before an extension window is adopted. */
void shim_download_install_save_page_gate(cef_client_t* client) {
  if (g_native_save_page_gate == NULL) {
    g_native_save_page_gate = shim_rc_new(sizeof(*g_native_save_page_gate));
    if (g_native_save_page_gate == NULL) return;
    g_native_save_page_gate->on_chrome_command = save_page_command;
  }
  client->get_command_handler = get_native_save_page_gate;
}

enum {
  SHIM_DOWNLOAD_AWAITING_SAVE = 0,
  SHIM_DOWNLOAD_IN_PROGRESS = 1,
  SHIM_DOWNLOAD_COMPLETE = 2,
  SHIM_DOWNLOAD_CANCELLED = 3,
  SHIM_DOWNLOAD_INTERRUPTED = 4
};
/* Gormlin's own reason, after CEF's last (50); its words are in browserDownloadsState.ts. */
enum { SHIM_DOWNLOAD_PAGE_CLOSED = 60 };

enum { SHIM_DOWNLOAD_CANCEL_SLOTS = 64 };
static struct {
  unsigned int id;
  int browser_id; /* owner of the download (a sweep may filter by it) */
  cef_download_item_callback_t* callback;
} g_cancel[SHIM_DOWNLOAD_CANCEL_SLOTS];

/* The one place a remembered callback is released: the slot is emptied first,
 * so the terminal update and the shutdown sweep can both reach the same slot
 * and only the first one releases. */
static void cancel_release(int i) {
  cef_download_item_callback_t* cb = g_cancel[i].callback;
  g_cancel[i].callback = NULL;
  g_cancel[i].id = 0;
  g_cancel[i].browser_id = 0;
  if (cb != NULL) cb->base.release(&cb->base);
}

static void cancel_forget(unsigned int id) {
  for (int i = 0; i < SHIM_DOWNLOAD_CANCEL_SLOTS; i++)
    if (g_cancel[i].callback != NULL && g_cancel[i].id == id) cancel_release(i);
}

static void authorized_forget(unsigned int id);
static int cancel_call(unsigned int id, int op);

/* Releases the callbacks remembered for browser_id, or every remembered
 * callback when browser_id is 0 (shutdown, before cef_shutdown: the only
 * caller). A tab close does not sweep: its download keeps running and stays
 * controllable (shim_download_keep.c), and its terminal update releases it via cancel_forget; only a
 * download with no terminal update before exit is left for this sweep.
 * Returns how many were released. UI thread only, like the table. */
int shim_download_release_callbacks(int browser_id) {
  int released = 0;
  if (browser_id < 0) return 0;
  if (browser_id == 0) authorized_forget(0);
  for (int i = 0; i < SHIM_DOWNLOAD_CANCEL_SLOTS; i++) {
    if (g_cancel[i].callback == NULL) continue;
    if (browser_id != 0 && g_cancel[i].browser_id != browser_id) continue;
    cancel_release(i);
    released++;
  }
  return released;
}

/* Downloads Go refused a save location for, cancelled at their first update.
 * Touched only on the CEF UI thread, like the cancel table. */
enum { SHIM_DOWNLOAD_PATH_CAP = 4096, SHIM_DOWNLOAD_REFUSED_SLOTS = 32 };
static unsigned int g_refused[SHIM_DOWNLOAD_REFUSED_SLOTS];
static int g_refused_next;

static int refused_contains(unsigned int id) {
  for (int i = 0; i < SHIM_DOWNLOAD_REFUSED_SLOTS; i++)
    if (id != 0 && g_refused[i] == id) return 1;
  return 0;
}

static void refused_remember(unsigned int id) {
  if (refused_contains(id)) return;
  g_refused[g_refused_next] = id; /* oldest entry is overwritten: it was cancelled long ago */
  g_refused_next = (g_refused_next + 1) % SHIM_DOWNLOAD_REFUSED_SLOTS;
}

/* Detached updates can have no usable browser after a normal tab closes.
 * Remember only IDs whose before-download call proved the public context, with
 * the tab the download is listed under; a missing browser on the first callback
 * is never authorization.
 *
 * CEF aborts every request of a browser that goes, its downloads too
 * (libcef resource_request_handler_wrapper.cc, OnDestroyed), and a page's own
 * window.close() cannot be held back. Such a download is asked for again from
 * another page of the same profile, and goes on in the same row and file. */
typedef struct { unsigned short* s; int n; } text_t;
typedef struct authorized_download {
  unsigned int id;  /* CEF's; 0: asked for again, and no answer yet */
  unsigned int row; /* what Go knows it by: the first id. 0: Go has no row of it */
  int handle, browser_id;
  int once;         /* a form, a blob:, a Save As dialog: cannot be asked for again */
  int again, paused, hold, cancelled; /* hold: to be paused at its first update */
  int waiting;      /* to be asked for again */
  long long received, total;
  text_t url, mime, asked; /* asked: the address with this request's own mark */
  struct authorized_download* next;
} authorized_download_t;
static authorized_download_t* g_authorized;

static authorized_download_t* authorized_find(unsigned int id) {
  for (authorized_download_t* e = g_authorized; e != NULL; e = e->next)
    if (e->id == id) return e;
  return NULL;
}

int shim_download_running(int browser_id) {
  for (authorized_download_t* e = g_authorized; e != NULL; e = e->next)
    if (e->browser_id == browser_id && (e->id != 0 || !e->cancelled)) return 1;
  return 0;
}

static void text_take(text_t* out, cef_string_userfree_t from) {
  free(out->s);
  out->s = NULL;
  out->n = 0;
  if (from == NULL) return;
  if (from->length > 0 && (out->s = malloc(from->length * sizeof(*out->s))) != NULL) {
    memcpy(out->s, from->str, from->length * sizeof(*out->s));
    out->n = (int)from->length;
  }
  p_cef_string_userfree_utf16_free((void*)from);
}

static int text_same(const text_t* a, const text_t* b) {
  return a->n == b->n && (a->n == 0 || memcmp(a->s, b->s, a->n * sizeof(*a->s)) == 0);
}

static void authorized_free(authorized_download_t* e) {
  free(e->url.s);
  free(e->mime.s);
  free(e->asked.s);
  free(e);
}

static void authorized_drop(authorized_download_t* gone) {
  for (authorized_download_t** at = &g_authorized; *at != NULL; at = &(*at)->next) {
    if (*at != gone) continue;
    *at = gone->next;
    authorized_free(gone);
    return;
  }
}

/* What is needed to ask for it again, and to know the answer for the same file. */
static void authorized_note(authorized_download_t* e, cef_download_item_t* item) {
  e->received = item->get_received_bytes(item);
  e->total = item->get_total_bytes(item);
  e->paused = item->is_paused(item);
  text_take(&e->mime, item->get_mime_type(item));
  if (!e->again) text_take(&e->url, item->get_url(item)); /* else it has our mark in it */
  if (!shim_utf16_has_prefix(e->url.s, e->url.n, "http://") && !shim_utf16_has_prefix(e->url.s, e->url.n, "https://"))
    e->once = 1;
}

/* A row's state without an item of CEF's; Go keeps its name. */
static void report_row(const authorized_download_t* e, int state, int reason) {
  static unsigned short empty[] = {0};
  int runs = state == SHIM_DOWNLOAD_IN_PROGRESS;
  if (e->row != 0)
    goCefDownloadEvent(e->handle, e->row, e->received, e->total, state, reason, runs, runs && e->hold, empty, 0, empty, 0);
}

/* CEF does not say which request an answer belongs to, and the person can click the same address meanwhile. So each
 * request has a mark of its own after a #: that part goes to no server, and stands in the download's original address. */
static void ask_waiting(void) {
  static unsigned int asked;
  for (authorized_download_t* e = g_authorized; e != NULL;) {
    if (!e->waiting) { e = e->next; continue; }
    e->waiting = 0;
    char mark[40];
    int n = 0, marked = snprintf(mark, sizeof(mark), "#gormlin-again-%u", ++asked);
    while (n < e->url.n && e->url.s[n] != '#') n++;
    shim_lifecycle_browser_t* from = shim_lifecycle_browsers;
    while (from != NULL && (from->browser == NULL || from->browser_id != e->browser_id)) from = from->next;
    cef_browser_host_t* host = from != NULL ? from->browser->get_host(from->browser) : NULL;
    unsigned short* address = malloc((size_t)(n + marked) * sizeof(*address));
    if (host != NULL && address != NULL) {
      memcpy(address, e->url.s, (size_t)n * sizeof(*address));
      for (int i = 0; i < marked; i++) address[n + i] = (unsigned char)mark[i];
      free(e->asked.s);
      e->asked.s = address;
      e->asked.n = n + marked;
      cef_string_t url;
      shim_set_str(&url, address, n + marked);
      host->start_download(host, &url);
    } else {
      free(address);
      report_row(e, SHIM_DOWNLOAD_INTERRUPTED, SHIM_DOWNLOAD_PAGE_CLOSED);
      authorized_drop(e);
    }
    if (host != NULL) host->base.release(&host->base);
    e = g_authorized; /* the list can be another one now */
  }
}

/* From the page that opened the one that is gone, else from any other of its profile. No referrer goes with it. */
static int ask_again(authorized_download_t* e, const shim_lifecycle_browser_t* gone) {
  shim_lifecycle_browser_t* from = NULL;
  for (shim_lifecycle_browser_t* o = shim_lifecycle_browsers; o != NULL; o = o->next) {
    if (o == gone || o->browser == NULL || o->retired || o->closing || o->kept || o->kind != gone->kind || o->profile != gone->profile) continue;
    if (from == NULL || o->browser_id == gone->opener_id) from = o;
  }
  if (from == NULL) return 0;
  e->browser_id = from->browser_id;
  e->again = e->waiting = 1;
  e->received = 0;
  return 1;
}

void shim_download_browser_gone(cef_browser_t* browser) {
  shim_lifecycle_browser_t* gone = shim_lifecycle_find_browser(browser);
  if (gone == NULL) return;
  gone->download_placed = 1; /* nothing of it is left to close */
  for (authorized_download_t *next, *e = g_authorized; e != NULL; e = next) {
    next = e->next;
    if (e->browser_id != gone->browser_id) continue;
    e->hold |= e->paused;
    if (e->id != 0) { /* its own end is no news, and its file goes before the next one comes */
      refused_remember(e->id);
      (void)cancel_call(e->row, 0);
      cancel_forget(e->row);
      if (e->cancelled) report_row(e, SHIM_DOWNLOAD_CANCELLED, 0);
      e->id = 0;
    }
    if (e->cancelled || e->row == 0) { authorized_drop(e); continue; }
    int asked = !e->once && e->url.n > 0 && ask_again(e, gone);
    goCefDownloadAgain(e->handle, e->row, asked ? e->browser_id : 0);
    report_row(e, asked ? SHIM_DOWNLOAD_IN_PROGRESS : SHIM_DOWNLOAD_INTERRUPTED, asked ? 0 : SHIM_DOWNLOAD_PAGE_CLOSED);
    if (!asked) authorized_drop(e);
  }
  ask_waiting();
}

/* The answer to a download asked for again joins its row. Another type than the first one's, such as a page that says
 * the link has expired, is refused and the row fails. The size may differ: sites build archives anew each time. */
static void adopt_again(cef_browser_t* browser, cef_download_item_t* item, unsigned int id) {
  if (browser == NULL || item == NULL || id == 0 || authorized_find(id) != NULL || refused_contains(id)) return;
  text_t url = {0}, mime = {0};
  text_take(&url, item->get_original_url(item));
  authorized_download_t* e = g_authorized;
  int browser_id = browser->get_identifier(browser);
  while (e != NULL && !(e->id == 0 && e->asked.n > 0 && e->browser_id == browser_id && text_same(&e->asked, &url))) e = e->next;
  if (e != NULL) {
    text_take(&mime, item->get_mime_type(item));
    int other = e->mime.n > 0 && mime.n > 0 && !text_same(&e->mime, &mime);
    if (e->cancelled || other) {
      refused_remember(id);
      if (!e->cancelled) report_row(e, SHIM_DOWNLOAD_INTERRUPTED, SHIM_DOWNLOAD_PAGE_CLOSED);
      authorized_drop(e);
    } else {
      e->id = id;
    }
  }
  free(url.s);
  free(mime.s);
}

static int authorized_remember(unsigned int id, int handle, int browser_id) {
  if (id == 0 || authorized_find(id) != NULL) return 1;
  authorized_download_t* e = calloc(1, sizeof(*e));
  if (e == NULL) return 0;
  e->id = e->row = id;
  e->handle = handle;
  e->browser_id = browser_id;
  e->next = g_authorized;
  g_authorized = e;
  return 1;
}

static void authorized_forget(unsigned int id) {
  authorized_download_t** at = &g_authorized;
  while (*at != NULL) {
    authorized_download_t* e = *at;
    if (e->id == id || id == 0) {
      *at = e->next;
      authorized_free(e);
      if (id != 0) return;
    } else at = &e->next;
  }
}

/* Keeps the newest callback for an in-progress download. Returns 0 when all
 * slots hold other live downloads; that download then cannot be cancelled
 * from the Downloads view and Go reports it. */
static int cancel_remember(unsigned int id, int browser_id,
                           cef_download_item_callback_t* cb) {
  if (cb == NULL) return 0;
  cancel_forget(id);
  for (int i = 0; i < SHIM_DOWNLOAD_CANCEL_SLOTS; i++) {
    if (g_cancel[i].callback == NULL) {
      cb->base.add_ref(&cb->base);
      g_cancel[i].id = id;
      g_cancel[i].browser_id = browser_id;
      g_cancel[i].callback = cb;
      return 1;
    }
  }
  return 0;
}

static int cancel_call(unsigned int id, int op) {
  for (int i = 0; i < SHIM_DOWNLOAD_CANCEL_SLOTS; i++) {
    if (g_cancel[i].callback != NULL && g_cancel[i].id == id) {
      cef_download_item_callback_t* cb = g_cancel[i].callback;
      if (op == 0) cb->cancel(cb);
      else if (op == 1) cb->pause(cb);
      else cb->resume(cb);
      return 1;
    }
  }
  return 0;
}

/* 1 when the download of this row was asked to cancel (op 0), pause (op 1) or
 * resume (op 2), 0 when none is tracked. */
int shim_download_control(unsigned int row, int op) {
  authorized_download_t* e = g_authorized;
  while (e != NULL && e->row != row) e = e->next;
  if (e == NULL || e->id != 0) {
    int called = cancel_call(row, op);
    if (called && e != NULL && op == 0) e->cancelled = 1;
    return called;
  }
  if (e->cancelled) return 0;
  /* Asked for again, and no answer yet: it is told when it comes. */
  if (op == 0) e->cancelled = 1;
  else e->hold = op == 1;
  report_row(e, op == 0 ? SHIM_DOWNLOAD_CANCELLED : SHIM_DOWNLOAD_IN_PROGRESS, 0);
  return 1;
}

/* fallback_name is the name CEF hands on_before_download. The item has no
 * suggested name until a target is chosen, so a download cancelled at the Save
 * dialog would otherwise be listed without one. */
static void report_download(int handle, unsigned int row,
                            cef_download_item_t* item, int state,
                            int cancellable, const cef_string_t* fallback_name, int again) {
  int paused = state == SHIM_DOWNLOAD_IN_PROGRESS && item != NULL &&
               item->is_paused != NULL && item->is_paused(item);
  if (item == NULL || item->is_valid == NULL || !item->is_valid(item))
    return;
  int reason = 0;
  if (state == SHIM_DOWNLOAD_INTERRUPTED && item->get_interrupt_reason != NULL)
    reason = (int)item->get_interrupt_reason(item);
  if (again && (reason == CEF_DOWNLOAD_INTERRUPT_REASON_SERVER_BAD_CONTENT || reason == CEF_DOWNLOAD_INTERRUPT_REASON_SERVER_UNAUTHORIZED ||
                reason == CEF_DOWNLOAD_INTERRUPT_REASON_SERVER_FORBIDDEN))
    reason = SHIM_DOWNLOAD_PAGE_CLOSED; /* the server says no: the link works only once */
  static const unsigned short empty[] = {0};
  cef_string_userfree_t name =
      item->get_suggested_file_name != NULL ? item->get_suggested_file_name(item) : NULL;
  cef_string_userfree_t path =
      item->get_full_path != NULL ? item->get_full_path(item) : NULL;
  unsigned short* shown_name = name != NULL ? (unsigned short*)name->str : (unsigned short*)empty;
  int shown_name_len = name != NULL ? (int)name->length : 0;
  if (shown_name_len == 0 && fallback_name != NULL && fallback_name->length > 0) {
    shown_name = (unsigned short*)fallback_name->str;
    shown_name_len = (int)fallback_name->length;
  }
  goCefDownloadEvent(handle, row,
      item->get_received_bytes != NULL ? item->get_received_bytes(item) : 0,
      item->get_total_bytes != NULL ? item->get_total_bytes(item) : -1,
      state, reason, cancellable, paused,
      shown_name, shown_name_len,
      path != NULL ? (unsigned short*)path->str : (unsigned short*)empty,
      path != NULL ? (int)path->length : 0);
  if (name != NULL && p_cef_string_userfree_utf16_free != NULL)
    p_cef_string_userfree_utf16_free((void*)name);
  if (path != NULL && p_cef_string_userfree_utf16_free != NULL)
    p_cef_string_userfree_utf16_free((void*)path);
}

static int CEF_CALLBACK can_download(cef_download_handler_t* self,
                                     cef_browser_t* browser,
                                     const cef_string_t* url,
                                     const cef_string_t* method) {
  int handle, refusal = shim_download_boundary(browser, &handle);
  shim_lifecycle_browser_t* entry = browser != NULL ? shim_lifecycle_find_browser(browser) : NULL;
  if (entry != NULL) entry->download_form = method != NULL && !(method->length == 3 && shim_utf16_has_prefix(method->str, 3, "GET"));
  /* Each download callback owns the references CEF hands it (download_handler
   * cpptoc) and releases them once; here the check above was the last use. */
  if (browser != NULL) browser->base.release(&browser->base);
  (void)self;
  /* CEF invokes this hook for a user-initiated download action. */
  if (refusal != SHIM_DOWNLOAD_ALLOWED) {
    shim_download_report_refusal(refusal, handle, SHIM_DOWNLOAD_CAN, NULL, url);
    return 0;
  }
  return 1;
}

static int before_download(cef_browser_t* browser, cef_download_item_t* item,
    const cef_string_t* suggested_name, cef_before_download_callback_t* callback,
    int gate_only) {
  unsigned int id = item != NULL && item->get_id != NULL ? item->get_id(item) : 0;
  if (refused_contains(id)) return 1;
  /* A window a page opened has no tab: its download belongs to the page's. Handle 0: a link's own window, and no ordinary
   * tab is open; the download is an ordinary one all the same. */
  int handle, refusal = shim_download_boundary(browser, &handle);
  if (refusal != SHIM_DOWNLOAD_ALLOWED) {
    shim_download_report_refusal(refusal, handle, SHIM_DOWNLOAD_BEFORE, item, NULL);
    refused_remember(id);
    return 1; /* Never continue or fall through to Chromium's save UI. */
  }
  adopt_again(browser, item, id);
  if (refused_contains(id)) return 1;
  if (!authorized_remember(id, handle, browser->get_identifier(browser))) {
    shim_download_report_refusal(SHIM_DOWNLOAD_CONTEXT_UNTRACKED, handle, SHIM_DOWNLOAD_BEFORE, NULL, NULL);
    refused_remember(id);
    return 1;
  }
  authorized_download_t* e = authorized_find(id);
  if (e != NULL && gate_only) e->row = 0;
  if (gate_only || callback == NULL || callback->cont == NULL) return 0;
  unsigned int row = id;
  if (e != NULL) {
    row = e->row;
    if (e->again) handle = e->handle;
    authorized_note(e, item);
    shim_lifecycle_browser_t* entry = shim_lifecycle_find_browser(browser);
    if (entry != NULL && !e->again) {
      e->once |= entry->download_form;
      entry->download_form = 0;
    }
  }
  int n = -1;
  /* Only a download the Save image as... command started asks where to save. */
  int dialog = 0;
  if (item != NULL && item->get_original_url != NULL) {
    cef_string_userfree_t original = item->get_original_url(item);
    dialog = shim_download_save_as_take(browser->get_identifier(browser), original);
    if (original != NULL && p_cef_string_userfree_utf16_free != NULL)
      p_cef_string_userfree_utf16_free((void*)original);
  }
  if (id != 0) {
    unsigned short target[SHIM_DOWNLOAD_PATH_CAP];
    if (e != NULL && dialog) e->once = 1;
    n = goCefDownloadTarget(handle, row,
        suggested_name != NULL ? (unsigned short*)suggested_name->str : NULL,
        suggested_name != NULL ? (int)suggested_name->length : 0,
        target, SHIM_DOWNLOAD_PATH_CAP);
    if (n > 0) {
      /* Listed now: the tab can be gone by the first update. */
      report_download(handle, row, item, SHIM_DOWNLOAD_IN_PROGRESS, 0, suggested_name, 0);
      cef_string_t path;
      shim_set_str(&path, target, n);
      /* CEF copies the path before cont returns; the stack buffer may go. */
      callback->cont(callback, &path, dialog); /* dialog: file name filled in; CEF drops the folder */
      return 1;
    }
    if (n == 0) {
      if (id != 0) authorized_forget(id);
      refused_remember(id);
      return 1; /* never continued; on_download_updated cancels it */
    }
  }
  if (e != NULL) e->once = 1;
  report_download(handle, row, item, SHIM_DOWNLOAD_AWAITING_SAVE, 0, suggested_name, 0);
  cef_string_t empty_path = {0};
  /* Synchronous continuation needs no retained callback reference. */
  callback->cont(callback, &empty_path, 1);
  return 1;
}

static void release_download_args(cef_browser_t* browser,
    cef_download_item_t* item, cef_base_ref_counted_t* callback) {
  if (callback != NULL) callback->release(callback);
  if (item != NULL) item->base.release(&item->base);
  if (browser != NULL) browser->base.release(&browser->base);
}

static int CEF_CALLBACK on_before_download(
    cef_download_handler_t* self, cef_browser_t* browser,
    cef_download_item_t* item, const cef_string_t* suggested_name,
    cef_before_download_callback_t* callback) {
  (void)self;
  int handled = before_download(browser, item, suggested_name, callback, 0);
  release_download_args(browser, item, callback != NULL ? &callback->base : NULL);
  return handled;
}

static int CEF_CALLBACK gate_before_download(
    cef_download_handler_t* self, cef_browser_t* browser,
    cef_download_item_t* item, const cef_string_t* suggested_name,
    cef_before_download_callback_t* callback) {
  (void)self;
  int handled = before_download(browser, item, suggested_name, callback, 1);
  release_download_args(browser, item, callback != NULL ? &callback->base : NULL);
  return handled;
}

/* cancel_remember keeps its own reference to callback (add_ref), so the one
 * CEF handed this call is released here like the others. */
static void download_updated(cef_browser_t* browser,
    cef_download_item_t* item, cef_download_item_callback_t* callback,
    int gate_only) {
  if (item == NULL || item->is_valid == NULL || !item->is_valid(item)) return;
  unsigned int id = item->get_id != NULL ? item->get_id(item) : 0;
  int handle, refusal = shim_download_boundary(browser, &handle);
  int terminal = (item->is_canceled != NULL && item->is_canceled(item)) ||
      (item->is_complete != NULL && item->is_complete(item)) ||
      (item->is_interrupted != NULL && item->is_interrupted(item));
  if (refusal == SHIM_DOWNLOAD_ALLOWED) adopt_again(browser, item, id);
  authorized_download_t* authorized = authorized_find(id);
  unsigned int row = authorized != NULL ? authorized->row : id;
  int again = authorized != NULL && authorized->again, hold = authorized != NULL && authorized->hold;
  if (browser == NULL && refusal == SHIM_DOWNLOAD_CONTEXT_UNKNOWN && authorized != NULL)
    refusal = SHIM_DOWNLOAD_ALLOWED;
  if (authorized != NULL) handle = authorized->handle; /* its tab or window may be gone by now */
  if (refusal != SHIM_DOWNLOAD_ALLOWED || refused_contains(id)) {
    if (!refused_contains(id)) {
      shim_download_report_refusal(refusal, handle, SHIM_DOWNLOAD_UPDATE, item, NULL);
      refused_remember(id);
    }
    if (!terminal && callback != NULL && callback->cancel != NULL) callback->cancel(callback);
    if (id != 0) authorized_forget(id);
    cancel_forget(row);
    if (!gate_only) shim_download_placed(browser);
    if (!gate_only && browser != NULL) shim_download_ended(browser);
    return;
  }
  if (authorized != NULL && !terminal && !gate_only) authorized_note(authorized, item);
  if (terminal && id != 0) authorized_forget(id);
  if (gate_only) return;
  int state = SHIM_DOWNLOAD_IN_PROGRESS;
  if (item->is_complete != NULL && item->is_complete(item))
    state = SHIM_DOWNLOAD_COMPLETE;
  else if (item->is_canceled != NULL && item->is_canceled(item))
    state = SHIM_DOWNLOAD_CANCELLED;
  else if (item->is_interrupted != NULL && item->is_interrupted(item))
    state = SHIM_DOWNLOAD_INTERRUPTED;
  int cancellable = 0;
  if (state == SHIM_DOWNLOAD_IN_PROGRESS)
    cancellable = cancel_remember(row,
        browser != NULL && browser->get_identifier != NULL ? browser->get_identifier(browser) : 0,
        callback);
  else
    cancel_forget(row);
  if (hold && cancellable) { /* the person had paused it */
    authorized->hold = 0;
    callback->pause(callback);
  }
  report_download(handle, row, item, state, cancellable, NULL, again);
  /* While the Save As dialog asks, the item has no path. */
  cef_string_userfree_t path = item->get_full_path != NULL ? item->get_full_path(item) : NULL;
  if (terminal || (path != NULL && path->length > 0)) shim_download_placed(browser);
  if (path != NULL) p_cef_string_userfree_utf16_free((void*)path);
  if (terminal) shim_download_ended(browser);
}

static void CEF_CALLBACK on_download_updated(
    cef_download_handler_t* self, cef_browser_t* browser,
    cef_download_item_t* item, cef_download_item_callback_t* callback) {
  (void)self;
  download_updated(browser, item, callback, 0);
  release_download_args(browser, item, callback != NULL ? &callback->base : NULL);
}

void shim_download_install(cef_download_handler_t* handler) {
  if (handler == NULL) return;
  handler->can_download = can_download;
  handler->on_before_download = on_before_download;
  handler->on_download_updated = on_download_updated;
}

static void CEF_CALLBACK gate_download_updated(
    cef_download_handler_t* self, cef_browser_t* browser,
    cef_download_item_t* item, cef_download_item_callback_t* callback) {
  (void)self;
  download_updated(browser, item, callback, 1);
  release_download_args(browser, item, callback != NULL ? &callback->base : NULL);
}

void shim_download_install_gate(cef_download_handler_t* handler) {
  if (handler == NULL) return;
  handler->can_download = can_download;
  handler->on_before_download = gate_before_download;
  handler->on_download_updated = gate_download_updated;
}
