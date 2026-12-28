#ifndef CEF_SHIM_SLOT_STATE_H
#define CEF_SHIM_SLOT_STATE_H

#define SHIM_SHELL_MENU_MAX_ITEMS 16
#define SHIM_SHELL_MENU_LABEL_UNITS 64

/* Browser lifetimes are UI-thread-owned stable allocations. Positive handles
 * are opaque signed-int32 identities, never array indices and never reused.
 * Lookup returns live records during ordered retirement; shim_table_get
 * excludes retiring records. Never retain a slot pointer across a callback
 * that can retire that lifetime. Iterate by handle and re-lookup each record. */
typedef struct shim_slot_t {
  int handle, browser_id, context_kind, retiring;
  int kept; /* no tab lookups; the native close still uses its exact handle */
  int close_detached; /* Windows: page window moved under the close sink */
  int capture_wanted_shown; /* Windows: Go asked to show this Secure tab; the capture gate may hold it hidden */
  int shell_menu_surface_valid, shell_menu_surface_token, shell_menu_surface_count;
  int shell_menu_open_token, shell_menu_open_count;
  unsigned long long shell_menu_received_tick;
  unsigned short shell_menu_labels[SHIM_SHELL_MENU_MAX_ITEMS][SHIM_SHELL_MENU_LABEL_UNITS + 1];
  unsigned short shell_menu_open_labels[SHIM_SHELL_MENU_MAX_ITEMS][SHIM_SHELL_MENU_LABEL_UNITS + 1];
  cef_browser_t* browser; /* owned ref, released by shim_table_free */
  cef_browser_view_t* view;
  struct _cef_overlay_controller_t* overlay;
  cef_registration_t* ax_registration;
  unsigned long long document_revision; /* main frame navigation fence */
  int file_frames_seen; /* a frame here has shown a file: URL */
  int find_search;      /* the search the find bar asked for last (shim_find.c) */
  int popup_opener;     /* tab handle whose page opened this tab, else 0 */
  struct shim_page_canvas_state* page_canvas;
  void* owner_state;       /* platform-native owner state */
  struct shim_mac_content_t* mac_content;
  int zoom_observed;
  double zoom_observed_level;
  unsigned long long zoom_epoch;
  /* Headless agent browsers only (context_kind 4): the last painted frame. */
  unsigned char* agent_frame;
  int agent_frame_w, agent_frame_h;
  unsigned long long agent_frame_seq;
  /* web_fetch browsers only (context_kind 3): the self-replacing page record,
   * lazily allocated by shim_fetch_navigation.c, freed at retirement. */
  struct shim_fetch_navigation* fetch_navigation;
  struct shim_slot_t* next; /* table-private; use handle iteration */
} shim_slot_t;

shim_slot_t* shim_slot_get(int handle);
int shim_native_next(int after_handle); /* native teardown includes kept browsers */
int shim_table_next(int after_handle); /* smallest live handle greater than after */
const char* shim_creation_error(void);
void shim_creation_begin(void);
int shim_creation_fail(const char* cause); /* stores literal cause, returns 0 */
/* Set only around synchronous browser creation so on_after_created can
 * associate that callback with the requested handle. */
extern int g_pending_handle;
int shim_table_alloc(void); /* unique handle, or 0 with exact creation cause */
void shim_table_free(int handle);
void shim_ax_retire(int handle);
cef_browser_t* shim_table_get(int handle); /* NULL for invalid/closed handle */
int shim_table_find_by_browser_id(int browser_id); /* handle, or 0 */

#endif
