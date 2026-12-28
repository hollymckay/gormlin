#ifndef GORMLIN_SHIM_MAC_POPUP_WINDOW_H
#define GORMLIN_SHIM_MAC_POPUP_WINDOW_H

#include "shim_internal.h"

int CEF_CALLBACK shim_mac_popup_view_created(
    cef_browser_view_delegate_t* self, cef_browser_view_t* browser_view,
    cef_browser_view_t* popup_view, int is_devtools);
/* The window of its own for a link clicked with Shift; 0 when it was not made. */
int shim_mac_link_window_place(shim_lifecycle_browser_t* entry, cef_browser_view_t* view);
void shim_mac_popup_place(shim_lifecycle_browser_t* entry);
void shim_mac_popup_title(int browser_id, const cef_string_t* title);
void shim_mac_popup_browser_before_close(cef_browser_t* browser);
/* The popup's window was taken off the screen: the page that opened it takes the keyboard. */
void shim_mac_popup_hidden(int browser_id);

#endif
