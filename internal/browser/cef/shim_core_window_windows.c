//go:build windows

#include "shim_internal.h"
#include "shim_secure_capture.h"
#include "shim_hidden_capture.h"

void shim_page_stack_visibility(int handle, HWND hwnd, int show);
void shim_page_stack_reconcile(void);

int shim_set_bounds(int handle, int x, int y, int w, int h,
                    unsigned int* win32_error) {
  if (win32_error != NULL) *win32_error = 0;
  if (shim_hidden_capture_end(handle) == SHIM_HIDDEN_CAPTURE_RETURN_FAILED) return 0;
  if (shim_views_is_handle(handle))
    return shim_views_set_bounds(handle, x, y, w, h);
  cef_browser_t* br = shim_table_get(handle);
  if (br == NULL) return 0;
  cef_browser_host_t* host = br->get_host(br);
  if (host == NULL) return 0;
  cef_window_handle_t hwnd = host->get_window_handle(host);
  int applied = 0;
  if (hwnd != NULL && IsWindow((HWND)hwnd)) {
    /* HWND_TOP raises only within the shell's child z-order. It is not
     * HWND_TOPMOST and SWP_NOACTIVATE preserves operator focus. The shell's
     * browser sibling can otherwise remain above this native surface after
     * its own controller resize, leaving content painted but unreachable. */
    SetLastError(0);
    applied = SetWindowPos((HWND)hwnd, HWND_TOP, x, y, w, h, SWP_NOACTIVATE) != 0;
    if (!applied && win32_error != NULL) *win32_error = GetLastError();
    if (applied) shim_owner_refresh(handle);
  }
  host->base.release(&host->base);
  return applied;
}

void shim_show(int handle, int show) {
  if (show && !shim_page_profile_show_allowed(handle)) show = 0;
  /* A secure tab is shown only once the top-level window is excluded from
   * screen capture and read back as excluded; otherwise it stays hidden and
   * Go shows the operator why (shim_secure_capture_windows.c). What Go asked
   * for is kept, so a restore or raise can show it once the gate passes. */
  if (shim_secure_capture_handle(handle)) {
    shim_slot_t* slot = shim_slot_get(handle);
    if (slot != NULL) slot->capture_wanted_shown = show != 0;
    if (show && !shim_secure_capture_top_level_gate(handle)) show = 0;
  }
  shim_show_native(handle, show);
}

/* Shows or hides handle's content, no gate: the gate's own callers only. */
void shim_show_native(int handle, int show) {
  if (shim_views_is_handle(handle)) {
    shim_views_show(handle, show);
    return;
  }
  cef_browser_t* br = shim_table_get(handle);
  if (br == NULL) return;
  cef_browser_host_t* host = br->get_host(br);
  if (host == NULL) return;
  cef_window_handle_t hwnd = host->get_window_handle(host);
  if (hwnd != NULL && shim_hidden_capture_end(handle) != SHIM_HIDDEN_CAPTURE_RETURN_FAILED) {
    ShowWindow((HWND)hwnd, show ? SW_SHOW : SW_HIDE);
    shim_page_stack_visibility(handle, (HWND)hwnd, show);
    shim_page_stack_reconcile();
  }
  shim_owner_refresh(handle);
  host->base.release(&host->base);
}

unsigned long long shim_get_hwnd(int handle) {
  /* See shim.h. Same acquire/release pattern as
   * shim_set_bounds directly above. */
  cef_browser_t* br = shim_table_get(handle);
  if (br == NULL) return 0;
  cef_browser_host_t* host = br->get_host(br);
  if (host == NULL) return 0;
  cef_window_handle_t hwnd = host->get_window_handle(host);
  host->base.release(&host->base);
  return (unsigned long long)(ULONG_PTR)hwnd; /* ULONG_PTR: from windows.h, no <stdint.h> dependency */
}

/* shim_close lives in shim_content_close_windows.c beside the shell detach. */
