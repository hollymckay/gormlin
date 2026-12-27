#ifndef CEF_SHIM_CONTENT_CLOSE_WINDOWS_H
#define CEF_SHIM_CONTENT_CLOSE_WINDOWS_H

/* A closing Chrome-style page browser posts WM_CLOSE to its root window, which
 * for a tab is the shell (shim_content_close_windows.c keeps it off the shell). */

#include <windows.h>

/* 1 close issued, 0 unknown handle, -1 refused: the page window could not be
 * moved off the shell first (*win32_error set when non-NULL). */
int shim_close_checked(int handle, unsigned int* win32_error);

/* Shell subclass hooks: operator brackets an SC_CLOSE; absorb_shell is 1 when
 * a bare WM_CLOSE consumed a page teardown's expectation. */
void shim_content_close_operator(int entering);
int shim_content_close_by_operator(void);
int shim_content_close_absorb_shell(HWND shell);

/* 1 when message is the teardown fence (handled); the shell forwards it. */
int shim_content_close_fence(UINT message, WPARAM wparam);

/* A windowed page browser's slot is being freed (its BeforeClose). */
void shim_content_close_teardown(int handle);

/* A page that agreed to close left the shell other than at the shell's own
 * WM_CLOSE: a close notice already queued at the shell for it is absorbed. */
void shim_content_close_left_shell(int handle);

/* Destroys the hidden detach window after CEF has shut down. */
void shim_content_close_sink_release(void);

/* The hidden window a closing page is moved under (NULL when it cannot be
 * made), and that move for one page window: 1 moved or gone, 0 refused. */
HWND shim_content_close_sink(void);
int shim_content_close_detach(int handle, HWND hwnd, unsigned int* win32_error);

/* shim_page_close_windows.c: a page tab the person closes is asked first.
 * ready finishes the close of a page tab CEF says is ready to be closed when
 * the shell gets WM_CLOSE (its handle; 0: none is); message runs the work it
 * posts to the sink; quit_can_close holds the shell's close while page tabs
 * live; retiring is a page tab's slot retiring (before its teardown). */
int shim_page_close_ready(void);
int shim_page_close_message(HWND sink, UINT message, WPARAM wparam, LPARAM lparam);
int shim_quit_can_close(void);
void shim_quit_authorize(void);
void shim_page_close_retiring(int handle);

#endif
