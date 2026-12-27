//go:build windows || darwin || linux

/* Save image as... asks for the operating system's Save As dialog; every
 * other download saves straight to the download folder. The menu command
 * (shim_context_menu_start_download) marks the browser and the image URL just
 * before StartDownload; on_before_download takes the mark once, by matching
 * the browser and the item's original URL. The dialog opens in Chromium's last\n * save folder, not in the path it is given, so the folder is first written into\n * the two preferences Chromium reads for it. A mark whose download never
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

static int set_folder_pref(cef_request_context_t* context, const char* name_ascii,
                           const cef_string_t* folder) {
  unsigned short wide[48];
  cef_string_t key, error;
  cef_value_t* value;
  int n = 0, ok;
  if (p_cef_value_create == NULL || (value = p_cef_value_create()) == NULL) return 0;
  for (; name_ascii[n] != '\0' && n < 48; n++) wide[n] = (unsigned char)name_ascii[n];
  shim_set_str(&key, wide, n);
  memset(&error, 0, sizeof(error));
  value->set_string(value, folder);
  /* set_preference consumes value's only reference (see shim_profile_prefs.c). */
  ok = context->base.set_preference(&context->base, &key, value, &error);
  if (error.dtor != NULL) error.dtor(error.str);
  return ok;
}

/* Makes the Save As dialog of this browser's profile start in the folder of
 * path. 1 when both preferences took, else 0 (the dialog then starts where
 * Chromium last saved). */
int shim_download_save_as_folder(cef_browser_t* browser, const unsigned short* path, int len) {
  int cut = len, ok = 0;
  cef_browser_host_t* host = browser != NULL && browser->get_host != NULL ? browser->get_host(browser) : NULL;
  cef_request_context_t* context = host != NULL && host->get_request_context != NULL
      ? host->get_request_context(host) : NULL;
  while (cut > 0 && path[cut - 1] != '\\' && path[cut - 1] != '/') cut--;
  if (context != NULL && context->base.set_preference != NULL && cut > 1) {
    cef_string_t folder;
    shim_set_str(&folder, path, cut - 1);
    ok = set_folder_pref(context, "download.default_directory", &folder) &
         set_folder_pref(context, "savefile.default_directory", &folder);
  }
  if (context != NULL) context->base.base.release(&context->base.base);
  if (host != NULL) host->base.release(&host->base);
  return ok;
}
