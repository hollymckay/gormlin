#ifndef CEF_SHIM_DOWNLOAD_H
#define CEF_SHIM_DOWNLOAD_H

#include "include/capi/cef_download_handler_capi.h"
#include "include/capi/cef_client_capi.h"
#include "shim_download_policy.h"

extern void goCefDownloadEvent(int handle, unsigned int download_id,
                               long long received_bytes, long long total_bytes,
                               int state, int interrupt_reason, int cancellable,
                               int paused,
                               unsigned short* name, int name_len,
                               unsigned short* path, int path_len);
/* Returns the length of the save path written to out, 0 when the download is
 * refused (Go has reported why), or -1 to ask with the Save As dialog. */
extern int goCefDownloadTarget(int handle, unsigned int download_id,
                               unsigned short* name, int name_len,
                               unsigned short* out, int out_cap);
/* Returns a refusal kind (zero means allowed) and an attribution handle.
 * Both the authority and the actual request context are checked on the UI thread. */
int shim_download_boundary(cef_browser_t* browser, int* handle);
void shim_download_report_refusal(int refusal, int handle, int stage,
                                  cef_download_item_t* item, const cef_string_t* url);
int shim_download_gate_save_page(cef_browser_t* browser, int command_id);
void shim_download_install_save_page_gate(cef_client_t* client);
int shim_download_control(unsigned int download_id, int op);
/* Save image as...: the menu marks (browser, URL); before-download takes the mark once. */
void shim_download_save_as_mark(int browser_id, const unsigned short* url, int len);
int shim_download_save_as_take(int browser_id, const cef_string_t* url);
void shim_download_save_as_forget_browser(int browser_id);
int shim_download_save_as_folder(cef_browser_t* browser, const unsigned short* path, int len);
/* Reports that a Save As dialog is about to open and whether its folder was set. */
extern void goCefDownloadSaveAsDialog(int handle, unsigned int download_id, int folder_set);
void shim_download_install(cef_download_handler_t* handler);
/* Native Chrome keeps its ordinary download UI, behind the same mode fence. */
void shim_download_install_gate(cef_download_handler_t* handler);

#endif
