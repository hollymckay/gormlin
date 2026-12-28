//go:build windows || darwin || linux

#include "shim_navigation_private.h"
#include "shim_webrtc.h"
#include "shim_attachment_download.h"
#include "shim_secure.h"

void shim_responsive_install(cef_request_handler_t* request); /* shim_responsive.c */
static cef_request_handler_t* g_request = NULL;
static cef_frame_handler_t* g_frame = NULL;

static void advance_document_revision(int handle) {
  shim_slot_t* slot = shim_slot_get(handle);
  if (slot != NULL) ++slot->document_revision;
}

/* CEF hands each request- and frame-handler callback its own reference to
 * browser, frame and request (request_handler / frame_handler cpptoc); each
 * releases them once, on every exit (gormlin_bugs:591). */
static void release_nav_args(cef_browser_t* browser, cef_frame_t* frame,
                             cef_request_t* request) {
  if (request != NULL) request->base.release(&request->base);
  if (frame != NULL) frame->base.release(&frame->base);
  if (browser != NULL) browser->base.release(&browser->base);
}

static int before_browse(cef_browser_t* browser, cef_frame_t* frame,
    cef_request_t* request, int user_gesture, int is_redirect) {
  unsigned short frame_id[NAV_TEXT_CAP], url[NAV_TEXT_CAP];
  int frame_len, url_len, trunc_frame = 0, trunc_url = 0;
  uint64_t request_id = 0;
  int transition = 0, flags = NAV_FLAG_MAIN_FRAME;
  int bid, handle;
  if (is_redirect) shim_main_navigation_started(browser, frame, request, 1);
  if (shim_site_request_refused(browser, frame, request, is_redirect)) return 1;
  if (shim_artifact_navigation_before_browse(browser, frame, request)) return 1;
  if (shim_app_link_kept(browser, frame, request, user_gesture)) return 1;
  if (shim_file_navigation_refused(browser, frame, request)) return 1; /* any frame, any cause */
  if (!frame_is_main(frame) || request == NULL) return 0;
  bid = browser_id(browser);
  handle = shim_table_find_by_browser_id(bid);
  frame_len = frame_copy(frame, frame_id, &trunc_frame);
  url_len = request->get_url != NULL
                ? copy_userfree(request->get_url(request), url, &trunc_url)
                : 0;
  if (!trunc_url && url_len > 0 &&
      shim_try_start_owned_attachment_download(handle, browser, url, url_len))
    return 1; /* Cancel the frame navigation; the shell context remains live. */
  if (handle != 0 && shim_shell_is_bound(handle) &&
      !shim_utf16_has_prefix(url, url_len, SHELL_URL_PREFIX)) {
    goCefNavigationRefused(handle, 1, url, url_len);
    return 1;
  }
  if (handle != 0 && shim_ext_is_control(handle) &&
      !shim_utf16_has_prefix(url, url_len, EXT_URL_PREFIX)) {
    goCefNavigationRefused(handle, 2, url, url_len);
    return 1;
  }
  if (shim_secure_navigation_refused(handle, bid, url, url_len, trunc_url))
    return 1; /* outside the secure tab's reach: Go shows the block page */
  advance_document_revision(handle);
  if (!is_redirect) shim_main_navigation_started(browser, frame, request, 0);
  shim_rtc_navigating(browser, request);
  shim_shell_navigation(handle); /* retire the prior renderer generation */
  shim_page_permission_navigation(bid); /* the next document gets no Allow-once grant */
  if (request->get_identifier != NULL) request_id = request->get_identifier(request);
  if (request->get_transition_type != NULL)
    transition = (int)request->get_transition_type(request);
  if (user_gesture) flags |= NAV_FLAG_USER_GESTURE;
  if (is_redirect) flags |= NAV_FLAG_REDIRECT;
  emit_native(handle, SHIM_NAV_BEFORE_BROWSE, bid, request_id, 0, 0,
              transition, flags, frame_id, frame_len, url, url_len,
              trunc_frame || trunc_url);
  return 0;
}

static int CEF_CALLBACK on_before_browse(cef_request_handler_t* self,
    cef_browser_t* browser, cef_frame_t* frame, cef_request_t* request,
    int user_gesture, int is_redirect) {
  (void)self;
  int cancel = before_browse(browser, frame, request, user_gesture, is_redirect);
  release_nav_args(browser, frame, request);
  return cancel;
}

/* Shift+click: the page opens its link in a small window, as if it had asked for
 * one itself, so the window, its closing and a file in it go one way. */
static void open_link_window(cef_frame_t* frame, const unsigned short* url, int length) {
  static const char before[] = "window.open(\"", after[] = "\",\"_blank\",\"noopener,popup,width=1000,height=720\")";
  unsigned short* script = malloc(sizeof(before) * 2 + sizeof(after) * 2 + (size_t)length * 4);
  int n = 0;
  if (script == NULL) return;
  for (const char* c = before; *c; c++) script[n++] = (unsigned short)*c;
  for (int i = 0; i < length; i++) {
    if (url[i] == '"' || url[i] == '\\') script[n++] = '\\';
    script[n++] = url[i];
  }
  for (const char* c = after; *c; c++) script[n++] = (unsigned short)*c;
  cef_string_t text;
  shim_set_str(&text, script, n);
  frame->execute_java_script(frame, &text, NULL, 0);
  free(script);
}

/* A click on a link with Ctrl, Cmd, Shift or the middle button. Left to itself
 * Chromium opens a window of its own for it, which a file never leaves again
 * (Dec 28 2026). It is a tab behind this one, as the page menu's "Open link in
 * new tab"; Ctrl+Shift puts it in front, and Shift alone asks for a window. */
static int CEF_CALLBACK on_open_urlfrom_tab(cef_request_handler_t* self,
    cef_browser_t* browser, cef_frame_t* frame, const cef_string_t* url,
    cef_window_open_disposition_t disposition, int user_gesture) {
  (void)self;
  int id = browser_id(browser), handle = shim_table_find_by_browser_id(id);
  if (handle == 0) handle = shim_popup_opener_handle(id); /* a link in a small window */
  shim_slot_t* slot = handle ? shim_slot_get(handle) : NULL;
  const unsigned short* text = url ? (const unsigned short*)url->str : NULL;
  int length = text ? (int)url->length : 0;
  int ours = user_gesture && frame && slot && shim_kind_is_page(slot->context_kind) &&
      (disposition == CEF_WOD_NEW_FOREGROUND_TAB || disposition == CEF_WOD_NEW_BACKGROUND_TAB ||
       disposition == CEF_WOD_NEW_WINDOW) &&
      (shim_utf16_has_prefix(text, length, "http://") || shim_utf16_has_prefix(text, length, "https://"));
  if (ours && disposition == CEF_WOD_NEW_WINDOW) open_link_window(frame, text, length);
  else if (ours) shim_emit_event(handle, SHIM_EV_OPEN_LINK_TAB, url, disposition == CEF_WOD_NEW_BACKGROUND_TAB);
  release_nav_args(browser, frame, NULL);
  return ours;
}

static void CEF_CALLBACK on_frame_created(cef_frame_handler_t* self,
                                          cef_browser_t* browser,
                                          cef_frame_t* frame) {
  unsigned short frame_id[NAV_TEXT_CAP];
  int trunc = 0, len, bid, handle;
  (void)self;
  if (!frame_is_main(frame)) goto done;
  bid = browser_id(browser);
  handle = shim_table_find_by_browser_id(bid); /* UI thread only. */
  len = frame_copy(frame, frame_id, &trunc);
  emit_native(handle, SHIM_NAV_FRAME_CREATED, bid, 0, 0, 0, 0,
              NAV_FLAG_MAIN_FRAME, frame_id, len, NULL, 0, trunc);
done:
  release_nav_args(browser, frame, NULL);
}

static void CEF_CALLBACK on_frame_destroyed(cef_frame_handler_t* self,
                                             cef_browser_t* browser,
                                             cef_frame_t* frame) {
  (void)self;
  shim_artifact_navigation_frame_destroyed(browser, frame);
  release_nav_args(browser, frame, NULL);
}

static void CEF_CALLBACK on_document_available_in_main_frame(
    cef_request_handler_t* self, cef_browser_t* browser) {
  cef_frame_t* frame = NULL;
  unsigned short frame_id[NAV_TEXT_CAP], url[NAV_TEXT_CAP];
  int trunc_frame = 0, trunc_url = 0, frame_len = 0, url_len = 0;
  int bid, handle;
  (void)self;
  bid = browser_id(browser);
  handle = shim_table_find_by_browser_id(bid); /* UI thread only. */
  if (browser != NULL && browser->get_main_frame != NULL)
    frame = browser->get_main_frame(browser);
  if (frame != NULL) {
    frame_len = frame_copy(frame, frame_id, &trunc_frame);
    if (frame->get_url != NULL)
      url_len = copy_userfree(frame->get_url(frame), url, &trunc_url);
  }
  emit_native(handle, SHIM_NAV_DOCUMENT_CREATED, bid, 0, 0, 0, 0,
              NAV_FLAG_MAIN_FRAME, frame_id, frame_len, url, url_len,
              trunc_frame || trunc_url);
  if (frame != NULL) frame->base.release(&frame->base); /* get_main_frame's */
  release_nav_args(browser, NULL, NULL);
}

void shim_native_document_commit(int handle, cef_browser_t* browser,
                                 cef_frame_t* frame,
                                 cef_transition_type_t transition_type) {
  unsigned short frame_id[NAV_TEXT_CAP], url[NAV_TEXT_CAP];
  int trunc_frame = 0, trunc_url = 0, frame_len, url_len, bid;
  cef_string_userfree_t current_url = NULL;
  if (!frame_is_main(frame)) return;
  advance_document_revision(handle);
  shim_rtc_committed(browser);
  bid = browser_id(browser);
  frame_len = frame_copy(frame, frame_id, &trunc_frame);
  if (frame->get_url != NULL) current_url = frame->get_url(frame);
  url_len = copy_userfree(current_url, url, &trunc_url);
  emit_native(handle, SHIM_NAV_DOCUMENT_COMMIT, bid, 0, 0, 0,
              (int)transition_type, NAV_FLAG_MAIN_FRAME, frame_id, frame_len,
              url, url_len, trunc_frame || trunc_url);
}

void shim_native_document_error(int handle, cef_browser_t* browser,
                                cef_frame_t* frame, cef_errorcode_t error_code,
                                const cef_string_t* failed_url) {
  unsigned short frame_id[NAV_TEXT_CAP], url[NAV_TEXT_CAP];
  int trunc_frame = 0, trunc_url = 0, frame_len, url_len, bid;
  if (!frame_is_main(frame)) return;
  advance_document_revision(handle);
  bid = browser_id(browser);
  frame_len = frame_copy(frame, frame_id, &trunc_frame);
  url_len = copy_string(failed_url, url, &trunc_url);
  emit_native(handle, SHIM_NAV_DOCUMENT_ERROR, bid, 0, (int)error_code, 0,
              0, NAV_FLAG_MAIN_FRAME, frame_id, frame_len, url, url_len,
              trunc_frame || trunc_url);
}

void shim_native_address_change(int handle, cef_browser_t* browser,
                                cef_frame_t* frame, const cef_string_t* url) {
  unsigned short frame_id[NAV_TEXT_CAP], address[NAV_TEXT_CAP];
  int trunc_frame = 0, trunc_url = 0, frame_len, url_len, bid;
  if (!frame_is_main(frame)) return;
  advance_document_revision(handle);
  /* The one check a page restored from memory or a worker cache reaches. */
  (void)shim_site_refused(browser, url, SHIM_SITE_COMMIT);
  bid = browser_id(browser);
  frame_len = frame_copy(frame, frame_id, &trunc_frame);
  url_len = copy_string(url, address, &trunc_url);
  emit_native(handle, SHIM_NAV_ADDRESS_CHANGE, bid, 0, 0, 0, 0,
              NAV_FLAG_MAIN_FRAME, frame_id, frame_len, address, url_len,
              trunc_frame || trunc_url);
}

static cef_request_handler_t* CEF_CALLBACK get_request_handler(cef_client_t* self) {
  (void)self;
  if (g_request == NULL) return NULL;
  g_request->base.add_ref(&g_request->base);
  return g_request;
}

static cef_frame_handler_t* CEF_CALLBACK get_frame_handler(cef_client_t* self) {
  (void)self;
  if (g_frame == NULL) return NULL;
  g_frame->base.add_ref(&g_frame->base);
  return g_frame;
}

void shim_native_navigation_install(cef_client_t* client) {
  if (g_request == NULL) {
    g_request = (cef_request_handler_t*)shim_rc_new(sizeof(*g_request));
    if (g_request != NULL) {
      g_request->on_before_browse = on_before_browse;
      g_request->on_open_urlfrom_tab = on_open_urlfrom_tab;
      g_request->get_resource_request_handler = shim_nav_resource_request_handler;
      g_request->on_document_available_in_main_frame =
          on_document_available_in_main_frame;
      shim_responsive_install(g_request);
    }
  }
  if (g_frame == NULL) {
    g_frame = (cef_frame_handler_t*)shim_rc_new(sizeof(*g_frame));
    if (g_frame != NULL) {
      g_frame->on_frame_created = on_frame_created;
      g_frame->on_frame_destroyed = on_frame_destroyed;
      g_frame->on_frame_attached = shim_rtc_frame_attached;
    }
  }
  if (client != NULL) {
    client->get_request_handler = get_request_handler;
    client->get_frame_handler = get_frame_handler, shim_read_install_client(client);
  }
}
