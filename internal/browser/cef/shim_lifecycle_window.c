//go:build windows || darwin || linux
#include "shim_internal.h"

typedef struct life_window {
 struct life_window* next;
 uint64_t token,profile;
 uintptr_t native_handle;
 int kind, failed, hide_confirmed;
} life_window_t;
static life_window_t* windows;
static uint64_t next_window;

/* Secure generation IDs increase for the lifetime of the process, and only
 * one can admit windows. The identity-end hook publishes the fence before
 * it queues any UI work. Delayed work cannot reopen an older generation. */
#include <stdatomic.h>

extern void goCefSecureSurfaceReceipt(char*, char*, char*, uint64_t, int, int);
void shim_secure_surface_receipt(char* surface, char* cause, char* effect, uint64_t generation, int browser_id, int native_error) {
 goCefSecureSurfaceReceipt(surface,cause,effect,generation,browser_id,native_error);
}
static _Atomic uint64_t hidden_through;

void shim_profile_fence(uint64_t generation) {
 uint64_t previous=atomic_load(&hidden_through);
 while(generation>previous && !atomic_compare_exchange_weak(&hidden_through,&previous,generation)) {}
}
static int profile_hidden(uint64_t generation) {
 return generation && generation<=atomic_load(&hidden_through);
}
static int hide_profile_window(life_window_t* w) {
 if(!w->native_handle) return 0;
 int hidden=shim_window_native_hide(w->native_handle);
 if(hidden && !w->hide_confirmed)
  shim_secure_surface_receipt(w->kind==SHIM_WINDOW_PAGE?"page_window":(w->kind==SHIM_WINDOW_DEVTOOLS?"devtools_window":"popup_window"),
                              "secure_signed_out","window_hidden",w->profile,0,0);
 w->hide_confirmed=hidden;
 return hidden;
}
static void hide_if_hidden(life_window_t* w) {
 if(w->kind!=SHIM_WINDOW_SHELL && profile_hidden(w->profile))
  hide_profile_window(w);
}

/* The native show gate. Every native show of a window that belongs to a
 * profile (a popup frame adopted, a Views popup or DevTools window ordered in,
 * a DevTools window CEF creates itself) asks it first, and a window of a
 * profile a sign-out has hidden is never shown. Generation 0 (no secure
 * profile) is always allowed. */
int shim_profile_show_allowed(uint64_t generation) { return !profile_hidden(generation); }
#if defined(_WIN32)
int shim_lifecycle_native_window_owner(uintptr_t handle,uint64_t* profile) {
 int owner=SHIM_NATIVE_OWNER_NONE;*profile=0;
 if(handle)for(life_window_t* w=windows;w;w=w->next){
  if(w->native_handle!=handle)continue;
  owner=w->kind==SHIM_WINDOW_SHELL?SHIM_NATIVE_OWNER_SHELL:SHIM_NATIVE_OWNER_PAGE;
  if(w->profile){*profile=w->profile;break;}
 }
 return owner;
}
uint64_t shim_lifecycle_window_profile_where(int (*match)(uintptr_t,uintptr_t),uintptr_t arg) {
 for(life_window_t* w=windows;w;w=w->next)
  if(w->profile && w->native_handle && match(w->native_handle,arg))return w->profile;
 return 0;
}
#endif
int shim_lifecycle_window_show_allowed(uint64_t token) {
 for(life_window_t* w=windows;w;w=w->next) if(w->token==token) return !profile_hidden(w->profile);
 return 1;
}
int shim_lifecycle_window_hide(uint64_t token) {
 for(life_window_t* w=windows;w;w=w->next) if(w->token==token) return shim_window_native_hide(w->native_handle);
 return 0;
}

uint64_t shim_lifecycle_window_reserve(int kind) {
 // A reserved asynchronous browser may produce its window after the fence.
 // Admission belongs at creation reservation, never at owner construction.
 if(shim_lifecycle_phase==SHIM_LIFE_RETIRED) return 0;
 life_window_t* w=calloc(1,sizeof(*w));
 if(!w) return 0;
 w->token=++next_window; w->kind=kind; w->next=windows; windows=w;
 shim_lifecycle_changed(); return w->token;
}
void shim_lifecycle_window_bind(uint64_t token,uintptr_t native_handle) {
 for(life_window_t* w=windows;w;w=w->next) if(w->token==token) { w->native_handle=native_handle; hide_if_hidden(w); return; }
}
void shim_lifecycle_window_profile(uint64_t token,uint64_t generation) {
 for(life_window_t* w=windows;w;w=w->next)if(w->token==token){w->profile=generation;hide_if_hidden(w);return;}
}
unsigned int shim_lifecycle_profile_windows(uint64_t generation) {
 unsigned int n=0;for(life_window_t* w=windows;w;w=w->next)if(w->profile==generation)n++;return n;
}
void shim_lifecycle_window_retire(uint64_t token) {
 life_window_t** at=&windows;
 while(*at) {
  life_window_t* w=*at;
  if(w->token==token) { *at=w->next; free(w); shim_lifecycle_changed(); return; }
  at=&w->next;
 }
}
void shim_lifecycle_window_retire_handle(uintptr_t handle) {
 for(life_window_t* w=windows;w;w=w->next)
  if(handle && w->native_handle==handle) { shim_lifecycle_window_retire(w->token); return; }
}
void shim_lifecycle_window_destroy_failed(uint64_t token) {
 for(life_window_t* w=windows;w;w=w->next) if(w->token==token) { w->failed=1; shim_lifecycle_changed(); return; }
}
int shim_lifecycle_window_state(uint64_t token,uintptr_t expected_handle){
 if(!token)return -1;
 for(life_window_t* w=windows;w;w=w->next)if(w->token==token)
  return expected_handle && w->native_handle==expected_handle?1:-1;
 return 0;
}
unsigned int shim_lifecycle_window_count(int exclude_shell) {
 unsigned int n=0;
 for(life_window_t* w=windows;w;w=w->next) if(!exclude_shell || w->kind!=SHIM_WINDOW_SHELL) n++;
 return n;
}

/* Takes every window of the profile off screen now, popups and DevTools
 * included, and keeps the profile's later windows off screen. Returns how many
 * the platform confirmed off screen; *unconfirmed counts the rest, a window not
 * yet bound to its native handle among them. */
unsigned int shim_profile_hide(uint64_t generation,unsigned int* unconfirmed) {
 unsigned int hidden=0,missed=0;
 shim_profile_fence(generation);
 for(life_window_t* w=windows;w;w=w->next){
  if(!generation || w->profile!=generation || w->kind==SHIM_WINDOW_SHELL) continue;
  if(hide_profile_window(w)) hidden++;
  else missed++;
 }
#if defined(_WIN32)
 if(generation)shim_secure_transients_hide(generation,&hidden,&missed);
#endif
 if(unconfirmed) *unconfirmed=missed;
 return hidden;
}
