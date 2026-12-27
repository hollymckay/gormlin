//go:build windows

#include "shim_internal.h"
#include "shim_owner_private.h"
#include "shim_hidden_capture.h"

static const wchar_t* owner_class = L"GormlinNativeAgentCursor";
/* The overlay is an owned top-level window now, so it no longer moves with the
 * Gormlin window by itself: this timer re-places it when the browser under it
 * moved, resized, minimized or was hidden. It only exists while an agent drives. */
#define OWNER_FOLLOW_TIMER 1
#define OWNER_FOLLOW_MS 50

static void owner_follow(owner_window_t* s);
static const char* owner_error_stage = "none";
static unsigned int owner_error_code = 0;

const char* shim_owner_error_stage(void) { return owner_error_stage; }
unsigned int shim_owner_error_code(void) { return owner_error_code; }
int shim_owner_fail(const char* stage) {
  owner_error_code = GetLastError();
  owner_error_stage = stage;
  return 0;
}
static void clear_error(void) {
  owner_error_stage = "none";
  owner_error_code = 0;
  SetLastError(0);
}
owner_window_t* shim_owner_slot(int handle) {
  shim_slot_t* slot = shim_slot_get(handle);
  return slot ? (owner_window_t*)slot->owner_state : NULL;
}

int shim_owner_reserve(int handle) {
  shim_slot_t* slot = shim_slot_get(handle);
  if (!slot || slot->owner_state) return 0;
  owner_window_t* state = (owner_window_t*)calloc(1, sizeof(*state));
  if (!state) {
    SetLastError(ERROR_NOT_ENOUGH_MEMORY);
    return shim_owner_fail("browser_owner_state_allocation");
  }
  slot->owner_state = state;
  return 1;
}

static LRESULT CALLBACK owner_proc(HWND hwnd, UINT msg, WPARAM wp, LPARAM lp) {
  owner_window_t* s = (owner_window_t*)GetWindowLongPtrW(hwnd,GWLP_USERDATA);
  if (msg == WM_NCCREATE) {
    s = (owner_window_t*)((CREATESTRUCTW*)lp)->lpCreateParams;
    SetWindowLongPtrW(hwnd,GWLP_USERDATA,(LONG_PTR)s);
  }
  if (msg == WM_NCHITTEST) return HTTRANSPARENT;
  if (msg == WM_MOUSEACTIVATE) return MA_NOACTIVATE;
  if (msg == WM_ERASEBKGND) return 1;
  if (msg == WM_PAINT && s != NULL) {
    shim_owner_paint(hwnd,s);
    return 0;
  }
  if (msg == WM_TIMER && wp == OWNER_FOLLOW_TIMER && s != NULL) {
    owner_follow(s);
    return 0;
  }
  return DefWindowProcW(hwnd,msg,wp,lp);
}

static int create_overlay(owner_window_t* s) {
  WNDCLASSW wc;
  memset(&wc,0,sizeof(wc));
  wc.lpfnWndProc = owner_proc;
  wc.hInstance = GetModuleHandleW(NULL);
  wc.lpszClassName = owner_class;
  SetLastError(0);
  if (!RegisterClassW(&wc) && GetLastError() != ERROR_CLASS_ALREADY_EXISTS)
    return shim_owner_fail("cursor_register_class");
  SetLastError(0);
  /* An owned, layered top-level window, not a child. The Gormlin window is a
   * Chrome top-level with WS_EX_NOREDIRECTIONBITMAP (exstyle 0x00200100 read
   * live 2026-11-29): a GDI-painted CHILD of it has no surface, so its paint
   * clip was always NULLREGION (cef.input_owner.presentation paint_clip_type=1)
   * and the cursor showed solid black (gormlin_bugs:423). A layered top-level
   * has its own surface; LWA_ALPHA 255 keeps ordinary WM_PAINT drawing. The
   * shape is still the window region; WS_EX_TRANSPARENT (with WS_EX_LAYERED)
   * passes every click through to what is under it, across threads. Owned by
   * the Gormlin window, it stays directly above it in z-order and minimizes
   * with it; WS_EX_TOOLWINDOW keeps it out of the taskbar and Alt+Tab. */
  HWND root = GetAncestor(s->browser,GA_ROOT);
  s->overlay = CreateWindowExW(WS_EX_LAYERED | WS_EX_TRANSPARENT | WS_EX_NOACTIVATE | WS_EX_TOOLWINDOW,
      owner_class,L"Agent browser cursor",WS_POPUP,0,0,1,1,
      root,NULL,wc.hInstance,s);
  if (s->overlay == NULL) return shim_owner_fail("cursor_create_window");
  SetLastError(0);
  if (!SetLayeredWindowAttributes(s->overlay,0,255,LWA_ALPHA)) {
    shim_owner_fail("cursor_layered_attributes");
    DestroyWindow(s->overlay); s->overlay = NULL;
    return 0;
  }
  SetLastError(0);
  if (!SetTimer(s->overlay,OWNER_FOLLOW_TIMER,OWNER_FOLLOW_MS,NULL)) {
    shim_owner_fail("cursor_follow_timer");
    DestroyWindow(s->overlay); s->overlay = NULL;
    return 0;
  }
  s->placed_shown = 0;
  return 1;
}

/* Where the overlay belongs now: the browser's client area in screen
 * coordinates, or nowhere (shown=0) while the browser or its window is hidden
 * or minimized. */
static int owner_wanted(owner_window_t* s, RECT* where, int* shown) {
  RECT r;
  POINT p;
  HWND root = GetAncestor(s->browser,GA_ROOT);
  *shown = 0;
  SetRectEmpty(where);
  if (!IsWindowVisible(s->browser) || shim_hidden_capture_active(s->handle) || (root != NULL && IsIconic(root))) return 1;
  if (!GetClientRect(s->browser,&r)) return shim_owner_fail("cursor_read_bounds");
  if (r.right <= 0 || r.bottom <= 0) return 1;
  p.x = p.y = 0;
  if (!ClientToScreen(s->browser,&p)) return shim_owner_fail("cursor_map_bounds");
  SetRect(where,p.x,p.y,p.x+r.right,p.y+r.bottom);
  *shown = 1;
  return 1;
}

static void owner_follow(owner_window_t* s) {
  RECT where;
  int shown;
  if (!s->active || !IsWindow(s->browser) || !IsWindow(s->overlay)) return;
  if (!owner_wanted(s,&where,&shown)) return;
  if (shown == s->placed_shown && (!shown || EqualRect(&where,&s->placed))) return;
  (void)shim_owner_refresh(s->handle);
}

int shim_owner_refresh(int handle) {
  shim_slot_t* slot = shim_slot_get(handle);
  owner_window_t* s = shim_owner_slot(handle);
  RECT r, where;
  int shown;
  if (!slot || slot->retiring) return 0;
  if (s == NULL || !s->active) return 1;
  SetLastError(0);
  if (!IsWindow(s->browser) || !IsWindow(s->overlay)) return shim_owner_fail("cursor_window_missing");
  if (s->occlusion_count < 0 || (s->occlusion_count > 0 && !s->occlusions))
    return shim_owner_fail("cursor_occlusion_state_invalid");
  if (!owner_wanted(s,&where,&shown)) return 0;
  if (!shown) {
    ShowWindow(s->overlay,SW_HIDE);
    s->placed_shown = 0;
    return 1;
  }
  SetRect(&r,0,0,where.right-where.left,where.bottom-where.top);
  if (!shim_owner_shape(s,r.right,r.bottom)) return 0;
  HRGN region = CreatePolygonRgn(s->arrow,7,WINDING);
  HRGN badge = CreateRectRgn(s->badge.left,s->badge.top,
                             s->badge.right,s->badge.bottom);
  HRGN clip = CreateRectRgn(0,0,r.right,r.bottom);
  if (region == NULL || badge == NULL || clip == NULL ||
      CombineRgn(region,region,badge,RGN_OR) == ERROR ||
      CombineRgn(region,region,clip,RGN_AND) == ERROR) {
    if (region != NULL) DeleteObject(region);
    if (badge != NULL) DeleteObject(badge);
    if (clip != NULL) DeleteObject(clip);
    return shim_owner_fail("cursor_region_base_build");
  }
  DeleteObject(badge); DeleteObject(clip);
  for (int i = 0; i < s->occlusion_count; ++i) {
      int left = s->occlusions[i].x;
      int top = s->occlusions[i].y;
      long long right_value = (long long)left + s->occlusions[i].width;
      long long bottom_value = (long long)top + s->occlusions[i].height;
      int right = right_value > 2147483647LL ? 2147483647 : (right_value < -2147483647LL ? -2147483647 : (int)right_value);
      int bottom = bottom_value > 2147483647LL ? 2147483647 : (bottom_value < -2147483647LL ? -2147483647 : (int)bottom_value);
      if (right <= left || bottom <= top) continue;
      int radius = s->occlusions[i].radius;
      int max_radius = (s->occlusions[i].width < s->occlusions[i].height ? s->occlusions[i].width : s->occlusions[i].height) / 2;
      if (radius < 0) radius = 0;
      if (radius > max_radius) radius = max_radius;
      int round_right = right == 2147483647 ? right : right + 1;
      int round_bottom = bottom == 2147483647 ? bottom : bottom + 1;
      HRGN cut = radius > 0
          ? CreateRoundRectRgn(left, top, round_right, round_bottom, radius * 2, radius * 2)
          : CreateRectRgn(left, top, right, bottom);
      if (cut == NULL || CombineRgn(region,region,cut,RGN_DIFF) == ERROR) {
        if (cut != NULL) DeleteObject(cut);
        DeleteObject(region);
        return shim_owner_fail("cursor_occlusion_build");
      }
      DeleteObject(cut);
  }
  if (!SetWindowRgn(s->overlay,region,TRUE)) {
    DeleteObject(region);
    return shim_owner_fail("cursor_occlusion_apply");
  }
  /* Directly above the Gormlin window in z-order: below whatever is above it
   * (another app's window covering Gormlin keeps covering the cursor too). */
  HWND root = GetAncestor(s->browser,GA_ROOT);
  HWND above = root != NULL ? GetWindow(root,GW_HWNDPREV) : NULL;
  UINT flags = SWP_NOACTIVATE | SWP_SHOWWINDOW;
  HWND after = HWND_TOP;
  if (above == s->overlay) flags |= SWP_NOZORDER;
  else if (above != NULL && !(GetWindowLongPtrW(above,GWL_EXSTYLE) & WS_EX_TOPMOST)) after = above;
  /* else HWND_TOP: Gormlin is the highest ordinary window, and inserting after
   * a topmost window (the taskbar) would make the cursor topmost too. */
  SetLastError(0);
  if (!SetWindowPos(s->overlay,after,where.left,where.top,r.right,r.bottom,flags))
    return shim_owner_fail("cursor_set_bounds");
  s->placed = where;
  s->placed_shown = 1;
  InvalidateRect(s->overlay,NULL,FALSE);
  return 1;
}

void shim_owner_occlusion(int handle, const shim_occlusion_rect_t* rects, int count) {
  if (!shim_owner_occlusion_prepare(handle, rects, count)) return;
  shim_owner_occlusion_commit(handle);
  owner_window_t* s = shim_owner_slot(handle);
  if (s && s->active) (void)shim_owner_refresh(handle);
}

int shim_owner_occlusion_prepare(int handle, const shim_occlusion_rect_t* rects, int count) {
  shim_slot_t* slot = shim_slot_get(handle);
  owner_window_t* s = shim_owner_slot(handle);
  if (!slot || slot->retiring || !s || count < 0 || (count > 0 && !rects) ||
      (size_t)count > SIZE_MAX / sizeof(*rects) || s->pending_occlusion_update) {
    SetLastError(ERROR_INVALID_PARAMETER);
    return shim_owner_fail("cursor_occlusion_input");
  }
  shim_occlusion_rect_t* copy = NULL;
  if (count > 0) {
    copy = (shim_occlusion_rect_t*)malloc((size_t)count * sizeof(*rects));
    if (!copy) {
      SetLastError(ERROR_NOT_ENOUGH_MEMORY);
      return shim_owner_fail("cursor_occlusion_allocation");
    }
    memcpy(copy, rects, (size_t)count * sizeof(*rects));
  }
  s->pending_occlusions = copy;
  s->pending_occlusion_count = count;
  s->pending_occlusion_update = 1;
  return 1;
}

void shim_owner_occlusion_commit(int handle) {
  shim_slot_t* slot = shim_slot_get(handle);
  owner_window_t* s = shim_owner_slot(handle);
  if (!slot || slot->retiring || !s || !s->pending_occlusion_update) return;
  shim_occlusion_rect_t* previous = s->occlusions;
  s->occlusions = s->pending_occlusions;
  s->occlusion_count = s->pending_occlusion_count;
  s->pending_occlusions = NULL;
  s->pending_occlusion_count = 0;
  s->pending_occlusion_update = 0;
  free(previous);
}

void shim_owner_occlusion_cancel(int handle) {
  shim_slot_t* slot = shim_slot_get(handle);
  owner_window_t* s = shim_owner_slot(handle);
  if (!slot || slot->retiring || !s || !s->pending_occlusion_update) return;
  free(s->pending_occlusions);
  s->pending_occlusions = NULL;
  s->pending_occlusion_count = 0;
  s->pending_occlusion_update = 0;
}

void shim_owner_target(int handle, int x, int y) {
  shim_slot_t* slot = shim_slot_get(handle);
  owner_window_t* s = shim_owner_slot(handle);
  if (!slot || slot->retiring || s == NULL || !s->active) return;
  s->x = x;
  s->y = y;
  shim_owner_refresh(handle);
  UpdateWindow(s->overlay);
}

void shim_owner_forget(int handle) {
  owner_window_t* s = shim_owner_slot(handle);
  if (s == NULL) return;
  HWND overlay = s->overlay;
  s->overlay = NULL;
  s->active = 0;
  if (IsWindow(overlay)) DestroyWindow(overlay);
  free(s->label);
  free(s->occlusions);
  free(s->pending_occlusions);
  memset(s,0,sizeof(*s));
}

int shim_input_ready(int handle) {
  clear_error();
  shim_slot_t* slot = shim_slot_get(handle);
  if (!slot || slot->retiring) return shim_owner_fail("browser_slot_unavailable");
  owner_window_t* s = shim_owner_slot(handle);
  HWND browser = (HWND)(ULONG_PTR)shim_get_hwnd(handle);
  if (s == NULL || !IsWindow(browser)) return shim_owner_fail("browser_window_missing");
  if (!s->active) return 1;
  if (IsWindowEnabled(browser)) return shim_owner_fail("physical_gate_lost");
  /* Agent input is routed to CEF directly. The decorative cursor may fail
   * independently and must not decide whether the physical gate is valid. */
  return 1;
}

int shim_set_input_owner(int handle, const unsigned short* label, int len) {
  clear_error();
  shim_slot_t* slot = shim_slot_get(handle);
  if (!slot || slot->retiring) { shim_owner_fail("browser_slot_unavailable"); return 1; }
  owner_window_t* s = shim_owner_slot(handle);
  HWND browser = (HWND)(ULONG_PTR)shim_get_hwnd(handle);
  if (s == NULL || !IsWindow(browser) || len < 0 || (len > 0 && !label)) {
    shim_owner_fail("invalid_owner_target"); return 1;
  }
  if (len == 0) {
    SetLastError(0);
    EnableWindow(browser,TRUE);
    if (!IsWindowEnabled(browser)) { shim_owner_fail("physical_input_restore"); return 2; }
    shim_owner_forget(handle);
    return 0;
  }
  if ((size_t)len > SIZE_MAX / sizeof(wchar_t) - 1) {
    SetLastError(ERROR_ARITHMETIC_OVERFLOW);
    shim_owner_fail("cursor_label_size_overflow"); return 3;
  }
  wchar_t* copy = (wchar_t*)malloc(((size_t)len + 1) * sizeof(wchar_t));
  if (!copy) {
    SetLastError(ERROR_NOT_ENOUGH_MEMORY);
    shim_owner_fail("cursor_label_allocation"); return 3;
  }
  memcpy(copy,label,(size_t)len*sizeof(wchar_t));
  copy[len] = 0;
  int was_active = s->active;
  HWND previous_browser = s->browser;
  s->browser = browser;
  s->handle = handle;
  if (!IsWindow(s->overlay) && !create_overlay(s)) {
    free(copy); s->browser = previous_browser; return 3;
  }
  s->layout_ready = 0;
  SetLastError(0);
  EnableWindow(browser,FALSE);
  int gated = !IsWindowEnabled(browser);
  if (!gated) {
    shim_owner_fail("physical_input_gate");
    if (!was_active && IsWindow(s->overlay)) { DestroyWindow(s->overlay); s->overlay = NULL; }
    s->browser = previous_browser;
    free(copy);
    return 4;
  }
  wchar_t* previous_label = s->label;
  s->label = copy; s->label_len = (size_t)len; s->active = 1;
  free(previous_label);
  /* Cursor presentation is best-effort decoration. The verified Win32 input
   * gate above remains authoritative when overlay paint/shape refresh fails. */
  (void)shim_owner_refresh(handle);
  UpdateWindow(s->overlay);
  return 0;
}
