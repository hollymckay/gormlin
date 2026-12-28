//go:build windows || darwin || linux

#include "shim_internal.h"
#include "shim_context_menu_filter.h"
#include "shim_shell_menu.h"
#include "shim_link_referrer.h"
#include "include/capi/cef_context_menu_handler_capi.h"
#include "include/capi/cef_menu_model_capi.h"
#include "include/cef_command_ids.h"

extern void goCefContextMenu(int handle, int context_kind, int decision,
    int has_image, int has_link, int has_selection, int editable,
    const char* offered_ids, const char* kept_ids, const char* added_ids,
    const char* removed_ids, int surface_token, int surface_items,
    int surface_age_ms, const char* surface_cause);
extern void goCefContextMenuCommand(int handle, int command, int context_kind,
                                    int performed, int cause);
extern void goCefShellContextMenuCommand(int handle, int token, int index,
    const unsigned short* label, int label_len);

#define GORM_MENU_HOME (MENU_ID_USER_FIRST + 4)
#define GORM_MENU_OPEN_LINK_TAB (MENU_ID_USER_FIRST + 5)
#define GORM_MENU_COPY_IMAGE (MENU_ID_USER_FIRST + 6)
#define GORM_MENU_SAVE_IMAGE (MENU_ID_USER_FIRST + 7)
#define GORM_MENU_COPY_IMAGE_ADDRESS (MENU_ID_USER_FIRST + 8)
#define GORM_MENU_COPY_LINK_ADDRESS (MENU_ID_USER_FIRST + 9)
#define GORM_MENU_SEARCH_SELECTION (MENU_ID_USER_FIRST + 10)

static cef_context_menu_handler_t* g_menu_handler = NULL;

static void menu_label(cef_string_t* label, const unsigned short* text) {
  shim_set_str(label, text, shim_utf16_length(text));
}

/* View page source (Chrome's own item) and Search the web open a Gormlin tab:
 * the host gets the page address or the selected text and opens the tab
 * (cmd/gormlin/browser_context_tab.go), so Chrome never opens one in the
 * page's hidden Chrome window. Returns 1 when the event was queued, 0 when
 * the page address or selection was unavailable. */
static int emit_page_tab_event(int handle, int context_kind, int command_id,
                               cef_context_menu_params_t* params) {
  int view_source = command_id == IDC_VIEW_SOURCE;
  cef_string_userfree_t text = NULL;
  int queued = 0;
  if (params != NULL && view_source && params->get_page_url != NULL)
    text = params->get_page_url(params);
  if (params != NULL && !view_source && params->get_selection_text != NULL)
    text = params->get_selection_text(params);
  if (text != NULL && text->str != NULL && text->length > 0) {
    goCefContextMenuEvent(handle, view_source ? SHIM_EV_CONTEXT_VIEW_SOURCE
                                              : SHIM_EV_CONTEXT_SEARCH_SELECTION,
        context_kind, 0, (const unsigned short*)text->str, (int)text->length);
    queued = 1;
  }
  if (text != NULL && p_cef_string_userfree_utf16_free != NULL)
    p_cef_string_userfree_utf16_free((void*)text);
  return queued;
}

static int menu_handle(cef_browser_t* browser) {
  if (browser == NULL || browser->get_identifier == NULL) return 0;
  return shim_table_find_by_browser_id(browser->get_identifier(browser));
}

static void release_menu_args(cef_browser_t* browser, cef_frame_t* frame,
                              cef_context_menu_params_t* params,
                              cef_menu_model_t* model) {
  /* CEF's C++ to C wrappers hand temporary refs to callback arguments. */
  if (model != NULL) model->base.release(&model->base);
  if (params != NULL) params->base.release(&params->base);
  if (frame != NULL) frame->base.release(&frame->base);
  if (browser != NULL) browser->base.release(&browser->base);
}

static void theme_menu(cef_menu_model_t* model) {
  if (model == NULL || model->set_color == NULL) return;
  model->set_color(model, -1, CEF_MENU_COLOR_TEXT, 0xffc7cbd1);
  model->set_color(model, -1, CEF_MENU_COLOR_TEXT_HOVERED, 0xffebeff5);
  model->set_color(model, -1, CEF_MENU_COLOR_BACKGROUND, 0xff15171b);
  model->set_color(model, -1, CEF_MENU_COLOR_BACKGROUND_HOVERED, 0xff1e253f);
}

static void CEF_CALLBACK before_context_menu(
    cef_context_menu_handler_t* self, cef_browser_t* browser,
    cef_frame_t* frame, cef_context_menu_params_t* params,
    cef_menu_model_t* model) {
  int handle = menu_handle(browser);
  shim_slot_t* slot = handle > 0 ? shim_slot_get(handle) : NULL;
  int context_kind = slot != NULL ? slot->context_kind : shim_page_kind(browser, 0);
  shim_context_menu_policy_t policy;
  int decision;
  (void)self;
  /* A window has a profile but no tab to run the tab's clipboard and image commands on. */
  shim_context_menu_filter(params, model, slot != NULL ? context_kind : 0, &policy);
  if (slot != NULL) shim_context_menu_add_gormlin_items(params, model, context_kind, &policy);
  else if (shim_kind_is_page(context_kind) && policy.has_link) shim_context_menu_add_link(model, &policy);
  shim_shell_menu_add(handle, model, context_kind, &policy);
  theme_menu(model);
  shim_context_menu_record_kept_ids(model, &policy);
  decision = policy.item_count > 0 ? 1 : 2;
  goCefContextMenu(handle, context_kind, decision,
      policy.has_image, policy.has_link, policy.has_selection, policy.editable,
      policy.offered_ids, policy.kept_ids, policy.added_ids,
      policy.removed_ids, policy.surface_token, policy.surface_items,
      policy.surface_age_ms, policy.surface_cause);
  release_menu_args(browser, frame, params, model);
}

static int CEF_CALLBACK run_context_menu(
    cef_context_menu_handler_t* self, cef_browser_t* browser,
    cef_frame_t* frame, cef_context_menu_params_t* params,
    cef_menu_model_t* model, cef_run_context_menu_callback_t* callback) {
  int empty = model != NULL && model->get_count != NULL &&
              model->get_count(model) == 0;
  (void)self;
  if (empty && callback != NULL) callback->cancel(callback);
  if (callback != NULL) callback->base.release(&callback->base);
  release_menu_args(browser, frame, params, model);
  /* Empty models are deliberately handled here so Chromium shows no blank menu. */
  return empty;
}

static int CEF_CALLBACK context_menu_command(
    cef_context_menu_handler_t* self, cef_browser_t* browser,
    cef_frame_t* frame, cef_context_menu_params_t* params,
    int command_id, cef_event_flags_t event_flags) {
  int handle = menu_handle(browser);
  shim_slot_t* slot = handle > 0 ? shim_slot_get(handle) : NULL;
  int context_kind = slot != NULL ? slot->context_kind : shim_page_kind(browser, 0);
  int performed = 0;
  int handled = 0;
  int shell_menu_handled = 0;
  int cause = 0;
  (void)self;
  (void)event_flags;
  if (context_kind == SHIM_CONTEXT_SHELL && command_id >= GORM_MENU_SHELL_BASE &&
      command_id < GORM_MENU_SHELL_BASE + SHIM_SHELL_MENU_MAX_ITEMS) {
    int token = 0, index = command_id - GORM_MENU_SHELL_BASE, label_len = 0;
    const unsigned short* label = NULL;
    handled = 1;
    shell_menu_handled = 1;
    performed = shim_shell_menu_command(handle, command_id, &token, &index,
        &label, &label_len);
    if (performed && label != NULL &&
        shim_shell_menu_label_writes_clipboard(label, label_len))
      shim_shell_clipboard_arm(handle);
    goCefShellContextMenuCommand(handle, token, index, label, label_len);
    shim_shell_menu_close(handle);
    cause = performed ? 4 : 1;
  }
  if (shim_kind_is_page(context_kind)) {
    switch (command_id) {
      case GORM_MENU_HOME:
        handled = 1;
        cause = 1;
        if (browser->get_main_frame != NULL) {
          cef_frame_t* main_frame = browser->get_main_frame(browser);
          if (main_frame != NULL && main_frame->load_url != NULL) {
            cef_string_t home;
            menu_label(&home, SHIM_UTF16_LITERAL("gormlin://home/"));
            main_frame->load_url(main_frame, &home);
            performed = 1;
            cause = 3;
          }
          if (main_frame != NULL) main_frame->base.release(&main_frame->base);
        }
        break;
      case GORM_MENU_OPEN_LINK_TAB:
        handled = 1;
        cause = 2;
        if (params != NULL && params->get_link_url != NULL) {
          cef_string_userfree_t link = params->get_link_url(params);
          if (link != NULL && link->length > 0) {
            if (handle == 0) handle = shim_popup_opener_handle(browser->get_identifier(browser));
            goCefEvent(handle, SHIM_EV_OPEN_LINK_TAB, link->str,
                       (int)link->length, shim_link_referrer_note(browser, frame, link) << 1);
            performed = 1; /* queued; tab creation has a separate receipt */
            cause = 4;
          }
          if (link != NULL && p_cef_string_userfree_utf16_free != NULL)
            p_cef_string_userfree_utf16_free((void*)link);
        }
        break;
      case IDC_VIEW_SOURCE:
      case GORM_MENU_SEARCH_SELECTION:
        handled = 1;
        cause = 5;
        if (emit_page_tab_event(handle, context_kind, command_id, params)) {
          performed = 1; /* queued; tab creation has a separate receipt */
          cause = 4;
        }
        break;
    }
  }
  if (!handled && (shim_kind_is_page(context_kind) || context_kind == SHIM_CONTEXT_SHELL)) {
    int event_kind = 0;
    cef_string_userfree_t target = NULL;
    static const unsigned short empty[] = {0};
    switch (command_id) {
      case GORM_MENU_COPY_IMAGE:
        event_kind = SHIM_EV_CONTEXT_COPY_IMAGE;
        target = params != NULL && params->get_source_url != NULL
            ? params->get_source_url(params) : NULL;
        break;
      case GORM_MENU_SAVE_IMAGE:
        event_kind = SHIM_EV_CONTEXT_SAVE_IMAGE;
        target = params != NULL && params->get_source_url != NULL
            ? params->get_source_url(params) : NULL;
        break;
      case GORM_MENU_COPY_IMAGE_ADDRESS:
        event_kind = SHIM_EV_CONTEXT_COPY_IMAGE_ADDRESS;
        target = params != NULL && params->get_source_url != NULL
            ? params->get_source_url(params) : NULL;
        break;
      case GORM_MENU_COPY_LINK_ADDRESS:
        event_kind = SHIM_EV_CONTEXT_COPY_LINK_ADDRESS;
        target = params != NULL && params->get_link_url != NULL
            ? params->get_link_url(params) : NULL;
        break;
    }
    if (event_kind != 0) {
      if (context_kind == SHIM_CONTEXT_SHELL && event_kind != SHIM_EV_CONTEXT_SAVE_IMAGE)
        shim_shell_clipboard_arm(handle); /* shell Copy image / address */
      handled = 1;
      cause = 2;
      goCefContextMenuEvent(handle, event_kind, context_kind,
          0 /* main frame; CEF 154 frame IDs are strings */,
          target != NULL && target->str != NULL ? target->str : empty,
          target != NULL && target->str != NULL ? (int)target->length : 0);
      performed = 1;
      cause = 4;
      if (target != NULL && p_cef_string_userfree_utf16_free != NULL)
        p_cef_string_userfree_utf16_free((void*)target);
    }
  }
  if (!handled && shim_context_menu_word_refused(command_id, context_kind)) {
    handled = 1; /* Chromium would write the word to Custom Dictionary.txt */
    cause = 7;
  }
  if (handled && !shell_menu_handled)
    goCefContextMenuCommand(handle, command_id, context_kind, performed, cause);
  if (!handled && shim_context_menu_is_spelling(command_id))
    goCefContextMenuCommand(handle, command_id, context_kind, 0, 6);
  release_menu_args(browser, frame, params, NULL);
  return handled;
}

static cef_context_menu_handler_t* CEF_CALLBACK get_context_menu_handler(
    cef_client_t* self) {
  (void)self;
  if (g_menu_handler != NULL)
    g_menu_handler->base.add_ref(&g_menu_handler->base);
  return g_menu_handler;
}

void shim_context_menu_install(cef_client_t* client) {
  if (client == NULL) return;
  if (g_menu_handler == NULL) {
    g_menu_handler = (cef_context_menu_handler_t*)shim_rc_new(
        sizeof(*g_menu_handler));
    if (g_menu_handler == NULL) return;
    g_menu_handler->on_before_context_menu = before_context_menu;
    g_menu_handler->run_context_menu = run_context_menu;
    g_menu_handler->on_context_menu_command = context_menu_command;
  }
  client->get_context_menu_handler = get_context_menu_handler;
}
