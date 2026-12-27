#ifndef CEF_SHIM_READ_ORIGINS_H
#define CEF_SHIM_READ_ORIGINS_H

/* Private to shim_read_browser.c: the table of read origins (which native
 * browser and frame a read was sent to) and its bounded scans. UI thread only.
 * Include after shim_internal.h and shim_read_render_private.h, from that one
 * file only; shim_read_invalidate_fetch is declared in shim_fetch_navigation.h. */

#define READ_ORIGIN_SLOTS 64

typedef struct {
  int used;
  int browser_id;
  int operation_len;
  int frame_len;
  ULONGLONG expires_at;
  unsigned short operation[READ_TOKEN_CAP];
  unsigned short frame[READ_FRAME_CAP];
} read_origin_t;

static read_origin_t g_read_origins[READ_ORIGIN_SLOTS];

static void read_origin_reap(void) {
  ULONGLONG now = GetTickCount64();
  int i;
  for (i = 0; i < READ_ORIGIN_SLOTS; i++) {
    if (g_read_origins[i].used && now >= g_read_origins[i].expires_at)
      memset(&g_read_origins[i], 0, sizeof(g_read_origins[i]));
  }
}

static int read_origin_reserve(const unsigned short* operation, int operation_len,
                               int browser_id, const unsigned short* frame,
                               int frame_len) {
  int i;
  read_origin_reap();
  for (i = 0; i < READ_ORIGIN_SLOTS; i++) {
    if (!g_read_origins[i].used) {
      g_read_origins[i].used = 1;
      g_read_origins[i].browser_id = browser_id;
      g_read_origins[i].operation_len = operation_len;
      g_read_origins[i].frame_len = frame_len;
      g_read_origins[i].expires_at = GetTickCount64() + 5000;
      memcpy(g_read_origins[i].operation, operation,
             (size_t)operation_len * sizeof(unsigned short));
      memcpy(g_read_origins[i].frame, frame,
             (size_t)frame_len * sizeof(unsigned short));
      return 1;
    }
  }
  return 0;
}

static void read_origin_drop(const unsigned short* operation, int operation_len) {
  int i;
  for (i = 0; i < READ_ORIGIN_SLOTS; i++) {
    if (g_read_origins[i].used && g_read_origins[i].operation_len == operation_len &&
        memcmp(g_read_origins[i].operation, operation,
               (size_t)operation_len * sizeof(unsigned short)) == 0) {
      memset(&g_read_origins[i], 0, sizeof(g_read_origins[i]));
      return;
    }
  }
}

static int read_origin_match_and_drop(const unsigned short* operation,
                                      int operation_len, int browser_id,
                                      const unsigned short* frame, int frame_len) {
  int i, match = 0;
  read_origin_reap();
  for (i = 0; i < READ_ORIGIN_SLOTS; i++) {
    if (g_read_origins[i].used && g_read_origins[i].operation_len == operation_len &&
        memcmp(g_read_origins[i].operation, operation,
               (size_t)operation_len * sizeof(unsigned short)) == 0) {
      match = g_read_origins[i].browser_id == browser_id &&
              g_read_origins[i].frame_len == frame_len &&
              memcmp(g_read_origins[i].frame, frame,
                     (size_t)frame_len * sizeof(unsigned short)) == 0;
      if (match) memset(&g_read_origins[i], 0, sizeof(g_read_origins[i]));
      return match;
    }
  }
  return 0;
}

/* gormlin_bugs:812: a web_fetch document that is being displaced still has
 * reads in flight, and their results would deliver the document the fetch is
 * moving away from. The navigation record calls this before it lets the
 * replacement proceed, so those origins are gone when the stale results
 * arrive and the existing rejected path answers them. Only the exact native
 * browser's origins are dropped (a bounded scan of the fixed table, no
 * allocation, no slot pointer kept); every other browser's reads are kept as
 * they are. UI thread only, like the rest of this origin table. */
void shim_read_invalidate_fetch(int handle) {
  shim_slot_t* slot = shim_slot_get(handle);
  int browser_id, i;
  if (slot == NULL || slot->retiring) return;
  browser_id = slot->browser_id;
  if (browser_id < 0) return;
  for (i = 0; i < READ_ORIGIN_SLOTS; i++) {
    if (g_read_origins[i].used && g_read_origins[i].browser_id == browser_id)
      memset(&g_read_origins[i], 0, sizeof(g_read_origins[i]));
  }
}

#endif
