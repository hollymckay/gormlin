//go:build windows || darwin || linux

/* Save image as... asks for the operating system's Save As dialog; every
 * other download saves straight to the download folder. The menu command
 * (shim_context_menu_start_download) marks the browser and the image URL just
 * before StartDownload; on_before_download takes the mark once, by matching
 * the browser and the item's original URL. A mark whose download never
 * arrives is dropped when its browser closes, or pushed out by newer marks.
 * UI thread only, like the download tables. */
#include "shim_internal.h"
#include "shim_download.h"

enum { SAVE_AS_MARKS = 8 };
static struct {
  int browser_id;
  unsigned short* url;
  int len;
} g_marks[SAVE_AS_MARKS];
static int g_mark_next;

static void mark_clear(int i) {
  free(g_marks[i].url);
  g_marks[i].url = NULL;
  g_marks[i].len = 0;
  g_marks[i].browser_id = 0;
}

void shim_download_save_as_mark(int browser_id, const unsigned short* url, int len) {
  if (browser_id <= 0 || url == NULL || len <= 0) return;
  unsigned short* copy = malloc((size_t)len * sizeof(*copy));
  if (copy == NULL) return;
  memcpy(copy, url, (size_t)len * sizeof(*copy));
  mark_clear(g_mark_next);
  g_marks[g_mark_next].browser_id = browser_id;
  g_marks[g_mark_next].url = copy;
  g_marks[g_mark_next].len = len;
  g_mark_next = (g_mark_next + 1) % SAVE_AS_MARKS;
}

/* 1 when a mark for this browser and original URL existed; it is spent. */
int shim_download_save_as_take(int browser_id, const cef_string_t* url) {
  if (browser_id <= 0 || url == NULL || url->str == NULL) return 0;
  for (int i = 0; i < SAVE_AS_MARKS; i++) {
    if (g_marks[i].url == NULL || g_marks[i].browser_id != browser_id ||
        g_marks[i].len != (int)url->length ||
        memcmp(g_marks[i].url, url->str, url->length * sizeof(unsigned short)) != 0)
      continue;
    mark_clear(i);
    return 1;
  }
  return 0;
}

void shim_download_save_as_forget_browser(int browser_id) {
  for (int i = 0; i < SAVE_AS_MARKS; i++)
    if (g_marks[i].url != NULL && g_marks[i].browser_id == browser_id) mark_clear(i);
}