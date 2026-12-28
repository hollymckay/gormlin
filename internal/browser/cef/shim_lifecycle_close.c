//go:build windows || darwin || linux
#include "shim_internal.h"
#include "shim_webrtc.h"
#include "shim_views_private.h"
#include "shim_home.h"
#include "shim_secure_capture.h"
#include "shim_download.h"
#if defined(_WIN32)
#include "shim_content_close_windows.h"
#endif
extern void goCefLifecycleQuit(unsigned long long epoch);
extern void goCefCookiesWritten(void);
/* A page that never stops loading is asked all the same: Chromium waits 0.5 s for its answer. */
#define STOP_LOADING_MS 2000
static uint64_t native_attempt;

int shim_lifecycle_close(uint64_t key,uint64_t attempt,int cleanup) {
 shim_lifecycle_browser_t* e=shim_lifecycle_find(key);
 if(!e || e->retired)return 0;
 if(!e->created || !e->browser)return -1;
 if(!attempt)attempt=(UINT64_C(1)<<63)|++native_attempt;
 int forced=cleanup==SHIM_LIFECYCLE_CLOSE_SIGN_OUT;
 /* A quit does not wait for a page to be left (shim_download_keep.c), only for the person's answer. */
 if(e->leaving && shim_lifecycle_phase!=SHIM_LIFE_RUNNING && !shim_jsdialog_leave_open(e->browser_id))e->leaving=e->closing=0;
 if(e->closing){
  /* A close already asked is not asked twice: a sign-out's forced retirement
   * answers its pending leave prompt Leave (shim_jsdialog_leave_profile) and
   * CEF finishes it. */
  if(forced)e->forced_close=1;
  /* A close that must not ask (a page hidden for lost capture protection, a
   * window never shown) supersedes an ordinary close still waiting on the
   * page's Leave/Stay: force it now, once. */
  int must_force=cleanup==SHIM_LIFECYCLE_CLOSE_CAPTURE_LOST ||
                 (cleanup==SHIM_LIFECYCLE_CLOSE_NEVER_SHOWN && !e->presented);
  if(must_force && !e->forced && e->browser){
   cef_browser_host_t* host_now=e->browser->get_host(e->browser);
   if(!host_now)return -4; /* nothing was forced: the caller must not wait for it */
   e->forced=1;host_now->close_browser(host_now,1);host_now->base.release(&host_now->base);
  }
  e->join_attempt=attempt;return 1;
 }
 if(!forced && e->declined && e->close_attempt==attempt)return -2;
 if(e->is_shell && !shim_lifecycle_shell_permitted)return -3;
 if(!cleanup && shim_download_keep(e,attempt))return 1;
 cef_browser_t* browser=e->browser;browser->base.add_ref(&browser->base);
 /* A windowless browser is asked to close only once. Chromium forgets that question when the page's next document
  * arrives before the page has answered, and CEF ignores every later close: the browser would stay for good. So a
  * page that is loading, which includes a next document on its way, stops first. */
 if(shim_kind_is_hidden(e->kind) && browser->is_loading(browser)){
  uint64_t now=GetTickCount64();
  if(!e->stop_asked)e->stop_asked=now;
  if(now-e->stop_asked<STOP_LOADING_MS){
   browser->stop_load(browser);browser->base.release(&browser->base);return SHIM_LIFECYCLE_CLOSE_LATER;
  }
 }
 cef_browser_host_t* host=browser->get_host(browser);
 if(!host){browser->base.release(&browser->base);return -4;}
 e->close_attempt=attempt;e->join_attempt=attempt;e->closing=1;e->declined=0;if(forced)e->forced_close=1;
 int rc=1;
 if(e->is_shell){
  if(g_window)g_window->close(g_window);else host->close_browser(host,0);
 }else if(e->handle>0 && shim_kind_is_page(e->kind) && cleanup!=1){
  /* Forced too: the page's own close path tears its window down, and its
   * leave prompt never reaches the person (shim_profile_forces_leave). */
  rc=shim_close_ask(e->handle);
 }else{
  /* Creation failure is not proof that an ordinary native window was never
   * visible. Only explicitly windowless internal families bypass beforeunload. */
  int force=forced || shim_kind_is_hidden(e->kind);
  /* A window that was never shown has no page the operator saw, so nothing
   * to ask about leaving: SHIM_LIFECYCLE_CLOSE_NEVER_SHOWN skips beforeunload. */
  if(cleanup==SHIM_LIFECYCLE_CLOSE_NEVER_SHOWN && !e->presented)force=1;
  if(cleanup==SHIM_LIFECYCLE_CLOSE_CAPTURE_LOST)force=1;
  e->forced=force;
  host->close_browser(host,force);
 }
 if(rc<=0 && !e->retired && !e->declined){e->closing=0;e->forced=0;}
 host->base.release(&host->base);browser->base.release(&browser->base);
 return rc>0?1:-4;
}
/* Static, so its references are not counted: the process ends after this one use. */
static void CEF_CALLBACK written_add(cef_base_ref_counted_t* b){(void)b;}
static int CEF_CALLBACK written_no(cef_base_ref_counted_t* b){(void)b;return 0;}
static int CEF_CALLBACK written_yes(cef_base_ref_counted_t* b){(void)b;return 1;}
static void CEF_CALLBACK written_done(cef_completion_callback_t* c){(void)c;goCefCookiesWritten();}
static cef_completion_callback_t cookies_written={{sizeof(cef_completion_callback_t),written_add,written_no,written_no,written_yes},written_done};
/* The engine is not shut down: write the cookies, which it otherwise keeps for up to 30 s, and take the window away.
 * 1: goCefCookiesWritten follows once they are on disk, as long as the engine's work still runs. */
int shim_lifecycle_give_up(void) {
 cef_request_context_t* context=shim_context_for_kind(SHIM_CONTEXT_CONTENT);
 cef_cookie_manager_t* cookies=context?context->get_cookie_manager(context,NULL):NULL;
 int asked=cookies && cookies->flush_store(cookies,&cookies_written);
 if(cookies)cookies->base.release(&cookies->base);
 if(g_window && !g_window->is_closed(g_window))g_window->hide(g_window);
 return asked;
}
int shim_lifecycle_shell_can_close(void) {
#if defined(_WIN32)
 /* While the pages close, their own notices reach this window too: only the person's close is a press. */
 if(shim_lifecycle_phase!=SHIM_LIFE_RUNNING && !shim_lifecycle_shell_permitted && !shim_content_close_by_operator())return 0;
#endif
 if(!shim_lifecycle_shell_permitted){goCefLifecycleQuit(shim_lifecycle_epoch);return 0;}
 for(shim_lifecycle_browser_t* e=shim_lifecycle_browsers;e;e=e->next)
  if(!e->retired && !e->is_shell)return 0;
 if(shim_lifecycle_window_count(1))return 0;
 cef_browser_t* browser=shim_table_get(g_shell_handle);
 if(!browser)return 1;
 cef_browser_host_t* host=browser->get_host(browser);
 int ready=host && host->try_close_browser(host);
 if(host)host->base.release(&host->base);return ready;
}
void shim_lifecycle_poll_windows(void) {
#if defined(_WIN32) || defined(__linux__)
 shim_devtools_poll();
#endif
#if defined(_WIN32)
 extern void shim_popup_frame_retry_destroy_pending(void);
 extern void shim_page_close_retry_destroy_pending(void);
 shim_popup_frame_retry_destroy_pending();
 shim_page_close_retry_destroy_pending();
#elif defined(__linux__)
 extern void shim_linux_lifecycle_windows_poll(void);
 shim_linux_lifecycle_windows_poll();
 shim_popup_frames_poll();
#endif
}
int shim_lifecycle_drain(uint64_t attempt) {
 shim_lifecycle_poll_windows();
 int error=0;
 for(shim_lifecycle_browser_t* e=shim_lifecycle_browsers;e;e=e->next){
  if(e->kind!=SHIM_CONTEXT_NATIVE_CHROME)shim_lifecycle_bind_browser_window(e);
  if(e->retired || !e->created || (e->declined && (e->close_attempt==attempt || e->join_attempt==attempt)))continue;
  if(e->is_shell && !shim_lifecycle_shell_permitted)continue;
  int rc=shim_lifecycle_close(e->token,attempt,0);if(rc<0)error=rc;
 }
 if(shim_lifecycle_shell_permitted && g_window && !g_shell_handle)g_window->close(g_window);
 shim_lifecycle_snapshot_t snapshot;shim_lifecycle_snapshot(&snapshot);
 if(!snapshot.non_shell){extern void shim_page_permission_shutdown(void);shim_page_permission_shutdown();}
 return error;
}

int shim_shutdown_checked(uint64_t epoch,uint64_t attempt) {
 shim_lifecycle_snapshot_t state;shim_lifecycle_snapshot(&state);
 if(state.epoch!=epoch || state.attempt!=attempt)return -1;
 if(state.phase==SHIM_LIFE_RETIRED)return 1;
 // Application claims require an owner-thread Release before native entry.
 // CEF callback/context refs have their separate NativeTransferred contract.
 if(shim_profile_application_leases())return -6;
 if(!shim_lifecycle_shutdown_enter(epoch,attempt))return 0;
 if(!shim_home_unregister_checked())return -5;
 shim_contexts_stop();
#if defined(_WIN32) || defined(__linux__)
 shim_devtools_stop();
#endif
#if defined(_WIN32)
 extern void shim_browser_watch_flush(void);
 shim_browser_watch_flush(); // closed browsers' last references go before cef_shutdown
#endif
 (void)shim_download_release_callbacks(0); // stored download-item callbacks go before cef_shutdown
 // The irreversible native call is adjacent to this last UI-thread census.
 // Context-handler refs legitimately held by CEF transfer through the call.
 shim_lifecycle_snapshot(&state);
 if(state.live || state.pending || state.windows || state.callbacks || shim_profile_application_leases())return -2;
 if(state.initialized){
  if(!p_cef_shutdown)return -3;
  if(!shim_lifecycle_native_call_enter())return -4;
  p_cef_shutdown();
  shim_rtc_shared_remove();
 }
#if defined(_WIN32)
 shim_secure_transients_stop();
 extern void shim_content_close_sink_release(void);
 shim_content_close_sink_release();
#endif
 shim_lifecycle_shutdown_returned();return 1;
}
void shim_shutdown(void) {
 (void)shim_shutdown_checked(shim_lifecycle_epoch,shim_lifecycle_attempt);
}
