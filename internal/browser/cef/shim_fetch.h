#ifndef CEF_SHIM_FETCH_H
#define CEF_SHIM_FETCH_H

/* Event codes of web_fetch's windowless browsers only (shim_fetch_browser.c);
 * these never reach the tab event stream. */
enum {
  SHIM_EV_FETCH_LOADEND = 30,    /* aux = HTTP status code */
  SHIM_EV_FETCH_LOADERROR = 31,  /* aux = cef_errorcode_t */
  SHIM_EV_FETCH_DOWNLOAD = 32,   /* a download was refused */
  SHIM_EV_FETCH_POPUP = 33,      /* a popup was refused */
  SHIM_EV_FETCH_RENDERGONE = 34, /* aux = cef_termination_status_t */
  SHIM_EV_FETCH_CLOSED = 35      /* browser destroyed; handle invalid */
};

/* slot->context_kind of the windowless browsers (shim_context_kind.h):
 * web_fetch pages (SHIM_CONTEXT_FETCH) never keep pixels, agent (headless)
 * pages (SHIM_CONTEXT_AGENT) keep their latest frame for screenshots. */
#include "shim_context_kind.h"

struct _cef_browser_t;
int shim_fetch_context_isolated(struct _cef_browser_t* browser);

/* Windowless, in-memory-context browser for web_fetch. Returns the
 * handle, or 0 with shim_creation_error() naming the cause. language, when
 * not NULL/0, is the Accept-Language of this browser's private request
 * context (UTF-16, an Accept-Language value such as "ja-JP,ja;q=0.9"). */
int shim_create_fetch_browser(const unsigned short* url, int url_len,
                              const unsigned short* language, int language_len);
void shim_close_fetch_browser(int handle);

/* Same windowless, in-memory-context browser, driven by an agent: it keeps its
 * latest frame and takes native input (shim_agent_browser.c). Closed with
 * shim_close_fetch_browser; events arrive as SHIM_EV_FETCH_*. */
int shim_create_agent_browser(const unsigned short* url, int url_len);
void shim_agent_store_frame(int handle, const void* bgra, int width, int height);
/* Frame readback: returns 0 when no frame has painted. width/height/seq
 * describe the stored frame; copy needs width*height*4 bytes. */
int shim_agent_frame_info(int handle, int* width, int* height, unsigned long long* seq);
int shim_agent_frame_copy(int handle, unsigned char* dst, int capacity);
int shim_agent_invalidate(int handle);
/* Native input at view coordinates (1:1 CSS px). Return 0 when the browser is gone. */
int shim_agent_mouse_move(int handle, int x, int y);
int shim_agent_mouse_click(int handle, int x, int y);
int shim_agent_mouse_wheel(int handle, int x, int y, int dx, int dy);
int shim_agent_key(int handle, int type, int windows_key_code, int modifiers,
                   unsigned short character);

#endif
