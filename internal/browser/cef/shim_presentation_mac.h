#ifndef GORMLIN_SHIM_PRESENTATION_MAC_H
#define GORMLIN_SHIM_PRESENTATION_MAC_H

#include "shim_internal.h"
#include "shim_presentation_api.h"

/* Darwin content presentation, CEF 156 Chrome style (c3-machost).
 * Every entry runs on CEF UI == AppKit main thread. No Go pointer is retained.
 * Each page (tab, control browser, tab popup) is a frameless CEF Views
 * top-level window of Chrome runtime style holding exactly one Chrome
 * BrowserView. It is a non-opaque child NSWindow of the shell NSWindow,
 * ordered in only while its tab is selected (shim_mac_page_window_*.m).
 * Registry incarnation + browser_id identifies one lifetime; deferred work
 * rechecks both. window/container/page are borrowed AppKit identities owned
 * by CEF's Views window: container and page are that window's contentView
 * and are cleared in on_window_destroyed.
 * The record survives until on_before_close. Close is cefclient's order:
 * window->close(), can_close -> try_close_browser, on_before_close,
 * on_window_closing, on_window_destroyed (views/window refs released there).
 * Never remove_child_view a Chrome BrowserView (it crashes libcef).
 * x/y/w/h and holes use shell/view DIP, top-left origin. Parent is unflipped
 * (the child window frame is the stage rect in screen coordinates).
 * Holes are a content-view layer mask on a non-opaque window: covered parts
 * are neither drawn nor hit. Hole overlap is UNION, not even-odd XOR.
 * Presentation failure does not refuse agent input; retry uses current state.
 */
typedef struct shim_mac_content_t {
  uint64_t incarnation, geometry_revision;
  int handle, browser_id, closing, attached;
  void *container, *page, *cursor;
  void* window;            /* NSWindow of the page window (borrowed) */
  void* pw;                /* shim_mac_page_window_t of this record */
  long window_id;          /* [NSWindow windowNumber], 0 until bound */
  int x, y, width, height, visible, owner_active, target_x, target_y;
  double zoom, backing_scale;
  shim_occlusion_rect_t* holes;
  int hole_count;
  unsigned short* label;
  int label_len;
  unsigned long paint_count;
  int presentation_ok, retry_scheduled, geometry_pending;
  int ever_shown; /* window ordered in at least once (input preflight) */
  int capture_withheld; /* secure page kept out: capture exclusion not read back */
  const char* failure;
} shim_mac_content_t;

/* Presentation failure notes reach Go diagnostics (module "browser") as WARN
 * receipts instead of NSLog. The prototype matches cgo's generated export
 * exactly (non-const char*); cause is a static string and is only read. */
enum {
  SHIM_MAC_NOTE_CURSOR_LABEL = 1,      /* owner label copy allocation failed */
  SHIM_MAC_NOTE_CURSOR_TARGET = 2,     /* cursor not presentable on input target */
  SHIM_MAC_NOTE_CURSOR_REFRESH = 3,    /* cursor not presentable on refresh */
  SHIM_MAC_NOTE_PRESENTATION_FAILED = 4,
  SHIM_MAC_NOTE_PRESENTATION_RECOVERED = 5
};
extern void goCefMacContentNote(int kind, int handle, int browser_id,
                                unsigned long long revision, char* cause);

shim_mac_content_t* shim_mac_content_get(int handle);
shim_mac_content_t* shim_mac_content_reserve(int handle);
void shim_mac_content_forget(int handle);
int shim_mac_content_create(int x, int y, int w, int h,
    const unsigned short* url, int len, int kind); /* content or secure */
int shim_mac_content_set_bounds(int handle, int x, int y, int w, int h);
int shim_mac_content_set_holes(int handle, const shim_occlusion_rect_t*, int);
int shim_mac_content_apply(int handle, int x, int y, int w, int h,
    const shim_occlusion_rect_t*, int count, double zoom, int visible);
int shim_mac_content_refresh(shim_mac_content_t* record);
void shim_mac_content_retry(shim_mac_content_t* record);
void shim_mac_content_before_close(int handle);
int shim_mac_content_visible(void);
int shim_mac_content_focused(void);
int shim_mac_content_set_owner(int handle, const unsigned short*, int);
int shim_mac_content_input_ready(int handle);
void shim_mac_agent_click_begin(void);
void shim_mac_agent_click_end(void);
void shim_mac_content_target(int handle, int x, int y);
void shim_mac_content_focus_install(cef_client_t* client);
void shim_mac_command_install(cef_client_t* client);
void shim_mac_content_input_install(void);
void shim_mac_content_input_remove(void);
void shim_mac_accessibility_enable(const char* source);
void shim_mac_accessibility_apply(cef_browser_t* browser);
double shim_mac_shell_zoom(void);
uint64_t shim_mac_shell_epoch(void);
void shim_mac_request_stage_rect(void);

/* Helper ownership: regions modifies only container.layer.mask and
 * backing_scale; no page/view relocation. Returns 0 with record->failure
 * naming its real cause; retry belongs to surface owner. hit takes top-left
 * local DIP and uses the SAME hole list. Cursor painter owns only its child
 * view, uses label/target/zoom, increments paint_count on actual draw, and
 * never changes owner_active/input eligibility. hide/remove is idempotent.
 * Helpers check main-thread record identity before touching AppKit. */
int shim_mac_regions_apply(shim_mac_content_t* record);
int shim_mac_regions_contains(shim_mac_content_t* record, double x, double y);
int shim_mac_cursor_present(shim_mac_content_t* record);
void shim_mac_cursor_remove(shim_mac_content_t* record);

/* Page windows (shim_mac_page_*_darwin.m). */
int shim_mac_page_window_sync(shim_mac_content_t* record); /* frame + mask */
void shim_mac_page_window_order(shim_mac_content_t* record, int want);
void shim_mac_page_window_request_close(int handle, const char* source);
void shim_mac_page_window_browser_gone(int handle);
int shim_mac_page_live_handles(int* out, int cap);
int shim_mac_page_windows_live(void);
int shim_mac_page_window_is_key(void);
void shim_mac_page_window_make_key(int handle);
void shim_mac_shell_reclaim_key(void);
void shim_mac_shell_take_key(const char* why);
void shim_mac_shell_key_install(void);
/* A tab popup's BrowserView, adopted by shim_popup_tab_adopt, gets a page
 * window. Returns 1 when the window now owns the view. */
int shim_mac_page_window_for_popup(int handle, cef_browser_view_t* popup_view);

#endif
