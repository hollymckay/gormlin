//go:build windows || darwin || linux

#include "shim_context_menu_filter.h"
#include "shim_context_menu_search.h"
#include "shim_internal.h"
#include "shim_download_policy.h"
#include "include/cef_command_ids.h"

#include <stdio.h>
#include <string.h>

#define GORM_MENU_HOME (MENU_ID_USER_FIRST + 4)
#define GORM_MENU_OPEN_LINK_TAB (MENU_ID_USER_FIRST + 5)
#define GORM_MENU_COPY_IMAGE (MENU_ID_USER_FIRST + 6)
#define GORM_MENU_SAVE_IMAGE (MENU_ID_USER_FIRST + 7)
#define GORM_MENU_COPY_IMAGE_ADDRESS (MENU_ID_USER_FIRST + 8)
#define GORM_MENU_COPY_LINK_ADDRESS (MENU_ID_USER_FIRST + 9)
#define GORM_MENU_SEARCH_SELECTION (MENU_ID_USER_FIRST + 10)

static int edit_command(int id) {
  return (id >= MENU_ID_UNDO && id <= MENU_ID_SELECT_ALL) ||
         (id >= MENU_ID_SPELLCHECK_SUGGESTION_0 &&
          id <= MENU_ID_ADD_TO_DICTIONARY);
}

/* Page tabs are Chrome style on every OS, so their menus carry Chrome's own
 * command ids, not the MENU_ID_* ids above. Kept: history and reload, the text
 * edit commands, and spelling suggestions; Chrome runs each on this page.
 * View page source is kept because shim_context_menu.c opens it in a Gormlin
 * tab before Chrome sees it. Every other Chrome item that opens a tab or window
 * (open link, open image, search the web) is removed: Chrome would open it in
 * the page's hidden Chrome window instead of Gormlin's tab strip, so Gormlin
 * adds its own item for it below. Chrome numbers its five spelling
 * suggestions on from IDC_SPELLCHECK_SUGGESTION_0. */
static int chrome_page_command(int id) {
  switch (id) {
    case IDC_BACK: case IDC_FORWARD: case IDC_RELOAD: case IDC_STOP:
    case IDC_CONTENT_CONTEXT_UNDO: case IDC_CONTENT_CONTEXT_REDO:
    case IDC_CONTENT_CONTEXT_CUT: case IDC_CONTENT_CONTEXT_COPY:
    case IDC_CONTENT_CONTEXT_PASTE: case IDC_CONTENT_CONTEXT_PASTE_AND_MATCH_STYLE:
    case IDC_CONTENT_CONTEXT_DELETE: case IDC_CONTENT_CONTEXT_SELECTALL:
    case IDC_SPELLCHECK_ADD_TO_DICTIONARY: case IDC_VIEW_SOURCE:
      return 1;
    default:
      return id >= IDC_SPELLCHECK_SUGGESTION_0 && id <= IDC_SPELLCHECK_SUGGESTION_0 + 4;
  }
}

static int shell_edit_command(int id, const shim_context_menu_policy_t* policy) {
  int editable = policy != NULL && policy->editable;
  if (id == MENU_ID_COPY)
    return editable || (policy != NULL && policy->has_selection);
  if (id == MENU_ID_UNDO || id == MENU_ID_REDO || id == MENU_ID_CUT ||
      id == MENU_ID_PASTE || id == MENU_ID_SELECT_ALL ||
      shim_context_menu_is_spelling(id))
    return editable;
  return 0;
}

static int cef_content_command(int id, int context_kind,
                               const shim_context_menu_policy_t* policy) {
  if (shim_context_menu_word_refused(id, context_kind)) return 0;
  if (shim_kind_is_page(context_kind)) {
    if (edit_command(id) || chrome_page_command(id)) return 1;
    return id == MENU_ID_BACK || id == MENU_ID_FORWARD ||
           id == MENU_ID_RELOAD || id == MENU_ID_STOPLOAD;
  }
  return context_kind == SHIM_CONTEXT_SHELL && shell_edit_command(id, policy);
}

static void append_id(char* output, size_t capacity, int id) {
  size_t used = strlen(output);
  if (used >= capacity) return;
  snprintf(output + used, capacity - used, "%s%d", used == 0 ? "" : ",", id);
}

static int item_type(cef_menu_model_t* model, size_t index) {
  if (model == NULL || model->get_type_at == NULL) return MENUITEMTYPE_NONE;
  return model->get_type_at(model, index);
}

static void record_ids(cef_menu_model_t* model, int context_kind,
                       shim_context_menu_policy_t* policy) {
  size_t count, i;
  if (model == NULL || policy == NULL || model->get_count == NULL ||
      model->get_command_id_at == NULL) return;
  count = model->get_count(model);
  for (i = 0; i < count; i++) {
    if (item_type(model, i) == MENUITEMTYPE_SEPARATOR) continue;
    int id = model->get_command_id_at(model, i);
    append_id(policy->offered_ids, sizeof(policy->offered_ids), id);
    if (item_type(model, i) == MENUITEMTYPE_SUBMENU ||
        !cef_content_command(id, context_kind, policy))
      append_id(policy->removed_ids, sizeof(policy->removed_ids), id);
  }
}

static void remove_disallowed(cef_menu_model_t* model, int context_kind,
                              const shim_context_menu_policy_t* policy) {
  size_t count, i;
  if (model == NULL || model->get_count == NULL ||
      model->get_command_id_at == NULL || model->remove_at == NULL) return;
  count = model->get_count(model);
  for (i = count; i > 0; i--) {
    size_t index = i - 1;
    int type = item_type(model, index);
    if (type == MENUITEMTYPE_SEPARATOR) continue;
    int id = model->get_command_id_at(model, index);
    if (type == MENUITEMTYPE_SUBMENU ||
        !cef_content_command(id, context_kind, policy))
      model->remove_at(model, index);
  }
}

static void prune_separators(cef_menu_model_t* model) {
  size_t count, i;
  int previous_separator = 1;
  if (model == NULL || model->get_count == NULL || model->remove_at == NULL)
    return;
  count = model->get_count(model);
  for (i = 0; i < count;) {
    int separator = item_type(model, i) == MENUITEMTYPE_SEPARATOR;
    if (separator && previous_separator) {
      model->remove_at(model, i);
      count--;
      continue;
    }
    previous_separator = separator;
    i++;
  }
  if (count > 0 && item_type(model, count - 1) == MENUITEMTYPE_SEPARATOR)
    model->remove_at(model, count - 1);
}

void shim_context_menu_record_kept_ids(cef_menu_model_t* model,
                                       shim_context_menu_policy_t* policy) {
  size_t count, i;
  if (model == NULL || policy == NULL || model->get_count == NULL ||
      model->get_command_id_at == NULL) return;
  count = model->get_count(model);
  policy->item_count = (int)count;
  for (i = 0; i < count; i++) {
    if (item_type(model, i) != MENUITEMTYPE_SEPARATOR)
      append_id(policy->kept_ids, sizeof(policy->kept_ids),
                model->get_command_id_at(model, i));
  }
}

void shim_context_menu_filter(cef_context_menu_params_t* params,
                              cef_menu_model_t* model,
                              int context_kind,
                              shim_context_menu_policy_t* policy) {
  int type_flags = 0;
  int media_type = CM_MEDIATYPE_NONE;
  if (policy == NULL) return;
  memset(policy, 0, sizeof(*policy));
  if (params != NULL) {
    if (params->get_type_flags != NULL)
      type_flags = params->get_type_flags(params);
    if (params->get_media_type != NULL)
      media_type = params->get_media_type(params);
  }
  policy->has_image = media_type == CM_MEDIATYPE_IMAGE;
  policy->has_link = (type_flags & CM_TYPEFLAG_LINK) != 0;
  policy->has_selection = (type_flags & CM_TYPEFLAG_SELECTION) != 0;
  policy->editable = (type_flags & CM_TYPEFLAG_EDITABLE) != 0;
  record_ids(model, context_kind, policy);
  remove_disallowed(model, context_kind, policy);
  shim_context_menu_spelling_first(model);
  prune_separators(model);
}

static int add_item(cef_menu_model_t* model, int id,
                    const unsigned short* label) {
  cef_string_t text;
  if (model == NULL || model->add_item == NULL) return 0;
  shim_set_str(&text, label, shim_utf16_length(label));
  return model->add_item(model, id, &text);
}

static int has_url(cef_string_userfree_t value) {
  return value != NULL && value->str != NULL && value->length > 0;
}

static cef_string_userfree_t get_link(cef_context_menu_params_t* params) {
  return params != NULL && params->get_link_url != NULL
      ? params->get_link_url(params) : NULL;
}

static cef_string_userfree_t get_source(cef_context_menu_params_t* params) {
  return params != NULL && params->get_source_url != NULL
      ? params->get_source_url(params) : NULL;
}

static void release_url(cef_string_userfree_t value) {
  if (value != NULL && p_cef_string_userfree_utf16_free != NULL)
    p_cef_string_userfree_utf16_free((void*)value);
}

static void add_recorded_item(cef_menu_model_t* model, int id,
                              const unsigned short* label,
                              shim_context_menu_policy_t* policy) {
  if (add_item(model, id, label))
    append_id(policy->added_ids, sizeof(policy->added_ids), id);
}

/* "Search the web for ..." on selected text. Selected page text gets it right
 * after Copy, where Chrome puts it; a selection in a text field gets it first
 * among Gormlin's items, after the field's edit commands. A selection with no
 * visible characters gets no item. Returns 1 when the item was placed. */
static int add_search_item(cef_context_menu_params_t* params,
                           cef_menu_model_t* model, int beside_copy,
                           shim_context_menu_policy_t* policy) {
  unsigned short label[SHIM_SEARCH_LABEL_CAPACITY];
  cef_string_t text;
  int length, copy_at = -1, added;
  length = shim_context_menu_search_label(params, label,
                                          SHIM_SEARCH_LABEL_CAPACITY);
  if (length <= 0) return 0;
  shim_set_str(&text, label, length);
  if (beside_copy) {
    if (model->get_index_of != NULL)
      copy_at = model->get_index_of(model, IDC_CONTENT_CONTEXT_COPY);
    if (copy_at < 0 || model->insert_item_at == NULL) return 0;
    added = model->insert_item_at(model, (size_t)copy_at + 1,
                                  GORM_MENU_SEARCH_SELECTION, &text);
  } else {
    added = model->add_item(model, GORM_MENU_SEARCH_SELECTION, &text);
  }
  if (added)
    append_id(policy->added_ids, sizeof(policy->added_ids),
              GORM_MENU_SEARCH_SELECTION);
  return added;
}

void shim_context_menu_add_link(cef_menu_model_t* model, shim_context_menu_policy_t* policy) {
  add_recorded_item(model, GORM_MENU_OPEN_LINK_TAB,
                    SHIM_UTF16_LITERAL("Open link in new tab"), policy);
}

void shim_context_menu_add_gormlin_items(cef_context_menu_params_t* params,
                                         cef_menu_model_t* model,
                                         int context_kind,
                                         shim_context_menu_policy_t* policy) {
  cef_string_userfree_t source, link;
  int has_image, has_link, search = 0;
  if ((!shim_kind_is_page(context_kind) && context_kind != SHIM_CONTEXT_SHELL) || model == NULL ||
      model->add_item == NULL || policy == NULL) return;
  source = get_source(params);
  link = get_link(params);
  has_image = policy->has_image && has_url(source);
  has_link = has_url(link);
  if (shim_kind_is_page(context_kind) && policy->has_selection)
    search = policy->editable ? 1 : !add_search_item(params, model, 1, policy);
  if (model->get_count != NULL && model->get_count(model) > 0 &&
      model->add_separator != NULL)
    model->add_separator(model);
  if (search) add_search_item(params, model, 0, policy);
  if (shim_kind_is_page(context_kind))
    add_recorded_item(model, GORM_MENU_HOME,
                      SHIM_UTF16_LITERAL("Gormlin Home"), policy);
  if (has_image) {
    add_recorded_item(model, GORM_MENU_COPY_IMAGE,
                      SHIM_UTF16_LITERAL("Copy image"), policy);
    if (shim_download_policy(0, 0, context_kind) == SHIM_DOWNLOAD_ALLOWED)
      add_recorded_item(model, GORM_MENU_SAVE_IMAGE,
                        SHIM_UTF16_LITERAL("Save image as\u2026"), policy);
    if (shim_kind_is_page(context_kind))
      add_recorded_item(model, GORM_MENU_COPY_IMAGE_ADDRESS,
                        SHIM_UTF16_LITERAL("Copy image address"), policy);
  }
  if (has_link) {
    if (shim_kind_is_page(context_kind))
      shim_context_menu_add_link(model, policy);
    add_recorded_item(model, GORM_MENU_COPY_LINK_ADDRESS,
        SHIM_UTF16_LITERAL("Copy link address"), policy);
  }
  prune_separators(model);
  release_url(source);
  release_url(link);
}

