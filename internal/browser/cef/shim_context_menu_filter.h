#ifndef GORMLIN_SHIM_CONTEXT_MENU_FILTER_H_
#define GORMLIN_SHIM_CONTEXT_MENU_FILTER_H_

#include "include/capi/cef_context_menu_handler_capi.h"
#include "include/capi/cef_menu_model_capi.h"

#define SHIM_CONTEXT_MENU_ID_TEXT_CAPACITY 4096

typedef struct {
  int has_image;
  int has_link;
  int has_selection;
  int editable;
  int item_count;
  int surface_token;
  int surface_items;
  int surface_age_ms;
  char surface_cause[32];
  char offered_ids[SHIM_CONTEXT_MENU_ID_TEXT_CAPACITY];
  char kept_ids[SHIM_CONTEXT_MENU_ID_TEXT_CAPACITY];
  char added_ids[SHIM_CONTEXT_MENU_ID_TEXT_CAPACITY];
  char removed_ids[SHIM_CONTEXT_MENU_ID_TEXT_CAPACITY];
} shim_context_menu_policy_t;

void shim_context_menu_filter(cef_context_menu_params_t* params,
                              cef_menu_model_t* model,
                              int context_kind,
                              shim_context_menu_policy_t* policy);

void shim_context_menu_add_link(cef_menu_model_t* model, shim_context_menu_policy_t* policy);

void shim_context_menu_add_gormlin_items(cef_context_menu_params_t* params,
                                         cef_menu_model_t* model,
                                         int context_kind,
                                         shim_context_menu_policy_t* policy);

void shim_context_menu_record_kept_ids(cef_menu_model_t* model,
                                      shim_context_menu_policy_t* policy);

int shim_context_menu_is_spelling(int id);
/* Add to dictionary in a tab that promises to keep nothing. */
int shim_context_menu_word_refused(int id, int context_kind);
void shim_context_menu_spelling_first(cef_menu_model_t* model);

#endif
