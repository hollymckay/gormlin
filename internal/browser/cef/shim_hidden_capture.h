#ifndef CEF_SHIM_HIDDEN_CAPTURE_H
#define CEF_SHIM_HIDDEN_CAPTURE_H

/* Lends a page that is not on screen to one screenshot (renderer_capture_hidden.go).
 * The page is shown where nobody sees it, so Chromium draws it and the capture
 * worker can read its pixels, and is then put back exactly as it was. UI thread.
 *
 * Windows: under a cloaked window of its own (shim_hidden_capture_windows.c).
 * Linux: mapped where a hidden page already waits, left of the shell's edge
 * (shim_hidden_capture_linux.c). macOS: its own window, ordered in outside
 * every display (shim_hidden_capture_darwin.m).
 *
 * A Secure page is refused before any window call: the main window keeps it out
 * of screen captures, and no other window it could be shown in does. */
enum {
  SHIM_HIDDEN_CAPTURE_STARTED = 1,
  SHIM_HIDDEN_CAPTURE_NOT_HIDDEN = 2, /* on screen: the ordinary capture reads it */
  SHIM_HIDDEN_CAPTURE_SECURE = 3,
  SHIM_HIDDEN_CAPTURE_UNAVAILABLE = 4,
  SHIM_HIDDEN_CAPTURE_BUSY = 5,
  SHIM_HIDDEN_CAPTURE_LEAVING = 6 /* just taken off screen: ask again */
};

typedef struct {
  unsigned long long page, stage; /* native windows; stage 0 where there is none */
  int width, height;
  unsigned int native_error;
  const char* step; /* the call that failed */
} shim_hidden_capture_t;

/* probe: only answers whether the page would be lent, and touches nothing. */
enum { SHIM_HIDDEN_CAPTURE_LEND = 0, SHIM_HIDDEN_CAPTURE_PROBE = 1, SHIM_HIDDEN_CAPTURE_LEND_LEAVING = 2 };
int shim_hidden_capture_begin(int handle, int probe, shim_hidden_capture_t* out);
/* Puts handle's page back when it is lent. Every native call that places, shows,
 * hides or closes a page makes this call first, so what the shell asks for is
 * applied to the page where it belongs; so do quitting and coming back to the
 * window. Handle 0 means whichever page is lent.
 * A picture counts only when its own capture gets RETURNED here: then the page
 * was lent from its first to its last pixel. */
enum {
  SHIM_HIDDEN_CAPTURE_ALREADY_BACK = 0,
  SHIM_HIDDEN_CAPTURE_RETURNED = 1,
  SHIM_HIDDEN_CAPTURE_RETURN_FAILED = 2 /* reported by goCefHiddenCaptureStuck */
};
int shim_hidden_capture_end(int handle);
int shim_hidden_capture_active(int handle);

/* A page could not be put back. It stays hidden; while it is lent, the next end or
 * the next capture tries again. */
extern void goCefHiddenCaptureStuck(int handle, char* step, unsigned int native_error);

#endif
