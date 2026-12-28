//go:build windows || darwin || linux
#include "shim_internal.h"
#include "shim_webrtc.h"
#if defined(__APPLE__)
#include "shim_mac_popup_window.h"
#endif
uint64_t shim_lifecycle_epoch, shim_lifecycle_attempt;
int shim_lifecycle_phase, shim_lifecycle_shell_permitted;
shim_lifecycle_browser_t* shim_lifecycle_browsers;
static uint64_t next_token;
static int capture_creation, captured_handle;
static uint64_t captured_key;
static int initialized, native_called, declined;
static unsigned int failed_native_reservations;
static shim_lifecycle_browser_t* popup_scope;
static int collecting, collect_again;
unsigned int shim_lifecycle_callbacks;
static void publish(shim_lifecycle_browser_t* e,int state);

void shim_lifecycle_changed(void) { goCefLifecycleWake(shim_lifecycle_epoch); }
void shim_lifecycle_native_reservation_failed(void){failed_native_reservations++;shim_lifecycle_changed();}
/* A reservation-less DevTools creation has a dedicated close callback.
 * Until that callback, its process-level obligation still blocks teardown. */
void shim_lifecycle_native_reservation_settled(void) {
 if(failed_native_reservations)failed_native_reservations--;
 shim_lifecycle_changed();
}
void shim_lifecycle_initialize(uint64_t epoch) {
 shim_lifecycle_epoch=epoch; shim_lifecycle_attempt=0;
 shim_lifecycle_phase=SHIM_LIFE_RUNNING; initialized=0; native_called=0;
 shim_lifecycle_shell_permitted=0; declined=0;
 failed_native_reservations=0;
}
void shim_lifecycle_initialized(void) { initialized=1; shim_lifecycle_changed(); }
int shim_lifecycle_admits_creation(void) { return shim_lifecycle_phase==SHIM_LIFE_RUNNING && !failed_native_reservations; }
shim_lifecycle_browser_t* shim_lifecycle_popup_scope_enter(shim_lifecycle_browser_t* e) { shim_lifecycle_browser_t* old=popup_scope; popup_scope=e; return old; }
void shim_lifecycle_popup_scope_leave(shim_lifecycle_browser_t* old) { popup_scope=old; }
int shim_lifecycle_popup_capacity_reserve_current(void) {
 if(!popup_scope || popup_scope->created || popup_scope->retired || popup_scope->popup_id<0)return 0;
 popup_scope->popup_capacity_reserved=1; return 1;
}
unsigned int shim_lifecycle_popup_capacity_count(void) {
 unsigned int n=0;
 for(shim_lifecycle_browser_t* e=shim_lifecycle_browsers;e;e=e->next)
  if(e->popup_capacity_reserved && !e->retired)n++;
 return n;
}

static shim_lifecycle_browser_t* reserve_owner(int handle,int kind,uint64_t profile,int opener,int popup) {
 shim_lifecycle_browser_t* e=calloc(1,sizeof(*e));
 if (!e) { shim_creation_fail("lifecycle_reservation_failed"); return NULL; }
 e->epoch=shim_lifecycle_epoch; e->token=++next_token; e->handle=handle;
 e->is_shell=kind==SHIM_CONTEXT_SHELL && handle>0;
 e->kind=kind; e->profile=profile; e->browser_id=-1; e->opener_id=opener; e->popup_id=popup;
 // Capture the projection anchor while the opener still exists. Its native
 // profile and key remain this reservation's independent authority.
 e->popup.opener_handle=shim_table_find_by_browser_id(opener);
 if(!e->popup.opener_handle)e->popup.opener_handle=shim_popup_opener_handle(opener);
#if defined(_WIN32)
 if(shim_kind_is_page(kind) || handle==0){
  e->window_token=shim_lifecycle_window_reserve(handle==0?SHIM_WINDOW_POPUP:SHIM_WINDOW_PAGE);
  if(!e->window_token){free(e);shim_creation_fail("page_window_reservation_failed");return NULL;}
  shim_lifecycle_window_profile(e->window_token,profile);
 }
#endif
 e->next=shim_lifecycle_browsers; shim_lifecycle_browsers=e;
 if(capture_creation && handle>0 && !captured_key){captured_key=e->token;captured_handle=handle;}
 publish(e,0); return e;
}
shim_lifecycle_browser_t* shim_lifecycle_reserve(int handle,int kind,uint64_t profile,int opener,int popup) {
 if (!shim_lifecycle_admits_creation()) { shim_creation_fail("host_closing"); return NULL; }
 if(!shim_profile_admits_creation(profile)){shim_creation_fail("profile_retiring");return NULL;}
 return reserve_owner(handle,kind,profile,opener,popup);
}
shim_lifecycle_browser_t* shim_lifecycle_reserve_native(int kind,uint64_t profile,int opener) {
 // A void callback reports an already-admitted native operation. Ownership
 // cannot be refused by toggling admission or consulting a retiring profile.
 shim_lifecycle_browser_t* e=reserve_owner(0,kind,profile,opener,-1);
 if(!e){
  // The void native admission cannot be vetoed, even under allocation failure.
  // Preserve its failure as a process-owner obligation; never certify zero.
  shim_lifecycle_native_reservation_failed();
 }
 return e;
}
shim_lifecycle_browser_t* shim_lifecycle_find(uint64_t token) {
 for (shim_lifecycle_browser_t* e=shim_lifecycle_browsers;e;e=e->next)
  if(e->token==token && e->epoch==shim_lifecycle_epoch) return e;
 return NULL;
}
shim_lifecycle_browser_t* shim_lifecycle_find_browser(cef_browser_t* browser) {
 if(!browser) return NULL;
 int id=browser->get_identifier(browser);
 for(shim_lifecycle_browser_t* e=shim_lifecycle_browsers;e;e=e->next)
  if(e->created && !e->retired && e->browser_id==id) return e;
 return NULL;
}
static void publish(shim_lifecycle_browser_t* e,int state) {
 goCefLifecycleBrowser(e->epoch,e->token,e->handle,e->browser_id,e->kind,e->popup_id>=0?e->opener_id:-1,e->profile,e->close_attempt,state);
 shim_lifecycle_changed();
}
void shim_lifecycle_created(shim_lifecycle_browser_t* e,cef_browser_t* browser) {
 if(!e || !browser || e->created) return;
 // A pending opener may have retired. A late actual browser is nevertheless
 // owned and quarantined rather than discarded with its reservation.
 e->created=1; e->retired=0; e->browser_id=browser->get_identifier(browser);
 browser->base.add_ref(&browser->base); e->browser=browser;
 shim_rtc_created(e);
 // The default client checks that Chrome chose a separate top-level window
 // before binding its window owner. It may have joined an existing shell.
 if(e->kind!=SHIM_CONTEXT_NATIVE_CHROME)shim_lifecycle_bind_browser_window(e);
 shim_private_context_created(e->kind,e->handle);
 publish(e,1);
}
void shim_lifecycle_adopted(cef_browser_t* browser,int handle) {
 shim_lifecycle_browser_t* e=shim_lifecycle_find_browser(browser);
 if(!e) return;
 e->handle=handle; e->adopted=handle>0; publish(e,1);
 shim_private_context_created(e->kind,e->handle);
}
void shim_lifecycle_presented(cef_browser_t* browser) {
 shim_lifecycle_browser_t* e=shim_lifecycle_find_browser(browser);if(e)e->presented=1;
}
void shim_lifecycle_kept(shim_lifecycle_browser_t* e) { e->kept=1; publish(e,2); }
void shim_lifecycle_before_close(cef_browser_t* browser) {
 shim_lifecycle_browser_t* e=shim_lifecycle_find_browser(browser);
 if(!e) return;
#if defined(__APPLE__)
 shim_mac_popup_browser_before_close(browser);
#endif
#if defined(__linux__)
 shim_lifecycle_bind_browser_window(e);
 if(e->window_token && !e->window_bound){shim_lifecycle_window_retire(e->window_token);e->window_token=0;} /* it never had a window of its own */
#endif
 // An opener closing is not CEF's OnBeforePopupAborted witness. Keep its
 // admitted child reservations and window owners until their own callbacks.
 if(!shim_profile_show_allowed(e->profile))
  shim_secure_surface_receipt(e->secure_devtools?"devtools_window":(e->handle>0?"page_window":"popup_window"),
                              "secure_signed_out","browser_closed",e->profile,e->browser_id,0);
 e->retired=1; e->closing=0;
 shim_rtc_forget(e->browser_id);
 cef_browser_t* owned=e->browser; e->browser=NULL;
 if(owned) owned->base.release(&owned->base);
 shim_private_context_prune(e->kind);
 if(e->kept)shim_lifecycle_changed(); /* closed for Go already */
 else publish(e,2);
}
void shim_lifecycle_envelope_released(shim_lifecycle_browser_t* e) {
 if(!e) return;
 uint64_t epoch=e->epoch;
 // May run on a CEF worker. The UI census keeps this allocation until it
 // observes this final release; no UI list access occurs on the worker.
 shim_life_atomic_store(&e->envelope_released,1);
 goCefLifecycleWake(epoch);
}
static void collect(void) {
 if(collecting){collect_again=1;return;} collecting=1;
 do {
  collect_again=0;
  for(shim_lifecycle_browser_t* e=shim_lifecycle_browsers,*next;e;e=next) {
   next=e->next; LONG released=shim_life_atomic_load(&e->envelope_released);
   if(released && !e->created && !e->retired) {
    e->retired=1;
    if(e->opener_id>=0 && e->popup_id>=0) {
     // Zero handle limits family cleanup to this exact opener/popup pair.
     shim_popup_frame_abort(e->opener_id,e->popup_id,0);
     shim_popup_request_drop(e->opener_id,e->popup_id,0);
     shim_popup_tab_abort(e->opener_id,e->popup_id);
    }
    shim_private_context_prune(e->kind);
    publish(e,2);
   }
#if defined(_WIN32) || defined(__linux__)
   if(e->secure_devtools && e->retired && !shim_lifecycle_callbacks)shim_devtools_release(e);
   if(e->devtools_frame)continue;
#endif
   if(released && !e->created && e->window_token){shim_lifecycle_window_retire(e->window_token);e->window_token=0;}
   if(released && !e->created && e->root_window_token){shim_lifecycle_window_retire(e->root_window_token);e->root_window_token=0;}
   if(released && e->retired) {
    shim_lifecycle_browser_t** at=&shim_lifecycle_browsers;
    while(*at && *at!=e)at=&(*at)->next;
    if(*at==e){*at=e->next;free(e);}
   }
  }
 } while(collect_again);
 collecting=0;
}
void shim_lifecycle_collect(void){collect();}
void shim_lifecycle_capture_creation_begin(void){capture_creation=1;captured_key=0;captured_handle=0;}
uint64_t shim_lifecycle_capture_creation_end(int* handle){
 capture_creation=0;if(handle)*handle=captured_handle;return captured_key;
}
void shim_lifecycle_popup_aborted(int opener,int popup) {
 for(shim_lifecycle_browser_t* e=shim_lifecycle_browsers;e;e=e->next)
  if(!e->created && !e->retired && e->opener_id==opener && (popup<0 || e->popup_id==popup)) {
   e->retired=1;
   if(e->window_token){shim_lifecycle_window_retire(e->window_token);e->window_token=0;}
   if(e->root_window_token){shim_lifecycle_window_retire(e->root_window_token);e->root_window_token=0;}
   shim_private_context_prune(e->kind);
   publish(e,2);
  }
}
int shim_lifecycle_popup_id(cef_browser_t* browser) {
 shim_lifecycle_browser_t* e=shim_lifecycle_find_browser(browser); return e?e->popup_id:-1;
}
uint64_t shim_lifecycle_browser_key(int handle) {
 for(shim_lifecycle_browser_t* e=shim_lifecycle_browsers;e;e=e->next)
  if(!e->retired && !e->kept && e->created && e->handle==handle) return e->token;
 return 0;
}
uint64_t shim_lifecycle_creation_key(int handle) {
 for(shim_lifecycle_browser_t* e=shim_lifecycle_browsers;e;e=e->next)
  if(e->handle==handle)return e->token;
 return 0;
}
uint64_t shim_lifecycle_close_attempt(cef_browser_t* browser) {
 shim_lifecycle_browser_t* e=shim_lifecycle_find_browser(browser); return e?e->close_attempt:0;
}
int shim_lifecycle_operator_closing(const shim_lifecycle_browser_t* e) {
 return e && !e->retired && e->closing && e->operator_close;
}
void shim_lifecycle_declined(uint64_t key,uint64_t attempt) {
 shim_lifecycle_browser_t* e=shim_lifecycle_find(key);
 if(!e || e->retired || !attempt || e->close_attempt!=attempt) return;
 /* A Stay that answers the ordinary close a forced close superseded changes
  * nothing: the forced close goes on. */
 if(e->forced) return;
 e->closing=0; e->leaving=0; e->declined=1; e->operator_close=0;
 if((attempt==shim_lifecycle_attempt || e->join_attempt==shim_lifecycle_attempt) && !shim_lifecycle_shell_permitted) {
  declined=1;
  extern void goCefLifecycleDeclined(unsigned long long,unsigned long long);
  goCefLifecycleDeclined(shim_lifecycle_epoch,shim_lifecycle_attempt);
 }
 publish(e,3);
}
void shim_lifecycle_snapshot(shim_lifecycle_snapshot_t* out) {
 collect(); memset(out,0,sizeof(*out));
 out->epoch=shim_lifecycle_epoch; out->attempt=shim_lifecycle_attempt;
 out->phase=shim_lifecycle_phase; out->initialized=initialized;
 out->native_called=native_called;
 out->shell_permitted=shim_lifecycle_shell_permitted; out->declined=declined;
 out->windows=shim_lifecycle_window_count(0); out->callbacks=shim_lifecycle_callbacks;
 out->pending=out->non_shell=out->visible=failed_native_reservations;
 int waiting_hidden=0;
 for(shim_lifecycle_browser_t* e=shim_lifecycle_browsers;e;e=e->next) {
  if(e->retired) continue;
  int hidden=shim_kind_is_hidden(e->kind);
  if(!e->is_shell)out->non_shell++;
  if(!e->is_shell && !hidden)out->visible++;
  /* Give the wait log one real browser from this census. The shell
   * intentionally stays open until all other owners have retired. A page of
   * the person's comes before a hidden browser. */
  if(!e->is_shell && e->created && (!out->waiting_browser_id || (waiting_hidden && !hidden))) {
   waiting_hidden=hidden;
   out->waiting_browser_id=e->browser_id;
   out->waiting_handle=e->handle;
   out->waiting_kind=e->kind;
   out->waiting_closing=e->closing;
  }
  if(e->created) out->live++; else out->pending++;
 }
}
int shim_lifecycle_begin(uint64_t epoch,uint64_t attempt) {
 if(epoch!=shim_lifecycle_epoch || !attempt || shim_lifecycle_phase==SHIM_LIFE_RETIRED) return 0;
 if(shim_lifecycle_phase>=SHIM_LIFE_CLOSING) return attempt==shim_lifecycle_attempt;
 shim_lifecycle_phase=SHIM_LIFE_CLOSING; shim_lifecycle_attempt=attempt;
 declined=0; shim_lifecycle_changed(); return 1;
}
int shim_lifecycle_reopen(uint64_t epoch,uint64_t attempt) {
 if(epoch!=shim_lifecycle_epoch || attempt!=shim_lifecycle_attempt || !declined || shim_lifecycle_shell_permitted) return 0;
 shim_jsdialog_decline_attempt(epoch,attempt);
 shim_lifecycle_phase=SHIM_LIFE_RUNNING; shim_lifecycle_attempt=0; declined=0;
 shim_lifecycle_changed(); return 1;
}
int shim_lifecycle_permit_shell(uint64_t epoch,uint64_t attempt) {
 if(epoch==shim_lifecycle_epoch && attempt==shim_lifecycle_attempt && shim_lifecycle_shell_permitted && !declined)return 1;
 if(epoch!=shim_lifecycle_epoch || attempt!=shim_lifecycle_attempt || declined || shim_lifecycle_phase!=SHIM_LIFE_CLOSING) return 0;
 for(shim_lifecycle_browser_t* e=shim_lifecycle_browsers;e;e=e->next)
  if(!e->retired && !e->is_shell)return 0;
 if(shim_lifecycle_window_count(1))return 0;
 shim_lifecycle_shell_permitted=1; shim_lifecycle_changed(); return 1;
}
int shim_lifecycle_can_shutdown(uint64_t epoch,uint64_t attempt) {
 shim_lifecycle_snapshot_t s; shim_lifecycle_snapshot(&s);
 return epoch==s.epoch && attempt==s.attempt && (s.phase==SHIM_LIFE_CLOSING || s.phase==SHIM_LIFE_NATIVE_STARTED) && !s.native_called &&
  s.shell_permitted && !s.declined && !s.live && !s.pending && !s.windows && !s.callbacks;
}
int shim_lifecycle_shutdown_enter(uint64_t epoch,uint64_t attempt) {
 if(!shim_lifecycle_can_shutdown(epoch,attempt)) return 0;
 shim_lifecycle_phase=SHIM_LIFE_NATIVE_STARTED; shim_lifecycle_changed(); return 1;
}
void shim_lifecycle_shutdown_returned(void) {
 initialized=0; shim_lifecycle_phase=SHIM_LIFE_RETIRED;
 collect(); shim_lifecycle_changed();
}
int shim_lifecycle_native_call_enter(void) {
 if(native_called || shim_lifecycle_phase!=SHIM_LIFE_NATIVE_STARTED)return 0;
 native_called=1;
 goCefLifecycleNativeEntering(shim_lifecycle_epoch,shim_lifecycle_attempt);
 return 1;
}
