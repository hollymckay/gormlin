//go:build windows || darwin || linux

#include "shim_internal.h"
#include "shim_slot_state.h"
#include "shim_fetch.h"

/* Headless agent browsing on the windowless browsers of shim_fetch_browser.c
 * (slot->context_kind == SHIM_CONTEXT_AGENT). There is no view, window or
 * owner overlay for these, so input goes straight to the CEF host and the page
 * pixels come from the last on_paint frame. Every function runs on the CEF UI
 * thread (the same thread that paints), so the frame needs no lock. */

static shim_slot_t* agent_slot(int handle) {
  shim_slot_t* slot = shim_slot_get(handle);
  if (slot == NULL || slot->retiring || slot->context_kind != SHIM_CONTEXT_AGENT) return NULL;
  return slot;
}

/* Returns an add-ref'd host (release with host->base.release), or NULL. */
static cef_browser_host_t* agent_host(int handle) {
  cef_browser_t* br;
  if (agent_slot(handle) == NULL) return NULL;
  br = shim_table_get(handle);
  return br == NULL ? NULL : br->get_host(br);
}

/* SHIM_AGENT_FRAME_MAX_BYTES bounds one packed BGRA frame (4096x2048 or
 * 2048x4096) and fits a C int, so every byte count below is a valid int. */
#define SHIM_AGENT_FRAME_MAX_BYTES (32 * 1024 * 1024)

/* shim_agent_frame_store results; agent_browser.go's AgentFrameStored and sibling constants mirror these values. */
#define SHIM_AGENT_FRAME_STORED 1
#define SHIM_AGENT_FRAME_GONE 0
#define SHIM_AGENT_FRAME_INVALID (-1)
#define SHIM_AGENT_FRAME_OVER_CAP (-2)
#define SHIM_AGENT_FRAME_NO_MEMORY (-3)

int shim_agent_frame_max_bytes(void) { return SHIM_AGENT_FRAME_MAX_BYTES; }

/* frame_bytes returns 4*width*height when both are positive and the product
 * is within the cap, else 0; the division form cannot overflow. */
static int frame_bytes(int width, int height) {
  if (width <= 0 || height <= 0 || width > SHIM_AGENT_FRAME_MAX_BYTES / 4 / height) return 0;
  return width * height * 4;
}

int shim_agent_frame_target_live(int handle) { return agent_slot(handle) != NULL; }

/* Stores a borrowed paint as the slot's own packed BGRA copy; every refusal
 * happens before any free, allocation or copy, so the previous frame stays. */
int shim_agent_frame_store(int handle, const void* bgra, int width, int height) {
  shim_slot_t* slot = agent_slot(handle);
  int need;
  if (slot == NULL) return SHIM_AGENT_FRAME_GONE;
  if (bgra == NULL || width <= 0 || height <= 0) return SHIM_AGENT_FRAME_INVALID;
  need = frame_bytes(width, height);
  if (need == 0) return SHIM_AGENT_FRAME_OVER_CAP;
  if (slot->agent_frame == NULL || slot->agent_frame_w != width || slot->agent_frame_h != height) {
    free(slot->agent_frame);
    slot->agent_frame = (unsigned char*)malloc((size_t)need);
    slot->agent_frame_w = slot->agent_frame_h = 0;
    if (slot->agent_frame == NULL) return SHIM_AGENT_FRAME_NO_MEMORY;
  }
  memcpy(slot->agent_frame, bgra, (size_t)need);
  slot->agent_frame_w = width;
  slot->agent_frame_h = height;
  slot->agent_frame_seq++;
  return SHIM_AGENT_FRAME_STORED;
}

void shim_agent_store_frame(int handle, const void* bgra, int width, int height) {
  (void)shim_agent_frame_store(handle, bgra, width, height);
}

int shim_agent_frame_info(int handle, int* width, int* height, unsigned long long* seq) {
  shim_slot_t* slot = agent_slot(handle);
  if (slot == NULL || slot->agent_frame == NULL || slot->agent_frame_w == 0) return 0;
  if (width == NULL || height == NULL || seq == NULL) return 0;
  *width = slot->agent_frame_w;
  *height = slot->agent_frame_h;
  *seq = slot->agent_frame_seq;
  return 1;
}

/* Copies the stored frame only into a non-null destination whose capacity
 * holds it; a null, negative or short destination is refused unwritten. */
int shim_agent_frame_copy(int handle, unsigned char* dst, int capacity) {
  shim_slot_t* slot = agent_slot(handle);
  int need;
  if (slot == NULL || slot->agent_frame == NULL || slot->agent_frame_w == 0) return 0;
  need = frame_bytes(slot->agent_frame_w, slot->agent_frame_h);
  if (need == 0 || dst == NULL || capacity < need) return 0;
  memcpy(dst, slot->agent_frame, (size_t)need);
  return 1;
}

/* An agent table record with no CEF browser: the offline frame bench drives
 * the store, info and copy above on it, and retires it as close does. */
int shim_agent_bench_open(void) {
  int handle = shim_table_alloc();
  if (handle > 0) shim_slot_get(handle)->context_kind = SHIM_CONTEXT_AGENT;
  return handle;
}

void shim_agent_bench_retire(int handle) { shim_table_free(handle); }

int shim_agent_invalidate(int handle) {
  cef_browser_host_t* h = agent_host(handle);
  if (h == NULL) return 0;
  h->invalidate(h, PET_VIEW);
  h->base.release(&h->base);
  return 1;
}

int shim_agent_mouse_move(int handle, int x, int y) {
  cef_browser_host_t* h = agent_host(handle);
  cef_mouse_event_t m;
  if (h == NULL) return 0;
  memset(&m, 0, sizeof(m));
  m.x = x;
  m.y = y;
  h->send_mouse_move_event(h, &m, 0);
  h->base.release(&h->base);
  return 1;
}

/* Focus, then a left press and release at (x, y): the page's click and the
 * focus its next key events need. */
int shim_agent_mouse_click(int handle, int x, int y) {
  cef_browser_host_t* h = agent_host(handle);
  cef_mouse_event_t m;
  if (h == NULL) return 0;
  memset(&m, 0, sizeof(m));
  m.x = x;
  m.y = y;
  h->set_focus(h, 1);
  h->send_mouse_click_event(h, &m, MBT_LEFT, 0, 1);
  h->send_mouse_click_event(h, &m, MBT_LEFT, 1, 1);
  h->base.release(&h->base);
  return 1;
}

int shim_agent_mouse_wheel(int handle, int x, int y, int dx, int dy) {
  cef_browser_host_t* h = agent_host(handle);
  cef_mouse_event_t m;
  if (h == NULL) return 0;
  memset(&m, 0, sizeof(m));
  m.x = x;
  m.y = y;
  h->send_mouse_wheel_event(h, &m, dx, dy);
  h->base.release(&h->base);
  return 1;
}

int shim_agent_key(int handle, int type, int windows_key_code, int modifiers,
                   unsigned short character) {
  cef_browser_host_t* h = agent_host(handle);
  cef_key_event_t e;
  if (h == NULL) return 0;
  memset(&e, 0, sizeof(e));
  e.size = sizeof(e);
  e.type = (cef_key_event_type_t)type;
  e.windows_key_code = windows_key_code;
  e.modifiers = (uint32_t)modifiers;
  e.character = character;
  e.unmodified_character = character;
  h->send_key_event(h, &e);
  h->base.release(&h->base);
  return 1;
}
