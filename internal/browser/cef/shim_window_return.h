#ifndef GORMLIN_SHIM_WINDOW_RETURN_H
#define GORMLIN_SHIM_WINDOW_RETURN_H

/* Where the keyboard goes when the operator leaves the window and comes back,
 * and (Linux) when the application's own controls hold it while the pointer
 * rests over a page. Windows and Linux only: on macOS each page is its own key
 * window and AppKit gives key status back by itself.
 *
 * SHIM_EV_KEYBOARD_RETURN: handle = the page (or the shell), aux = one of the
 * decisions below. No string, no key, no page content. Go: EventKeyboardReturn. */
enum {
  SHIM_EV_KEYBOARD_RETURN = 71,
  SHIM_KEYBOARD_LEFT_PAGE = 1,          /* window deactivated while this page held the keyboard */
  SHIM_KEYBOARD_LEFT_SHELL = 2,         /* window deactivated while the page did not hold it */
  SHIM_KEYBOARD_BACK_TO_PAGE = 3,       /* window activated: give the keyboard back to this page */
  SHIM_KEYBOARD_BACK_TO_SHELL = 4,      /* window activated: no page had it; the shell gets it */
  SHIM_KEYBOARD_PAGE_GONE = 5,          /* window activated: that page is hidden or closed; the shell gets it */
  SHIM_KEYBOARD_BACK_BY_CLICK = 6,      /* window activated by a click: the click decides */
  SHIM_KEYBOARD_PAGE_KEYS_TO_SHELL = 7, /* Linux: keys reach this page only through the pointer; they go to the shell */
  SHIM_KEYBOARD_PAGE_KEYS_TO_PAGE = 8,  /* Linux: this page holds the keyboard again and keeps its keys */
  SHIM_KEYBOARD_PAGE_RELEASED = 9,      /* Linux: the shell asked for the keyboard; this page gave up X focus */
  SHIM_KEYBOARD_PAGE_TOOK = 10,         /* Linux: this page gained focus (a click in it, or the host) and took X focus */
  SHIM_KEYBOARD_PAGE_NOT_TAKEN = 11,    /* Linux: this page gained focus while hidden or while another window held X focus */
  SHIM_KEYBOARD_PAGE_REFUSED = 12,      /* Linux: this page asked for focus while an agent drives it; refused */
  SHIM_KEYBOARD_PAGE_CLICK_RETURNED = 13 /* Linux: an agent's click gave this page X focus; the window before it has it again */
};

#if !defined(__APPLE__)
/* shim_window_return.c, from the window delegate's activation change. */
void shim_window_return_deactivated(void);
/* 1 when a page gets the keyboard back (the host focuses it on its next turn,
 * after Chromium's own activation focus); 0 when the shell takes it as before. */
int shim_window_return_activated(void);
#endif

#if defined(__linux__)
/* Installs the CEF focus handler that reports a page gaining focus. */
void shim_linux_focus_install_client(cef_client_t* client);
/* A page browser gained keyboard focus (shim_linux_focus_handler.c), or the
 * shell took it (shim_linux_shell_takes_keyboard). Linux cannot read which
 * window held X focus once the window is told it is inactive, so it is kept. */
void shim_window_return_note_page(int handle);
void shim_window_return_note_shell(void);
/* The shell asked for the keyboard (shim_focus on the shell): any page holding
 * X focus gives it up to the application window (shim_linux_key_route.c). */
void shim_linux_shell_takes_keyboard(void);
/* A page gained keyboard focus inside Chromium (a click in it, or the host
 * focusing it): it takes X focus from the application window, which X never
 * moves to a child window by itself (shim_linux_key_route.c). */
void shim_linux_page_takes_keyboard(int handle);
/* 1 while a pointer button is held with the pointer inside this page. */
int shim_linux_pointer_pressed_in_page(int handle);
/* 1 when this page's key went to the shell instead (shim_linux_key_route.c).
 * Include after shim_internal.h, which brings the CEF key event type. */
int shim_linux_page_key_to_shell(int handle, const cef_key_event_t* event);
void shim_linux_agent_key(int on); /* around the agent's own key: it is never the person's */
#endif

#endif
