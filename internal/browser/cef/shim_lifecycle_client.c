//go:build windows || darwin || linux
#include "shim_internal.h"
#include "shim_site_policy.h"
#if defined(__APPLE__)
#include "shim_mac_popup_window.h"
#endif

/* CEF transfers one reference for each non-self RefPtr callback argument.
 * Lifespan backing hooks borrow browser/frame; this proxy consumes them
 * after its last use. Process-message forwarding instead transfers ownership
 * to its backing callback (shim_read_client_process_message). */
typedef struct {
 cef_life_span_handler_t api;
 LONG refs;
 cef_life_span_handler_t* backing;
 cef_client_t* client;
 cef_client_t* owner;
 shim_lifecycle_browser_t* entry;
 shim_lifecycle_browser_t* fallback;
} life_handler_t;
typedef struct {
 cef_client_t api;
 LONG refs;
 cef_client_t* backing;
 life_handler_t* life;
} life_client_t;

#define REFCOUNT(prefix,type) \
static void CEF_CALLBACK prefix##_add(cef_base_ref_counted_t* b){InterlockedIncrement(&((type*)b)->refs);} \
static int CEF_CALLBACK prefix##_one(cef_base_ref_counted_t* b){return shim_life_atomic_load(&((type*)b)->refs)==1;} \
static int CEF_CALLBACK prefix##_any(cef_base_ref_counted_t* b){return shim_life_atomic_load(&((type*)b)->refs)>0;}
REFCOUNT(life,life_handler_t)
REFCOUNT(client,life_client_t)
static int CEF_CALLBACK life_release(cef_base_ref_counted_t* b) {
 life_handler_t* p=(life_handler_t*)b;
 if(InterlockedDecrement(&p->refs))return 0;
 if(p->backing)p->backing->base.release(&p->backing->base);
 p->client->base.release(&p->client->base);
 for(shim_lifecycle_browser_t* e=p->fallback;e;){
  // UI collection may free this entry as soon as final release is published.
  shim_lifecycle_browser_t* next=e->fallback_next;
  shim_lifecycle_envelope_released(e);e=next;
 }
 shim_lifecycle_envelope_released(p->entry);free(p);return 1;
}
static int CEF_CALLBACK client_release(cef_base_ref_counted_t* b) {
 life_client_t* p=(life_client_t*)b;
 if(InterlockedDecrement(&p->refs))return 0;
 p->life->api.base.release(&p->life->api.base);
 p->backing->base.release(&p->backing->base);free(p);return 1;
}
/* The entry of a browser that carries this handler. A DevTools proxy
 * allocation can fail after CEF admits its void callback; the browser then
 * carries its opener's handler, which keeps the reservation in fallback. */
static shim_lifecycle_browser_t* handler_entry(life_handler_t* p,int browser_id) {
 shim_lifecycle_browser_t* e=p->entry;
 if(!e->created || e->browser_id==browser_id)return e;
 for(e=p->fallback;e;e=e->fallback_next)if(!e->created && !e->retired)return e;
 return NULL;
}
static void CEF_CALLBACK after_created(cef_life_span_handler_t* self,cef_browser_t* browser) {
 life_handler_t* p=(life_handler_t*)self;
 shim_lifecycle_callbacks++;
 shim_lifecycle_browser_t* e=handler_entry(p,browser->get_identifier(browser));
 if(!e)goto done;
 shim_lifecycle_created(e,browser);
 int old=g_pending_handle;g_pending_handle=e->handle;
 if(p->backing && p->backing->on_after_created)p->backing->on_after_created(p->backing,browser);
 g_pending_handle=old;
 int handle=shim_table_find_by_browser_id(e->browser_id);
 if(handle)shim_lifecycle_adopted(browser,handle);
#if defined(__APPLE__)
 shim_mac_popup_place(e);
#endif
 if(e->close_on_created && !e->retired){
  int cleanup=(e->secure_devtools || (e->profile && !e->presented))?SHIM_LIFECYCLE_CLOSE_NEVER_SHOWN:0;
  int rc=shim_lifecycle_close(e->token,shim_lifecycle_attempt,cleanup);
  if(e->profile && rc<=0)
   shim_secure_surface_receipt(e->secure_devtools?"devtools_window":"popup_window", "late_creation", "close_failed", e->profile, e->browser_id, rc);
 }
done:
 browser->base.release(&browser->base);
 shim_lifecycle_callbacks--;shim_lifecycle_changed();
}
static void CEF_CALLBACK before_close(cef_life_span_handler_t* self,cef_browser_t* browser) {
 life_handler_t* p=(life_handler_t*)self;
 shim_lifecycle_callbacks++;
 /* Only a DevTools browser whose reservation failed has no entry; its failure ends here. */
 int unreserved=!shim_lifecycle_find_browser(browser);
 if(p->backing && p->backing->on_before_close)p->backing->on_before_close(p->backing,browser);
 shim_lifecycle_before_close(browser);browser->base.release(&browser->base);
 if(unreserved)shim_lifecycle_native_reservation_settled();
 shim_lifecycle_callbacks--;shim_lifecycle_changed();
}
static int CEF_CALLBACK do_close(cef_life_span_handler_t* self,cef_browser_t* browser) {
 life_handler_t* p=(life_handler_t*)self;
 shim_lifecycle_browser_t* e=shim_lifecycle_find_browser(browser);
 int result=0;
 if(!(e && !e->is_shell && e->handle==0) && p->backing && p->backing->do_close)
  result=p->backing->do_close(p->backing,browser);
 browser->base.release(&browser->base);
 return result;
}
static int before_popup_impl(cef_life_span_handler_t* self,cef_browser_t* browser,cef_frame_t* frame,
 int popup_id,const cef_string_t* url,const cef_string_t* name,cef_window_open_disposition_t disposition,
 int gesture,const cef_popup_features_t* features,cef_window_info_t* wi,cef_client_t** client,
 cef_browser_settings_t* settings,cef_dictionary_value_t** extra,int* no_js) {
 life_handler_t* p=(life_handler_t*)self;
 shim_lifecycle_browser_t* opener=shim_lifecycle_find_browser(browser);
 if(!opener){
  if(p->entry && p->entry->kind==SHIM_CONTEXT_PRIVATE)
   shim_private_popup_refused(p->entry->handle,url,"private_opener_unavailable");
  return 1;
 }
 // The native show gate: a profile a sign-out has hidden opens no popup.
 if(!shim_profile_show_allowed(opener->profile)){
  shim_secure_surface_receipt("popup_window", "secure_signed_out", "creation_refused", opener->profile, opener->browser_id, 0);
  return 1;
 }
 if(shim_site_refused(browser,url,SHIM_SITE_POPUP))return 1;
 int private_popup=opener->kind==SHIM_CONTEXT_PRIVATE;
 uint64_t started=private_popup?GetTickCount64():0;
 if(private_popup && !shim_private_popup_admitted(opener,browser,url,disposition))return 1;
 shim_lifecycle_browser_t* e=shim_lifecycle_reserve(0,opener->kind,opener->profile,opener->browser_id,popup_id);
 if(!e){
  if(private_popup)shim_private_popup_refused(opener->handle,url,shim_creation_error());
  return 1;
 }
 e->popup_started=started;
 e->initial_target=!shim_url_is_blank(url);
 shim_lifecycle_browser_t* previous=shim_lifecycle_popup_scope_enter(e);
 int refused=p->backing && p->backing->on_before_popup?p->backing->on_before_popup(p->backing,browser,frame,
  popup_id,url,name,disposition,gesture,features,wi,client,settings,extra,no_js):0;
 shim_lifecycle_popup_scope_leave(previous);
 if(private_popup && (refused || !client || !shim_popup_tab_reserved(e->opener_id,popup_id))){
  shim_popup_tab_abort(e->opener_id,popup_id);
  shim_popup_request_drop(e->opener_id,popup_id,0);
  shim_private_popup_refused(opener->handle,url,"private_tab_reservation_failed");
  shim_lifecycle_envelope_released(e);return 1;
 }
 if(refused || !client) {shim_lifecycle_envelope_released(e);return 1;}
#if defined(_WIN32)
 if(!shim_popup_tab_reserved(e->opener_id,popup_id)){
  e->root_window_token=shim_lifecycle_window_reserve(SHIM_WINDOW_POPUP);
  if(!e->root_window_token){
   shim_popup_frame_abort(e->opener_id,popup_id,0);shim_popup_request_drop(e->opener_id,popup_id,0);
   shim_lifecycle_envelope_released(e);return 1;
  }
  shim_lifecycle_window_profile(e->root_window_token,e->profile);
 }
#endif
#if defined(__linux__) || defined(__APPLE__)
 int native_window=1;
#if defined(__APPLE__)
 native_window=!shim_popup_tab_reserved(e->opener_id,popup_id);
 e->popup_width=features && features->widthSet?features->width:0;
 e->popup_height=features && features->heightSet?features->height:0;
 if(features){e->popup_x=features->x;e->popup_y=features->y;e->popup_x_set=features->xSet;e->popup_y_set=features->ySet;}
#endif
 if(native_window){
  e->window_token=shim_lifecycle_window_reserve(SHIM_WINDOW_POPUP);
  if(!e->window_token){shim_lifecycle_envelope_released(e);return 1;}
  shim_lifecycle_window_profile(e->window_token,e->profile);
 }
#endif
 cef_client_t* source=*client==p->owner?p->client:*client;
 cef_client_t* proxy=shim_lifecycle_client(source?source:p->client,e);
 if(!proxy){
  if(private_popup)shim_private_popup_refused(opener->handle,url,"lifecycle_client_allocation_failed");
  shim_popup_frame_abort(e->opener_id,popup_id,0);shim_popup_tab_abort(e->opener_id,popup_id);
  shim_popup_request_drop(e->opener_id,popup_id,0);
  shim_lifecycle_popup_aborted(e->opener_id,popup_id);shim_lifecycle_envelope_released(e);return 1;
 }
 if(*client)(*client)->base.release(&(*client)->base);
 *client=proxy;return 0;
}
/* By-ref inputs are transfers too. Replacements consume the old input at the
 * assignment site; unchanged inputs are consumed here. CEF compares the old
 * pointer without dereferencing it and unwraps only changed output pointers. */
static void release_unchanged_popup_inputs(cef_client_t* old_client,cef_client_t** client,
 cef_dictionary_value_t* old_extra,cef_dictionary_value_t** extra) {
 if(old_extra && extra && *extra==old_extra)old_extra->base.release(&old_extra->base);
 if(old_client && client && *client==old_client)old_client->base.release(&old_client->base);
}
static int CEF_CALLBACK before_popup(cef_life_span_handler_t* self,cef_browser_t* browser,cef_frame_t* frame,
 int popup_id,const cef_string_t* url,const cef_string_t* name,cef_window_open_disposition_t disposition,
 int gesture,const cef_popup_features_t* features,cef_window_info_t* wi,cef_client_t** client,
 cef_browser_settings_t* settings,cef_dictionary_value_t** extra,int* no_js) {
 cef_client_t* old_client=client?*client:NULL;
 cef_dictionary_value_t* old_extra=extra?*extra:NULL;
 int refused=before_popup_impl(self,browser,frame,popup_id,url,name,disposition,
  gesture,features,wi,client,settings,extra,no_js);
 release_unchanged_popup_inputs(old_client,client,old_extra,extra);
 if(frame)frame->base.release(&frame->base);
 browser->base.release(&browser->base);
 return refused;
}
static void CEF_CALLBACK popup_aborted(cef_life_span_handler_t* self,cef_browser_t* browser,int popup_id) {
 life_handler_t* p=(life_handler_t*)self;
 shim_lifecycle_browser_t* opener=shim_lifecycle_find_browser(browser);
 if(opener && opener->kind==SHIM_CONTEXT_PRIVATE)
  shim_private_popup_refused(opener->handle,NULL,"creation_aborted");
 shim_lifecycle_popup_aborted(browser->get_identifier(browser),popup_id);
 if(p->backing && p->backing->on_before_popup_aborted)p->backing->on_before_popup_aborted(p->backing,browser,popup_id);
 browser->base.release(&browser->base);
}
static void before_devtools_impl(cef_life_span_handler_t* self,cef_browser_t* browser,
 cef_window_info_t* wi,cef_client_t** client,cef_browser_settings_t* settings,
 cef_dictionary_value_t** extra,int* default_window) {
 life_handler_t* p=(life_handler_t*)self;
 // This void callback cannot veto an already-initiated creation. The command
 // hook fences fresh ingress; this reservation owns its late settlement.
 shim_lifecycle_browser_t* opener=shim_lifecycle_find_browser(browser);
 if(!opener)opener=p->entry;
 shim_lifecycle_browser_t* e=shim_lifecycle_reserve_native(opener->kind,opener->profile,opener->browser_id);
 if(e)e->popup_capacity_reserved=1;
 if(p->backing && p->backing->on_before_dev_tools_popup)p->backing->on_before_dev_tools_popup(p->backing,browser,wi,client,settings,extra,default_window);
 if(e && !shim_profile_show_allowed(opener->profile))e->close_on_created=1;
#if defined(_WIN32) || defined(__linux__)
 // CEF shows its external child itself. Keep that child inside a hidden
 // frame until after the native sign-out and capture checks.
 if(opener->profile){
  shim_devtools_prepare(e,opener,wi);
  if(!e && client){
   if(*client)(*client)->base.release(&(*client)->base);
   *client=shim_devtools_quarantine_client();
   return;
  }
 }
#endif
#if defined(_WIN32)
 if(e && !e->secure_devtools){
  e->root_window_token=shim_lifecycle_window_reserve(SHIM_WINDOW_POPUP);
  shim_lifecycle_window_profile(e->root_window_token,e->profile);
  if(!e->root_window_token)shim_lifecycle_native_reservation_failed();
 }
#endif
#if defined(__linux__) || defined(__APPLE__)
 if(e){
  e->window_token=shim_lifecycle_window_reserve(SHIM_WINDOW_POPUP);shim_lifecycle_window_profile(e->window_token,e->profile);
#if defined(__linux__)
  if(!e->window_token)shim_lifecycle_native_reservation_failed();
#endif /* on a Mac shim_mac_popup_place asks again, and closes the browser when that fails too */
 }
#endif
 if(!e || !client)return;
 cef_client_t* source=*client==p->owner?p->client:*client;
 cef_client_t* proxy=shim_lifecycle_client(source?source:p->client,e);
 if(!proxy){
  e->fallback_next=p->fallback;p->fallback=e;
  // Keep the original owning handler as CEF's fallback client. Its final
  // release is also the terminal reservation witness if creation never fires.
  if(*client && *client!=p->owner)(*client)->base.release(&(*client)->base);
  if(*client!=p->owner){p->owner->base.add_ref(&p->owner->base);*client=p->owner;}
  return;
 }
 if(*client)(*client)->base.release(&(*client)->base);
 *client=proxy;
}
static void CEF_CALLBACK before_devtools(cef_life_span_handler_t* self,cef_browser_t* browser,
 cef_window_info_t* wi,cef_client_t** client,cef_browser_settings_t* settings,
 cef_dictionary_value_t** extra,int* default_window) {
 cef_client_t* old_client=client?*client:NULL;
 cef_dictionary_value_t* old_extra=extra?*extra:NULL;
 before_devtools_impl(self,browser,wi,client,settings,extra,default_window);
 release_unchanged_popup_inputs(old_client,client,old_extra,extra);
 browser->base.release(&browser->base);
}

#define FORWARD(name) \
static struct _cef_##name##_handler_t* CEF_CALLBACK get_##name(cef_client_t* self){ \
 life_client_t* p=(life_client_t*)self; \
 return p->backing->get_##name##_handler?p->backing->get_##name##_handler(p->backing):NULL;}
FORWARD(audio) FORWARD(command) FORWARD(context_menu) FORWARD(dialog)
FORWARD(display) FORWARD(download) FORWARD(drag) FORWARD(find) FORWARD(focus)
FORWARD(frame) FORWARD(permission) FORWARD(jsdialog) FORWARD(keyboard)
FORWARD(load) FORWARD(print) FORWARD(render) FORWARD(request)
static cef_life_span_handler_t* CEF_CALLBACK get_life(cef_client_t* self) {
 life_client_t* p=(life_client_t*)self;p->life->api.base.add_ref(&p->life->api.base);return &p->life->api;
}
static int CEF_CALLBACK message(cef_client_t* self,cef_browser_t* browser,cef_frame_t* frame,
 cef_process_id_t source,cef_process_message_t* message) {
 life_client_t* p=(life_client_t*)self;
 if(p->backing->on_process_message_received)
  return p->backing->on_process_message_received(p->backing,browser,frame,source,message);
 if(message)message->base.release(&message->base);
 if(frame)frame->base.release(&frame->base);
 if(browser)browser->base.release(&browser->base);
 return 0;
}
cef_client_t* shim_lifecycle_client(cef_client_t* backing,shim_lifecycle_browser_t* entry) {
 if(!backing || !entry)return NULL;
 life_client_t* p=calloc(1,sizeof(*p));life_handler_t* l=calloc(1,sizeof(*l));
 if(!p || !l){free(p);free(l);return NULL;}
 p->api.base.size=sizeof(cef_client_t);p->refs=1;p->backing=backing;p->life=l;
 backing->base.add_ref(&backing->base);
 p->api.base.add_ref=client_add;p->api.base.release=client_release;p->api.base.has_one_ref=client_one;p->api.base.has_at_least_one_ref=client_any;
 l->api.base.size=sizeof(cef_life_span_handler_t);l->refs=1;l->client=backing;l->owner=&p->api;l->entry=entry;
 backing->base.add_ref(&backing->base);
 l->backing=backing->get_life_span_handler?backing->get_life_span_handler(backing):NULL;
 l->api.base.add_ref=life_add;l->api.base.release=life_release;l->api.base.has_one_ref=life_one;l->api.base.has_at_least_one_ref=life_any;
 l->api.on_after_created=after_created;l->api.on_before_close=before_close;l->api.do_close=do_close;
 l->api.on_before_popup=before_popup;l->api.on_before_popup_aborted=popup_aborted;l->api.on_before_dev_tools_popup=before_devtools;
#define INSTALL(name) p->api.get_##name##_handler=get_##name;
 INSTALL(audio) INSTALL(command) INSTALL(context_menu) INSTALL(dialog)
 INSTALL(display) INSTALL(download) INSTALL(drag) INSTALL(find) INSTALL(focus)
 INSTALL(frame) INSTALL(permission) INSTALL(jsdialog) INSTALL(keyboard)
 INSTALL(load) INSTALL(print) INSTALL(render) INSTALL(request)
 p->api.get_life_span_handler=get_life;p->api.on_process_message_received=message;
 return &p->api;
}
#if defined(__APPLE__)
shim_lifecycle_browser_t* shim_lifecycle_reservation(cef_browser_t* browser) {
 cef_browser_host_t* host=browser->get_host(browser);
 cef_client_t* client=host?host->get_client(host):NULL;
 shim_lifecycle_browser_t* e=client && client->base.release==client_release
  ?handler_entry(((life_client_t*)client)->life,browser->get_identifier(browser)):NULL;
 if(client)client->base.release(&client->base);
 if(host)host->base.release(&host->base);
 return e && !e->created?e:NULL;
}
#endif
cef_client_t* shim_lifecycle_client_for(cef_client_t* backing,int handle,int kind) {
 uint64_t profile=kind==SHIM_CONTEXT_SECURE?shim_lifecycle_secure_generation():0;
 shim_lifecycle_browser_t* e=shim_lifecycle_reserve(handle,kind,profile,0,-1);
 if(!e)return NULL;
 cef_client_t* client=shim_lifecycle_client(backing,e);
 if(!client)shim_lifecycle_envelope_released(e);
 return client;
}
