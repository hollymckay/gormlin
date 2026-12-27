//go:build windows || darwin || linux

#include "shim_context_menu_filter.h"
#include "shim_internal.h"
#include "include/cef_command_ids.h"

int shim_context_menu_is_spelling(int id) {
  return (id >= MENU_ID_SPELLCHECK_SUGGESTION_0 &&
          id <= MENU_ID_ADD_TO_DICTIONARY) ||
         (id >= IDC_SPELLCHECK_SUGGESTION_0 &&
          id <= IDC_SPELLCHECK_SUGGESTION_0 + 4) ||
         id == IDC_SPELLCHECK_ADD_TO_DICTIONARY;
}

int shim_context_menu_word_refused(int id, int context_kind) {
  return shim_kind_is_memory_only(context_kind) &&
         (id == MENU_ID_ADD_TO_DICTIONARY || id == IDC_SPELLCHECK_ADD_TO_DICTIONARY);
}

/* CEF's Alloy menu puts the corrections for a misspelled word last. They go
 * first, as in Chrome's own menu; CEF still runs them by command id. */
void shim_context_menu_spelling_first(cef_menu_model_t* model) {
  size_t top = 0;
  int id;
  if (model == NULL) return;
  for (id = MENU_ID_SPELLCHECK_SUGGESTION_0; id <= MENU_ID_ADD_TO_DICTIONARY; id++) {
    int at = model->get_index_of(model, id);
    cef_string_userfree_t label;
    if (at < 0) continue;
    label = model->get_label_at(model, (size_t)at);
    if (label == NULL) continue;
    if (model->insert_item_at(model, top, id, label)) {
      model->set_enabled_at(model, top, model->is_enabled_at(model, (size_t)at + 1));
      model->remove_at(model, (size_t)at + 1);
      top++;
    }
    p_cef_string_userfree_utf16_free((void*)label);
  }
  if (top > 0) model->insert_separator_at(model, top);
}
