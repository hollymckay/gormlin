//go:build windows

#include "shim_internal.h"
#include "shim_content_close_windows.h"
#include "shim_page_close_destroy_windows.h"
#include "shim_hidden_capture.h"

#define DESTROY_MAX 128
enum {
  EV_DESTROY_POST_FAILED = 4,
  EV_WINDOW_DESTROYED = 5,
  EV_DESTROY_PENDING = 15
};

typedef struct {
  int used, handle, close_event, at_shell_notice, posted, committed;
  int reported_post_failure, reported_destroy_failure, reported_detach_failure, reported_mismatch;
  UINT_PTR id;
  uint64_t browser_key, window_token;
  HWND hwnd;
} page_destroy_t;

static page_destroy_t g_destroy[DESTROY_MAX];
static UINT_PTR g_next_id;
extern void goCefPageCloseObservation(int event, int handle, int detail, unsigned int win32_error);
extern void shim_page_close_destroy_retired(int handle, uint64_t browser_key);

static page_destroy_t* find_id(UINT_PTR id) {
  if (id == 0) return NULL;
  for (int i = 0; i < DESTROY_MAX; i++)
    if (g_destroy[i].used && g_destroy[i].id == id) return &g_destroy[i];
  return NULL;
}

static page_destroy_t* find_owner(int handle, uint64_t browser_key) {
  for (int i = 0; i < DESTROY_MAX; i++)
    if (g_destroy[i].used && g_destroy[i].handle == handle &&
        g_destroy[i].browser_key == browser_key) return &g_destroy[i];
  return NULL;
}

static UINT_PTR next_id(void) {
  do {
    if (++g_next_id == 0) ++g_next_id;
  } while (find_id(g_next_id) != NULL);
  return g_next_id;
}

static int window_state(page_destroy_t* record) {
  return shim_lifecycle_window_state(record->window_token, (uintptr_t)record->hwnd);
}

static void retire_record(page_destroy_t* record) {
  int handle = record->handle;
  uint64_t key = record->browser_key;
  goCefPageCloseObservation(EV_WINDOW_DESTROYED, handle, 1, 0);
  shim_page_close_destroy_retired(handle, key);
  memset(record, 0, sizeof(*record));
}

static int post_destroy(page_destroy_t* record) {
  int state = window_state(record);
  HWND sink;
  DWORD error = 0;
  if (state == 0) { retire_record(record); return 1; }
  if (state != 1) {
    if (!record->reported_mismatch) {
      record->reported_mismatch = 1;
      goCefPageCloseObservation(EV_DESTROY_PENDING, record->handle, 3, ERROR_INVALID_WINDOW_HANDLE);
    }
    return 0;
  }
  if (!record->committed || record->posted) return record->posted;
  sink = shim_content_close_sink();
  if (sink != NULL) {
    SetLastError(0);
    if (PostMessageW(sink, WM_PAGE_CLOSE_DESTROY, (WPARAM)record->id, (LPARAM)record->hwnd)) {
      record->posted = 1;
      return 1;
    }
    error = GetLastError();
  } else {
    error = GetLastError();
  }
  shim_lifecycle_window_destroy_failed(record->window_token);
  if (!record->reported_post_failure) {
    record->reported_post_failure = 1;
    goCefPageCloseObservation(EV_DESTROY_POST_FAILED, record->handle, 0, error);
    goCefPageCloseObservation(EV_DESTROY_PENDING, record->handle, 1, error);
  }
  return 0;
}

static int commit_or_post(page_destroy_t* record) {
  int state = window_state(record);
  if (state == 0) { retire_record(record); return 1; }
  if (state != 1) {
    if (!record->reported_mismatch) {
      record->reported_mismatch = 1;
      goCefPageCloseObservation(EV_DESTROY_PENDING, record->handle, 3, ERROR_INVALID_WINDOW_HANDLE);
    }
    return 0;
  }
  if (record->committed) return post_destroy(record);

  if (!IsWindow(record->hwnd)) {
    shim_lifecycle_window_destroy_failed(record->window_token);
    if (!record->reported_detach_failure) {
      record->reported_detach_failure = 1;
      goCefPageCloseObservation(EV_DESTROY_PENDING, record->handle, 5, ERROR_INVALID_WINDOW_HANDLE);
    }
    return 0;
  }
  shim_hidden_capture_end(record->handle);
  HWND shell = (HWND)(ULONG_PTR)shim_views_window_handle();
  int in_shell = shell != NULL && GetAncestor(record->hwnd, GA_ROOT) == shell;
  unsigned int error = 0;
  int detached = shim_content_close_detach(record->handle, record->hwnd, &error);
  if (!detached) {
    shim_lifecycle_window_destroy_failed(record->window_token);
    if (!record->reported_detach_failure) {
      record->reported_detach_failure = 1;
      goCefPageCloseObservation(EV_DESTROY_PENDING, record->handle, 5, error);
    }
    return 0;
  }
  if (in_shell && !record->at_shell_notice) shim_content_close_left_shell(record->handle);
  record->committed = 1;
  goCefPageCloseObservation(record->close_event, record->handle, detached, error);
  return post_destroy(record);
}

void shim_page_close_destroy_finish(int handle, uint64_t key, uint64_t window_token,
    HWND hwnd, int event, int at_shell_notice) {
  page_destroy_t* record;
  if (key == 0 || window_token == 0 || hwnd == NULL) {
    goCefPageCloseObservation(EV_DESTROY_PENDING, handle, 3, ERROR_INVALID_WINDOW_HANDLE);
    return;
  }
  int state = shim_lifecycle_window_state(window_token, (uintptr_t)hwnd);
  if (state == 0) {
    goCefPageCloseObservation(EV_WINDOW_DESTROYED, handle, 1, 0);
    shim_page_close_destroy_retired(handle, key);
    return;
  }
  if (state != 1) {
    goCefPageCloseObservation(EV_DESTROY_PENDING, handle, 3, ERROR_INVALID_WINDOW_HANDLE);
    return;
  }
  record = find_owner(handle, key);
  if (record != NULL && (record->window_token != window_token || record->hwnd != hwnd)) {
    if (!record->reported_mismatch) {
      record->reported_mismatch = 1;
      goCefPageCloseObservation(EV_DESTROY_PENDING, handle, 3, ERROR_INVALID_WINDOW_HANDLE);
    }
    return;
  }
  if (record == NULL) {
    for (int i = 0; i < DESTROY_MAX && record == NULL; i++)
      if (!g_destroy[i].used) record = &g_destroy[i];
    if (record == NULL) {
      goCefPageCloseObservation(EV_DESTROY_PENDING, handle, DESTROY_MAX, ERROR_NOT_ENOUGH_MEMORY);
      return;
    }
    memset(record, 0, sizeof(*record));
    record->used = 1;
    record->id = next_id();
    record->handle = handle;
    record->browser_key = key;
    record->window_token = window_token;
    record->hwnd = hwnd;
    record->close_event = event;
    record->at_shell_notice = at_shell_notice;
  }
  (void)commit_or_post(record);
}

int shim_page_close_destroy_handle_pending(int handle, uint64_t browser_key) {
  return find_owner(handle, browser_key) != NULL;
}

int shim_page_close_destroy_records_any(void) {
  for (int i = 0; i < DESTROY_MAX; i++) if (g_destroy[i].used) return 1;
  return 0;
}

void shim_page_close_destroy_stay(int handle, uint64_t browser_key) {
  page_destroy_t* record = find_owner(handle, browser_key);
  if (record == NULL || (!record->committed && !record->posted)) {
    if (record != NULL) memset(record, 0, sizeof(*record));
    shim_page_close_owner_stay(handle, browser_key);
  }
}

void shim_page_close_destroy_retry_records(void) {
  for (int i = 0; i < DESTROY_MAX; i++)
    if (g_destroy[i].used) (void)commit_or_post(&g_destroy[i]);
}

int shim_page_close_destroy_message(HWND sink, UINT message, WPARAM wparam, LPARAM lparam) {
  page_destroy_t* record;
  (void)sink;
  if (message != WM_PAGE_CLOSE_DESTROY) return 0;
  record = find_id((UINT_PTR)wparam);
  if (record == NULL || record->hwnd != (HWND)lparam) return 1; /* stale generation */
  record->posted = 0;
  int state = window_state(record);
  if (state == 0) { retire_record(record); return 1; }
  if (state != 1) {
    if (!record->reported_mismatch) {
      record->reported_mismatch = 1;
      goCefPageCloseObservation(EV_DESTROY_PENDING, record->handle, 3, ERROR_INVALID_WINDOW_HANDLE);
    }
    return 1;
  }
  SetLastError(0);
  BOOL destroyed = DestroyWindow(record->hwnd);
  DWORD error = destroyed ? 0 : GetLastError();
  state = window_state(record); /* WM_NCDESTROY retires the exact token. */
  if (state == 0) { retire_record(record); return 1; }
  record->posted = 0;
  shim_lifecycle_window_destroy_failed(record->window_token);
  if (!record->reported_destroy_failure) {
    record->reported_destroy_failure = 1;
    goCefPageCloseObservation(EV_DESTROY_PENDING, record->handle, 2, error);
  }
  return 1;
}
