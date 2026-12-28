#ifndef GORMLIN_SHIM_LIFECYCLE_H
#define GORMLIN_SHIM_LIFECYCLE_H
#include <stdint.h>

typedef struct {
 uint64_t epoch, attempt;
 unsigned int pending, live, windows, callbacks, non_shell;
 unsigned int visible; /* of non_shell: all but the hidden browsers (shim_kind_is_hidden) */
 int waiting_browser_id, waiting_handle, waiting_kind, waiting_closing;
 int initialized, native_called, phase, shell_permitted, declined;
} shim_lifecycle_snapshot_t;

enum { SHIM_LIFE_RUNNING=0, SHIM_LIFE_CLOSING=1,
       SHIM_LIFE_NATIVE_STARTED=2, SHIM_LIFE_RETIRED=3 };
enum { SHIM_WINDOW_SHELL=1, SHIM_WINDOW_PAGE=2, SHIM_WINDOW_POPUP=3, SHIM_WINDOW_DEVTOOLS=4 };

void shim_lifecycle_initialize(uint64_t epoch);
void shim_lifecycle_initialized(void);
void shim_lifecycle_snapshot(shim_lifecycle_snapshot_t* out);
int shim_lifecycle_begin(uint64_t epoch, uint64_t attempt);
int shim_lifecycle_permit_shell(uint64_t epoch, uint64_t attempt);
int shim_lifecycle_reopen(uint64_t epoch, uint64_t attempt);
int shim_lifecycle_can_shutdown(uint64_t epoch, uint64_t attempt);
int shim_lifecycle_shutdown_enter(uint64_t epoch, uint64_t attempt);
int shim_lifecycle_native_call_enter(void);
void shim_lifecycle_shutdown_returned(void);
int shim_lifecycle_admits_creation(void);
int shim_lifecycle_shell_can_close(void);
uint64_t shim_lifecycle_window_reserve(int kind);
void shim_lifecycle_window_bind(uint64_t token, uintptr_t native_handle);
void shim_lifecycle_window_profile(uint64_t token,uint64_t generation);
unsigned int shim_lifecycle_profile_windows(uint64_t generation);
void shim_lifecycle_window_retire(uint64_t token);
void shim_lifecycle_window_retire_handle(uintptr_t native_handle);
void shim_lifecycle_window_destroy_failed(uint64_t token);
int shim_lifecycle_window_state(uint64_t token,uintptr_t expected_handle);
unsigned int shim_lifecycle_window_count(int exclude_shell);
/* The one native show gate (shim_lifecycle_window.c): 0 for a window of a
 * profile a sign-out has hidden. Every native show of a profile's window asks
 * it first; the window is then left hidden (and a popup closed). */
void shim_profile_fence(uint64_t generation); /* any thread, no CEF calls */
int shim_profile_show_allowed(uint64_t generation);
int shim_lifecycle_window_show_allowed(uint64_t token);
/* A sign-out's hide of one secure profile's windows (shim_lifecycle_window.c). */
unsigned int shim_profile_hide(uint64_t generation,unsigned int* unconfirmed);
/* Platform: takes one native window off screen; 1 once it is confirmed off screen. */
int shim_window_native_hide(uintptr_t native_handle);
/* The same for the window of this reservation; 0 when it has none yet. */
int shim_lifecycle_window_hide(uint64_t token);
#if defined(_WIN32)
void shim_secure_transients_hide(uint64_t generation, unsigned int* confirmed, unsigned int* unconfirmed);
/* What a native window is: unknown, the shell, or a page, popup or DevTools
 * window, whose Secure profile is *profile (0: an ordinary page's). */
enum { SHIM_NATIVE_OWNER_NONE=0, SHIM_NATIVE_OWNER_SHELL=1, SHIM_NATIVE_OWNER_PAGE=2 };
int shim_lifecycle_native_window_owner(uintptr_t handle,uint64_t* profile);
/* The profile of a Secure window that match accepts, 0 when none. */
uint64_t shim_lifecycle_window_profile_where(int (*match)(uintptr_t handle,uintptr_t arg),uintptr_t arg);
#endif
uint64_t shim_lifecycle_browser_key(int handle);
uint64_t shim_lifecycle_creation_key(int handle);
void shim_lifecycle_capture_creation_begin(void);
uint64_t shim_lifecycle_capture_creation_end(int* handle);
void shim_lifecycle_collect(void);
/* internal_cleanup: 0 asks a page tab (its beforeunload may decline); 1 closes
 * an internal browser; SHIM_LIFECYCLE_CLOSE_NEVER_SHOWN forces the close of a
 * window never shown; SHIM_LIFECYCLE_CLOSE_CAPTURE_LOST forces it for one
 * whose page was hidden; SHIM_LIFECYCLE_CLOSE_SIGN_OUT is a sign-out's forced
 * close (shim_profile_retire forced): no page may decline. */
#define SHIM_LIFECYCLE_CLOSE_NEVER_SHOWN 2
/* A Secure window that lost capture protection: its page is already hidden,
 * so no leave-page prompt can be shown; forced. */
#define SHIM_LIFECYCLE_CLOSE_CAPTURE_LOST 3
#define SHIM_LIFECYCLE_CLOSE_SIGN_OUT 4
int shim_lifecycle_close(uint64_t key, uint64_t attempt, int internal_cleanup);
#define SHIM_LIFECYCLE_CLOSE_LATER 2 /* nothing was asked yet, the page is still loading: call again */
int shim_lifecycle_give_up(void);
int shim_lifecycle_drain(uint64_t attempt);
int shim_shutdown_checked(uint64_t epoch,uint64_t attempt);
uint64_t shim_profile_acquire(uint64_t epoch,uint64_t generation,int prepare);
uint64_t shim_profile_for_browser(uint64_t key);
void shim_profile_release(uint64_t epoch,uint64_t generation);
int shim_profile_generation_ready(uint64_t epoch,uint64_t generation);
/* forced: a sign-out retires the profile and no page may keep it. Its pages'
 * leave prompts are answered Leave natively (shim_jsdialog) and a declined close
 * is closed again. Once forced, a profile stays forced. */
int shim_profile_retire(uint64_t epoch,uint64_t generation,uint64_t attempt,int forced);
/* A browser of a profile a forced retirement owns: its leave prompt is answered Leave. */
struct _cef_browser_t;
int shim_profile_forces_leave(struct _cef_browser_t* browser);
int shim_profile_state(uint64_t epoch,uint64_t generation);
int shim_create_secure_profile(uint64_t epoch,uint64_t generation,void* parent,
 int x,int y,int width,int height,const unsigned short* url,int length);
int shim_profile_cookie_open(uint64_t epoch,uint64_t generation,uint64_t operation);
int shim_profile_cookie_allowed(uint64_t epoch,uint64_t generation,int importing);
int shim_profile_cookie_retain(uint64_t operation);
void shim_profile_cookie_release(uint64_t operation);

#endif
