//go:build windows

#include "shim_internal.h"
#include "shim_owner_private.h"
#include "shim_presentation_trace.h"
#include "shim_hidden_capture.h"

static unsigned long long hwnd_value(HWND hwnd) {
  return (unsigned long long)(ULONG_PTR)hwnd;
}

int shim_window_readback(int handle, shim_window_readback_t* out) {
  if (out == NULL) return 0;
  memset(out, 0, sizeof(*out));
  cef_browser_t* browser = shim_table_get(handle);
  if (browser == NULL) return 0;
  cef_browser_host_t* host = browser->get_host(browser);
  if (host == NULL) return 0;
  HWND hwnd = (HWND)host->get_window_handle(host);
  host->base.release(&host->base);
  if (hwnd == NULL || !IsWindow(hwnd)) return 0;

  RECT rect;
  if (!GetWindowRect(hwnd, &rect)) return 0;
  out->hwnd = hwnd_value(hwnd);
  out->parent = hwnd_value(GetParent(hwnd));
  out->prev = hwnd_value(GetWindow(hwnd, GW_HWNDPREV));
  out->next = hwnd_value(GetWindow(hwnd, GW_HWNDNEXT));
  out->x = rect.left;
  out->y = rect.top;
  out->width = rect.right - rect.left;
  out->height = rect.bottom - rect.top;
  out->visible = IsWindowVisible(hwnd) != 0 && !shim_hidden_capture_active(handle);
  HRGN current = CreateRectRgn(0, 0, 1, 1);
  out->region_type = current == NULL ? ERROR : GetWindowRgn(hwnd, current);
  if (current != NULL) DeleteObject(current);

  POINT center = {(rect.left + rect.right) / 2, (rect.top + rect.bottom) / 2};
  HWND hit = WindowFromPoint(center);
  out->hit0 = hwnd_value(hit);
  out->hit1 = hwnd_value(hit == NULL ? NULL : GetParent(hit));
  out->hit2 = hwnd_value(hit == NULL ? NULL : GetParent(GetParent(hit)));
  out->hit3 = hwnd_value(hit == NULL ? NULL : GetParent(GetParent(GetParent(hit))));
  return 1;
}

int shim_set_window_occlusions(int handle, const shim_occlusion_rect_t* rects,
                               int count) {
  if (count < 0 || (count > 0 && rects == NULL) ||
      shim_hidden_capture_end(handle) == SHIM_HIDDEN_CAPTURE_RETURN_FAILED) return 0;
  cef_browser_t* browser = shim_table_get(handle);
  if (browser == NULL) return 0;
  cef_browser_host_t* host = browser->get_host(browser);
  if (host == NULL) return 0;
  HWND hwnd = (HWND)host->get_window_handle(host);
  if (hwnd == NULL || !IsWindow(hwnd)) {
    host->base.release(&host->base);
    return 0;
  }
  if (!shim_owner_occlusion_prepare(handle, rects, count)) {
    host->base.release(&host->base);
    return 0;
  }
  if (count == 0) {
    SetLastError(0);
    int ok = SetWindowRgn(hwnd, NULL, TRUE);
    if (!ok) shim_report_presentation_failure(handle, "SetWindowRgn(clear)", hwnd);
    if (ok) {
      shim_owner_occlusion_commit(handle);
      (void)shim_owner_refresh(handle);
    } else shim_owner_occlusion_cancel(handle);
    host->base.release(&host->base);
    return ok != 0;
  }
  RECT client;
  int have_client = GetClientRect(hwnd, &client);
  if (!have_client) shim_report_presentation_failure(handle, "GetClientRect(occlusions)", hwnd);
  if (!have_client || client.right <= 0 || client.bottom <= 0) {
    shim_owner_occlusion_cancel(handle);
    host->base.release(&host->base);
    return 0;
  }
  SetLastError(0);
  HRGN visible = CreateRectRgn(0, 0, client.right, client.bottom);
  if (visible == NULL) {
    shim_report_presentation_failure(handle, "CreateRectRgn(visible)", hwnd);
    shim_owner_occlusion_cancel(handle);
    host->base.release(&host->base);
    return 0;
  }
  for (int i = 0; i < count; ++i) {
    int left = rects[i].x;
    int top = rects[i].y;
    long long right_value = (long long)left + rects[i].width;
    long long bottom_value = (long long)top + rects[i].height;
    int right = right_value > 2147483647LL ? 2147483647 : (right_value < -2147483647LL ? -2147483647 : (int)right_value);
    int bottom = bottom_value > 2147483647LL ? 2147483647 : (bottom_value < -2147483647LL ? -2147483647 : (int)bottom_value);
    if (right <= left || bottom <= top) continue;
    int radius = rects[i].radius;
    if (radius < 0) radius = 0;
    int max_radius = (rects[i].width < rects[i].height ? rects[i].width : rects[i].height) / 2;
    if (radius > max_radius) radius = max_radius;
    int round_right = right == 2147483647 ? right : right + 1;
    int round_bottom = bottom == 2147483647 ? bottom : bottom + 1;
    SetLastError(0);
    HRGN cut = radius > 0
        ? CreateRoundRectRgn(left, top, round_right, round_bottom, radius * 2, radius * 2)
        : CreateRectRgn(left, top, right, bottom);
    if (cut == NULL)
      shim_report_presentation_failure(handle, radius > 0 ? "CreateRoundRectRgn" : "CreateRectRgn(occlusion)", hwnd);
    SetLastError(0);
    int combined = cut && CombineRgn(visible, visible, cut, RGN_DIFF) != ERROR;
    if (cut && !combined) shim_report_presentation_failure(handle, "CombineRgn(RGN_DIFF)", hwnd);
    if (!combined) {
      if (cut && !DeleteObject(cut)) shim_report_presentation_failure(handle, "DeleteObject(occlusion region)", hwnd);
      if (!DeleteObject(visible)) shim_report_presentation_failure(handle, "DeleteObject(visible region)", hwnd);
      shim_owner_occlusion_cancel(handle);
      host->base.release(&host->base);
      return 0;
    }
    if (!DeleteObject(cut)) shim_report_presentation_failure(handle, "DeleteObject(occlusion region)", hwnd);
  }
  SetLastError(0);
  if (!SetWindowRgn(hwnd, visible, TRUE)) {
    shim_report_presentation_failure(handle, "SetWindowRgn(occlusions)", hwnd);
    if (!DeleteObject(visible)) shim_report_presentation_failure(handle, "DeleteObject(visible region)", hwnd);
    shim_owner_occlusion_cancel(handle);
    host->base.release(&host->base);
    return 0;
  }
  /* SetWindowRgn transfers visible's ownership on success. */
  shim_owner_occlusion_commit(handle);
  (void)shim_owner_refresh(handle);
  host->base.release(&host->base);
  return 1;
}
