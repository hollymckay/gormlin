//go:build windows || darwin || linux

/* Real ref-counting for shim-owned CEF structs, the shared client/display/
 * life-span/load handler callbacks, and the browser-process handler that
 * forwards CEF's pump-scheduling requests to Go. Every callback here forwards
 * events into Go through goCefEvent — CEF host-API callbacks, not CDP.
 *
 * Grown from the trusted-input spike's handlers, whose add_ref/
 * release were process-lifetime no-ops (spike comment: "nothing is freed").
 * That is not acceptable in a long-lived host process: this version gives
 * every cef_base_ref_counted_t a real atomic refcount and frees it at zero.
 */

#include "shim_internal.h"
#include "shim_presentation_trace.h"
#include "shim_download.h"
#include "shim_find.h"
#include "shim_link_referrer.h"
#include "shim_views_private.h"
#include "shim_focus_owner_private.h"
#if defined(__linux__)
#include "shim_linux_private.h"
#include "shim_window_return.h"
#endif
#if defined(__APPLE__)
#include "shim_presentation_mac.h"
#endif

/* shim_render_crash.c (crash handling); shim_client_init is its only caller. */
void shim_render_crash_install(cef_client_t* client);
/* shim_loading.c: the load handler's callbacks. */
void shim_load_install(cef_load_handler_t* load);

/* --- generic atomic ref-counting ---
 * Every CEF struct places cef_base_ref_counted_t as its first member, so a
 * pointer to the outer struct and a pointer to its base member share the
 * same address. shim_rc_new allocates struct_size bytes for the CEF struct
 * plus one trailing LONG used as the atomic refcount, and wires the base's
 * four function pointers to operate on that trailing counter. The counter
 * starts at 1 (the shim's own permanent reference); CEF's own add_ref/
 * release calls — which per the CEF docs may happen on any thread — move it
 * from there using real interlocked ops, and the block is freed the moment
 * it reaches zero. */
/* --- event emission --- */

void shim_emit_event(int handle, int kind, const cef_string_t* s, int aux) {
  if (s != NULL && s->str != NULL && s->length > 0) {
    goCefEvent(handle, kind, (unsigned short*)s->str, (int)s->length, aux);
  } else {
    goCefEvent(handle, kind, NULL, 0, aux);
  }
}

/* --- shared client + handlers (one instance reused across every browser;
 * each callback disambiguates by the cef_browser_t argument CEF passes in,
 * looked up in the handle table by browser id) --- */

static cef_client_t* g_client = NULL;
static cef_display_handler_t* g_display = NULL;
static cef_life_span_handler_t* g_lifespan = NULL;
static cef_load_handler_t* g_load = NULL;
static cef_download_handler_t* g_download = NULL;
static cef_browser_process_handler_t* g_bph = NULL;

/* CEF hands each display-handler callback its own reference to browser and
 * frame (libcef_dll/cpptoc/display_handler_cpptoc.cc wraps them per call);
 * each releases them once, on every exit (gormlin_bugs:591). The life-span
 * callbacks below only borrow theirs: shim_lifecycle_client.c's proxy owns
 * and releases them (CALLBACK_REFS.md). */
static void release_display_args(cef_browser_t* browser, cef_frame_t* frame) {
  if (frame != NULL) frame->base.release(&frame->base);
  if (browser != NULL) browser->base.release(&browser->base);
}

static void CEF_CALLBACK on_fullscreen_mode_change(cef_display_handler_t* self,
                                                   cef_browser_t* browser,
                                                   int fullscreen) {
  (void)self;
  int h = shim_table_find_by_browser_id(browser->get_identifier(browser));
  if (h != 0) shim_emit_event(h, SHIM_EV_FULLSCREEN, NULL, fullscreen);
  release_display_args(browser, NULL);
}

void shim_context_menu_install(cef_client_t* client);
void shim_shell_permission_install(cef_client_t* client);
void shim_jsdialog_install(cef_client_t* client);

static void CEF_CALLBACK on_title_change(cef_display_handler_t* self,
                                         cef_browser_t* browser,
                                         const cef_string_t* title) {
  (void)self;
  int h = shim_table_find_by_browser_id(browser->get_identifier(browser));
  if (h == 0) shim_popup_title(browser, title);
  if (h != 0) {
    /* Only the shell browser owns the CEF Views top-level title. Browser-tab
     * title changes stay attached to their embedded page and never rename the
     * application window. Keep the initial Options.Title for blank titles. */
    if (h == g_shell_handle && g_window != NULL && title != NULL &&
        title->length > 0)
      g_window->set_title(g_window, title);
    shim_emit_event(h, SHIM_EV_TITLE, title, 0);
  }
  release_display_args(browser, NULL);
}

static void CEF_CALLBACK on_address_change(cef_display_handler_t* self,
                                           cef_browser_t* browser,
                                           cef_frame_t* frame,
                                           const cef_string_t* url) {
  int h;
  (void)self;
  if (frame == NULL || !frame->is_main(frame) || shim_download_page_left(browser, url)) goto done;
  h = shim_table_find_by_browser_id(browser->get_identifier(browser));
  if (h == 0) shim_popup_address(browser, url);
  if (h != 0) shim_emit_event(h, SHIM_EV_ADDRESS, url, shim_address_entry_has_post_data(browser));
  if (h != 0) shim_native_address_change(h, browser, frame, url);
done:
  release_display_args(browser, frame);
}

static int console_message(cef_browser_t* browser, const cef_string_t* message,
                           const cef_string_t* source, int line) {
  /* A secure page's console stays in the page: never Go, never cef.log. */
  if (shim_secure_browser(browser)) return 1;
  int h = shim_table_find_by_browser_id(browser->get_identifier(browser));
  if (h == 0) return 0;
  /* aux=line, str="source|message". A fixed 2048-unit
   * STACK buffer would silently truncate every DOM-bridge payload over ~2 KB --
   * observed live as three identical 2029-byte snapshot results that
   * failed JSON decode. The correlation channel allows payloads up to
   * 256 KB (dom.MaxPayloadBytes gates on the Go side), so build the exact
   * size on the heap; goCefEvent only needs it live for this call. */
  size_t sl = (source != NULL) ? source->length : 0;
  size_t ml = (message != NULL) ? message->length : 0;
  unsigned short* buf = (unsigned short*)malloc((sl + 1 + ml) * sizeof(unsigned short));
  if (buf == NULL) return 0;
  size_t n = 0;
  if (sl > 0) {
    memcpy(buf, source->str, sl * sizeof(unsigned short));
    n = sl;
  }
  buf[n++] = (unsigned short)'|';
  if (ml > 0) {
    memcpy(buf + n, message->str, ml * sizeof(unsigned short));
    n += ml;
  }
  goCefEvent(h, SHIM_EV_CONSOLE, buf, (int)n, line);
  free(buf);
  return 0;
}

static int CEF_CALLBACK on_console_message(cef_display_handler_t* self,
                                           cef_browser_t* browser,
                                           cef_log_severity_t level,
                                           const cef_string_t* message,
                                           const cef_string_t* source,
                                           int line) {
  (void)self; (void)level;
  int suppressed = console_message(browser, message, source, line);
  release_display_args(browser, NULL);
  return suppressed;
}

static void CEF_CALLBACK on_after_created(cef_life_span_handler_t* self,
                                          cef_browser_t* browser) {
  (void)self;
  shim_views_after_created(browser);
#if defined(__APPLE__)
  shim_mac_accessibility_apply(browser);
#endif
  if (!shim_popup_after_created(browser) && g_pending_handle != 0 && browser != NULL) {
    shim_slot_t* slot = shim_slot_get(g_pending_handle);
    if (!slot || slot->retiring) return;
    if (slot->browser == NULL) {
      browser->base.add_ref(&browser->base); /* shim's owned ref */
      slot->browser = browser;
      slot->browser_id = browser->get_identifier(browser);
    }
    shim_lifecycle_adopted(browser,g_pending_handle);
    shim_emit_event(g_pending_handle, SHIM_EV_CREATED, NULL,
                    browser->get_identifier(browser));
  }
}

static void CEF_CALLBACK on_before_close(cef_life_span_handler_t* self,
                                         cef_browser_t* browser) {
  (void)self;
  shim_link_forget(browser->get_identifier(browser));
  shim_page_access_browser_closing(browser);
  int h = shim_table_find_by_browser_id(browser->get_identifier(browser));
  shim_lifecycle_browser_t* entry = shim_lifecycle_find_browser(browser);
  int kept = entry != NULL && entry->kept; /* closed for Go already (shim_download_keep.c) */
  if (kept) h = entry->handle;
  if (!kept && shim_lifecycle_phase == SHIM_LIFE_RUNNING)
    shim_download_browser_gone(browser);
  if (h != 0) {
    shim_shell_retire(h, 1);
    if (!kept) shim_presentation_event(SHIM_PRESENTATION_PAGE_CLOSED, h);
    shim_table_free(h);
    if (!kept) shim_emit_event(h, SHIM_EV_BEFORECLOSE, NULL, 0);
#if defined(__linux__)
    shim_linux_content_closed();
#endif
  }
}

/* Returning a ref-counted struct from a CEF callback TRANSFERS one reference to
 * the caller (same C-API ownership rule as parameter passing). Without the
 * add_ref below, every CEF call to one of these getters released a reference
 * the shim never granted, freeing the shared handlers while in use. */
static cef_display_handler_t* CEF_CALLBACK get_display_handler(cef_client_t* self) {
  (void)self;
  g_display->base.add_ref(&g_display->base);
  return g_display;
}
static cef_life_span_handler_t* CEF_CALLBACK
get_life_span_handler(cef_client_t* self) {
  (void)self;
  g_lifespan->base.add_ref(&g_lifespan->base);
  return g_lifespan;
}
static cef_load_handler_t* CEF_CALLBACK get_load_handler(cef_client_t* self) {
  (void)self;
  g_load->base.add_ref(&g_load->base);
  return g_load;
}
static cef_download_handler_t* CEF_CALLBACK
get_download_handler(cef_client_t* self) {
  (void)self;
  g_download->base.add_ref(&g_download->base);
  return g_download;
}
void shim_client_init(void) {
  if (g_client != NULL) return; /* idempotent: one shared client, ever */
  g_client = (cef_client_t*)shim_rc_new(sizeof(cef_client_t));
  g_display = (cef_display_handler_t*)shim_rc_new(sizeof(cef_display_handler_t));
  g_lifespan = (cef_life_span_handler_t*)shim_rc_new(sizeof(cef_life_span_handler_t));
  g_load = (cef_load_handler_t*)shim_rc_new(sizeof(cef_load_handler_t));
  g_download = (cef_download_handler_t*)shim_rc_new(sizeof(cef_download_handler_t));
  shim_keyboard_init();

  g_display->on_title_change = on_title_change;
  g_display->on_address_change = on_address_change;
  g_display->on_console_message = on_console_message;
  g_display->on_fullscreen_mode_change = on_fullscreen_mode_change;
  shim_favicon_install(g_display);
  shim_popup_install(g_lifespan);
  g_lifespan->on_after_created = on_after_created;
  g_lifespan->do_close = shim_on_do_close;
  g_lifespan->on_before_close = on_before_close;
  shim_load_install(g_load);
  g_client->get_display_handler = get_display_handler;
  g_client->get_life_span_handler = get_life_span_handler;
  g_client->get_load_handler = get_load_handler;
  g_client->get_download_handler = get_download_handler;
  shim_download_install(g_download);
  shim_find_install(g_client);
  shim_keyboard_install(g_client);
#if defined(_WIN32)
  shim_focus_owner_install_client(g_client);
#elif defined(__linux__)
  shim_linux_focus_install_client(g_client);
#endif
  shim_views_install_drag_handler(g_client);
  shim_context_menu_install(g_client);
  shim_shell_permission_install(g_client);
  shim_jsdialog_install(g_client);
  shim_ext_dialog_install(g_client);
#if defined(__APPLE__)
  shim_mac_content_focus_install(g_client);
#endif
  shim_native_navigation_install(g_client);
  /* The request handler only exists after the call above. */
  shim_render_crash_install(g_client);
}

cef_client_t* shim_client(void) { return g_client; }
