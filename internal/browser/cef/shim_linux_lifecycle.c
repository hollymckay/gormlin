//go:build linux

#include "shim_linux_private.h"
#include "shim_views_private.h"
#include "include/capi/cef_task_capi.h"

extern cef_task_runner_t* (*p_cef_task_runner_get_for_current_thread)(void);

static int g_shell_close_pending;
static int g_shell_close_task_pending;

static int content_count(void) {
  int count = 0;
  for (int handle = shim_native_next(0); handle; handle = shim_native_next(handle)) {
    shim_slot_t* slot = shim_slot_get(handle);
    if (slot && shim_kind_is_page(slot->context_kind) && slot->browser &&
        shim_linux_native(handle)) ++count;
  }
  return count;
}

/* Each page tab is asked, as Chrome does on quit: a page may ask the person
 * (Leave this page?), and Stay cancels the quit (shim_page_close_declined). */
static void close_contents(void) {
  for (int handle = shim_native_next(0); handle; handle = shim_native_next(handle)) {
    shim_slot_t* slot = shim_slot_get(handle);
    if (slot && shim_kind_is_page(slot->context_kind) && slot->browser &&
        shim_linux_native(handle)) (void)shim_close_ask(handle);
  }
}

/* While the shell waits on the pages, a page that asks must be shown and
 * answerable: content work resumes until the quit ends one way or the other. */
void shim_page_close_prompt_raised(int handle) {
  if (g_shell_close_pending) goCefLinuxCloseObservation(9, handle, 0);
}

/* Stay on a page's prompt keeps that page and cancels a quit waiting on it. */
void shim_page_close_declined(int handle) {
  if (!g_shell_close_pending) return;
  g_shell_close_pending = 0;
  goCefLinuxCloseObservation(8, handle, content_count());
}

int shim_linux_close_rank(int handle) {
  if (handle == g_shell_handle) return 1;
  if (shim_linux_native(handle)) return 0;
  return -1;
}

int shim_linux_shell_can_close(void) {
  int count = content_count();
  if (count == 0) {
    g_shell_close_pending = 0;
    goCefLinuxCloseObservation(4, 0, 0);
    return 1;
  }
  g_shell_close_pending = 1;
  goCefLinuxCloseObservation(1, 0, count);
  close_contents();
  return 0;
}

typedef struct {
  cef_task_t api;
} shell_close_task_t;

static void CEF_CALLBACK close_shell_after_contents(cef_task_t* api) {
  int count = content_count();
  int detail = 0;
  (void)api;
  g_shell_close_task_pending = 0;
  if (!g_shell_close_pending) detail = 1;
  else if (count != 0) detail = 2;
  else if (g_window == NULL) detail = 3;
  goCefLinuxCloseObservation(6, 0, detail);
  if (detail != 0) return;
  g_window->close(g_window);
  goCefLinuxCloseObservation(7, 0, 0);
}

void shim_linux_content_closed(void) {
  cef_task_runner_t* runner;
  shell_close_task_t* task;
  int posted;
  if (!g_shell_close_pending || content_count() != 0 ||
      g_shell_close_task_pending) return;
  runner = p_cef_task_runner_get_for_current_thread
      ? p_cef_task_runner_get_for_current_thread() : NULL;
  if (!runner) {
    goCefLinuxCloseObservation(3, 0, 1);
    return;
  }
  task = (shell_close_task_t*)shim_rc_new(sizeof(*task));
  if (!task) {
    runner->base.release(&runner->base);
    goCefLinuxCloseObservation(3, 0, 2);
    return;
  }
  task->api.execute = close_shell_after_contents;
  g_shell_close_task_pending = 1;
  /* post_task consumes the reference passed to CEF; keep a local reference
     until the call returns, and transfer a second reference to the runner. */
  task->api.base.add_ref(&task->api.base);
  posted = runner->post_task(runner, &task->api);
  runner->base.release(&runner->base);
  task->api.base.release(&task->api.base);
  if (!posted) {
    g_shell_close_task_pending = 0;
    goCefLinuxCloseObservation(3, 0, 3);
  } else {
    goCefLinuxCloseObservation(5, 0, 0);
  }
}
