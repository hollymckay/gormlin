//go:build windows || darwin || linux

#include "shim_internal.h"
#include "include/capi/cef_jsdialog_handler_capi.h"

/*
 * Page JavaScript dialogs: alert, confirm, prompt and beforeunload.
 *
 * Without a handler here CEF falls through to Chrome's tab-modal dialog
 * manager, which only shows a dialog for the foreground tab of Chrome's
 * last-active Browser window. Each Gormlin page is its own Browser whose window
 * never is that, so alert() returned at once and confirm()/prompt() answered
 * false/null with nothing shown. This handler runs before that check: it holds
 * CEF's callback in the table below and hands the dialog to Go, which shows it
 * in Gormlin's own UI and answers through shim_jsdialog_respond.
 *
 * All access is on the CEF UI thread. An entry ends exactly once: answered by
 * shim_jsdialog_respond, reset by CEF (navigation, renderer gone), or dropped
 * when its browser closes. Each path clears the entry before it calls into CEF
 * or Go. A page blocks in its dialog, so one browser holds at most one entry.
 * Shell, fetch and agent browsers keep CEF's handling (return 0).
 */

extern void goCefJSDialogRaised(int handle, unsigned long long dialog_id, int kind,
    int popup_id, int operator_close, int reload, int secure, const unsigned short* page, int page_len,
    const unsigned short* origin, int origin_len,
    const unsigned short* message, int message_len, int message_full_len,
    const unsigned short* default_text, int default_len);
extern void goCefJSDialogReset(int handle, unsigned long long dialog_id, int cause);

#define JSD_MAX 32
#define JSD_TEXT_CAP 4096 /* UTF-16 units handed to Go; Go bounds further */
#define JSD_ORIGIN_CAP 512

typedef struct {
  unsigned long long id;
  int browser_id;
  int handle;
  int close_prompt; /* a tab page's beforeunload for leaving, not a reload or a popup */
  int unload; /* any beforeunload, reload and popup included */
  uint64_t key,attempt;
  int popup;
  cef_jsdialog_callback_t* callback; /* owned */
} dialog_t;

static dialog_t g_dialogs[JSD_MAX];
static unsigned long long g_next_id = 1;
static cef_jsdialog_handler_t* g_handler = NULL;

static dialog_t* dialog_free_slot(void) {
  for (int i = 0; i < JSD_MAX; i++)
    if (g_dialogs[i].callback == NULL) return &g_dialogs[i];
  return NULL;
}

static dialog_t* dialog_by_id(unsigned long long id) {
  for (int i = 0; i < JSD_MAX; i++)
    if (g_dialogs[i].callback != NULL && g_dialogs[i].id == id) return &g_dialogs[i];
  return NULL;
}
int shim_jsdialog_pending(unsigned long long id){return dialog_by_id(id)!=NULL;}

static dialog_t* dialog_by_browser(int browser_id) {
  for (int i = 0; i < JSD_MAX; i++)
    if (g_dialogs[i].callback != NULL && g_dialogs[i].browser_id == browser_id) return &g_dialogs[i];
  return NULL;
}

/* The tab that shows a dialog from browser: its own handle, or the opener's for
 * a tracked popup. 0 when this is not a page browser. */
static int dialog_owner(cef_browser_t* browser, int* popup) {
  *popup = 0;
  if (browser == NULL || browser->get_identifier == NULL) return 0;
  int id = browser->get_identifier(browser);
  int handle = shim_table_find_by_browser_id(id);
  shim_slot_t* slot = handle > 0 ? shim_slot_get(handle) : NULL;
  if (slot != NULL && shim_kind_is_page(slot->context_kind)) return handle;
  if (handle == 0 && shim_popup_tracked(id)) {
    *popup = 1;
    return shim_popup_opener_handle(id);
  }
  return 0;
}

static int clip(const cef_string_t* s, int cap) {
  if (s == NULL || s->str == NULL) return 0;
  return s->length > (size_t)cap ? cap : (int)s->length;
}

/* Takes ownership of callback on 1. kind: 1 alert, 2 confirm, 3 prompt, 4 beforeunload. */
static int raise(cef_browser_t* browser, int kind, int reload, const cef_string_t* origin,
    const cef_string_t* message, const cef_string_t* default_text, cef_jsdialog_callback_t* callback) {
  int popup = 0;
  int owner = dialog_owner(browser, &popup);
  dialog_t* d = owner > 0 || popup ? dialog_free_slot() : NULL;
  if (d == NULL || callback == NULL) return 0;
  memset(d, 0, sizeof(*d));
  d->id = g_next_id++;
  d->browser_id = browser->get_identifier(browser);
  d->handle = owner;
  d->close_prompt = kind == 4 && !reload;
  d->unload = kind == 4;
  d->popup=popup;
  shim_lifecycle_browser_t* entry=shim_lifecycle_find_browser(browser);
  if(entry){d->key=entry->token;d->attempt=entry->close_attempt;}
  d->callback = callback;
  /* The page that asks; for a popup never its opener's. */
  cef_frame_t* frame = browser->get_main_frame != NULL ? browser->get_main_frame(browser) : NULL;
  cef_string_userfree_t page = frame != NULL ? frame->get_url(frame) : NULL;
  if (frame != NULL) frame->base.release(&frame->base);
  goCefJSDialogRaised(owner, d->id, kind, popup ? d->browser_id : 0,
      popup && d->close_prompt && shim_lifecycle_operator_closing(entry), reload,entry && entry->kind==SHIM_CONTEXT_SECURE,
      page != NULL ? (const unsigned short*)page->str : NULL, page != NULL ? (int)page->length : 0,
      origin != NULL ? (const unsigned short*)origin->str : NULL, clip(origin, JSD_ORIGIN_CAP),
      message != NULL ? (const unsigned short*)message->str : NULL, clip(message, JSD_TEXT_CAP),
      message != NULL ? (int)message->length : 0,
      default_text != NULL ? (const unsigned short*)default_text->str : NULL, clip(default_text, JSD_TEXT_CAP));
  if (page != NULL) p_cef_string_userfree_utf16_free(page);
  if (kind == 4 && !reload && !popup) shim_page_close_prompt_raised(owner);
  return 1;
}

static void release_args(cef_browser_t* browser, cef_jsdialog_callback_t* callback, int kept) {
  if (!kept && callback != NULL) callback->base.release(&callback->base);
  if (browser != NULL) browser->base.release(&browser->base);
}

static int CEF_CALLBACK on_jsdialog(cef_jsdialog_handler_t* self, cef_browser_t* browser,
    const cef_string_t* origin_url, cef_jsdialog_type_t type, const cef_string_t* message_text,
    const cef_string_t* default_prompt_text, cef_jsdialog_callback_t* callback, int* suppress_message) {
  int kind = type == JSDIALOGTYPE_ALERT ? 1 : type == JSDIALOGTYPE_CONFIRM ? 2 : 3;
  shim_lifecycle_browser_t* entry = shim_lifecycle_find_browser(browser);
  int fenced = entry && !shim_profile_show_allowed(entry->profile);
  int kept = !fenced && raise(browser, kind, 0, origin_url, message_text,
      type == JSDIALOGTYPE_PROMPT ? default_prompt_text : NULL, callback);
  if (entry && entry->profile && !kept) {
#if defined(_WIN32)
    int suppress = 1; /* Never fall back to a separate, unprotected OS dialog. */
#else
    int suppress = fenced;
#endif
    if (suppress) {
      if (suppress_message) *suppress_message = 1;
      shim_secure_surface_receipt("js_dialog", fenced ? "secure_signed_out" : "shell_dialog_unavailable",
                                  "show_refused", entry->profile, entry->browser_id, 0);
    }
  }
  (void)self;
  release_args(browser, callback, kept);
  return kept;
}

static int CEF_CALLBACK on_before_unload_dialog(cef_jsdialog_handler_t* self, cef_browser_t* browser,
    const cef_string_t* message_text, int is_reload, cef_jsdialog_callback_t* callback) {
  /* A signed-out secure profile's pages cannot keep it: Leave, here, before
   * any owner sees the prompt (popups and DevTools included). */
  if (callback != NULL && shim_profile_forces_leave(browser)) {
    shim_lifecycle_browser_t* entry = shim_lifecycle_find_browser(browser);
    if (entry) shim_secure_surface_receipt("js_dialog", "secure_signed_out", "leave_answered",
                                          entry->profile, entry->browser_id, 0);
    callback->cont(callback, 1, NULL);
    (void)self;
    release_args(browser, callback, 0);
    return 1;
  }
  int kept = raise(browser, 4, is_reload != 0, NULL, message_text, NULL, callback);
#if defined(_WIN32)
  shim_lifecycle_browser_t* entry = shim_lifecycle_find_browser(browser);
  if (!kept && callback && entry && entry->profile) {
    shim_secure_surface_receipt("js_dialog", "shell_dialog_unavailable", "stay_answered",
                                entry->profile, entry->browser_id, 0);
    callback->cont(callback, 0, NULL);
    release_args(browser, callback, 0);
    return 1;
  }
#endif
  (void)self;
  release_args(browser, callback, kept);
  return kept;
}

/* Ends d without answering CEF (CEF already cancelled it, or its browser is
 * going away), then tells Go. cause: 1 reset by CEF, 2 closed, 3 browser closed. */
static void dialog_drop(dialog_t* d, int cause) {
  dialog_t done = *d;
  memset(d, 0, sizeof(*d));
  done.callback->base.release(&done.callback->base);
  goCefJSDialogReset(done.handle, done.id, cause);
}

static void CEF_CALLBACK on_reset_dialog_state(cef_jsdialog_handler_t* self, cef_browser_t* browser) {
  (void)self;
  if (browser != NULL) {
    dialog_t* d = dialog_by_browser(browser->get_identifier(browser));
    if (d != NULL) dialog_drop(d, 1);
    browser->base.release(&browser->base);
  }
}

static void CEF_CALLBACK on_dialog_closed(cef_jsdialog_handler_t* self, cef_browser_t* browser) {
  (void)self;
  if (browser != NULL) {
    /* Our own answer cleared its entry first, so only a close CEF made itself lands here. */
    dialog_t* d = dialog_by_browser(browser->get_identifier(browser));
    if (d != NULL) dialog_drop(d, 2);
    browser->base.release(&browser->base);
  }
}

/* Answers a held dialog. accept 1 is OK; text is the prompt's input. Returns 1
 * when answered, 0 when the dialog is unknown or already gone. */
int shim_jsdialog_respond(unsigned long long dialog_id, int accept, const unsigned short* text, int text_len) {
  dialog_t* d = dialog_by_id(dialog_id);
  if (d == NULL) return 0;
  cef_jsdialog_callback_t* callback = d->callback;
  int stay = d->close_prompt && accept == 0, handle = d->handle;
  uint64_t key=d->key,attempt=d->attempt;int popup=d->popup,browser_id=d->browser_id;
  memset(d, 0, sizeof(*d)); /* before cont(): it re-enters on_dialog_closed */
  cef_string_t input;
  shim_set_str(&input, text, text_len);
  callback->cont(callback, accept != 0, &input);
  callback->base.release(&callback->base);
  if(stay && attempt){
    shim_lifecycle_declined(key,attempt);
    if(popup){extern void shim_popup_close_declined(int);shim_popup_close_declined(browser_id);}
    else shim_page_close_declined(handle);
  }
  return 1;
}

// Reopening one host attempt must not answer an independent navigation or
// earlier tab-close prompt. Copy identities before cont(), which may re-enter.
void shim_jsdialog_decline_attempt(uint64_t epoch,uint64_t attempt) {
  if(epoch!=shim_lifecycle_epoch || !attempt)return;
  unsigned long long ids[JSD_MAX];int count=0;
  for(int i=0;i<JSD_MAX;i++)
    if(g_dialogs[i].callback && g_dialogs[i].close_prompt && g_dialogs[i].attempt==attempt)
      ids[count++]=g_dialogs[i].id;
  for(int i=0;i<count;i++){
    dialog_t* d=dialog_by_id(ids[i]);if(!d || d->attempt!=attempt)continue;
    shim_lifecycle_browser_t* e=shim_lifecycle_find(d->key);
    if(!e || e->retired || e->close_attempt!=attempt || e->browser_id!=d->browser_id)continue;
    int handle=d->handle;
    if(shim_jsdialog_respond(ids[i],0,NULL,0))goCefJSDialogReset(handle,ids[i],4);
  }
}

/* A forced retirement of generation began: every leave prompt its browsers
 * already hold is answered Leave. cause 5 tells Go it was answered so. */
void shim_jsdialog_leave_profile(uint64_t generation) {
  unsigned long long ids[JSD_MAX];
  int handles[JSD_MAX], count = 0;
  for (int i = 0; i < JSD_MAX; i++) {
    dialog_t* d = &g_dialogs[i];
    if (d->callback == NULL || !d->unload) continue;
    shim_lifecycle_browser_t* e = shim_lifecycle_find(d->key);
    if (e == NULL || e->retired || e->profile != generation) continue;
    ids[count] = d->id; handles[count] = d->handle; count++;
  }
  for (int i = 0; i < count; i++)
    if (shim_jsdialog_respond(ids[i], 1, NULL, 0)) goCefJSDialogReset(handles[i], ids[i], 5);
}

int shim_jsdialog_leave_open(int browser_id) {
  dialog_t* d = dialog_by_browser(browser_id);
  return d != NULL && d->close_prompt;
}

/* The browser is closing: its dialog can no longer be answered. */
void shim_jsdialog_browser_closed(int browser_id) {
  dialog_t* d = dialog_by_browser(browser_id);
  if (d != NULL) dialog_drop(d, 3);
}

static cef_jsdialog_handler_t* CEF_CALLBACK get_jsdialog_handler(cef_client_t* self) {
  (void)self;
  if (g_handler != NULL) g_handler->base.add_ref(&g_handler->base);
  return g_handler;
}

void shim_jsdialog_install(cef_client_t* client) {
  if (client == NULL) return;
  if (g_handler == NULL) {
    g_handler = (cef_jsdialog_handler_t*)shim_rc_new(sizeof(*g_handler));
    if (g_handler == NULL) return;
    g_handler->on_jsdialog = on_jsdialog;
    g_handler->on_before_unload_dialog = on_before_unload_dialog;
    g_handler->on_reset_dialog_state = on_reset_dialog_state;
    g_handler->on_dialog_closed = on_dialog_closed;
  }
  client->get_jsdialog_handler = get_jsdialog_handler;
}
