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
/* The page of a running download closed itself: asked for again from browser_id, 0 when that cannot be. */
extern void goCefDownloadAgain(int handle, unsigned int download_id, int browser_id);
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
void shim_download_install(cef_download_handler_t* handler);
/* 1 while a download that came from this browser has not had its last update. */
int shim_download_running(int browser_id);

/* shim_download_keep.c: a browser stays, unseen, as long as a download of its runs. */
struct shim_lifecycle_browser;
/* 1 when a close asked now must keep the browser. */
int shim_download_keeps(const struct shim_lifecycle_browser* e);
/* From shim_lifecycle_close: 1 when the close was taken over, 0 when the browser closes as any other. */
int shim_download_keep(struct shim_lifecycle_browser* e, uint64_t attempt);
/* The main frame shows url now. 1 when that is a step of the above, which Go does not hear of. */
int shim_download_page_left(cef_browser_t* browser, const cef_string_t* url);
/* The browser closed without being kept (its page called window.close()): its downloads are asked for again. */
void shim_download_browser_gone(cef_browser_t* browser);
/* A download of the browser had its last update. */
void shim_download_ended(cef_browser_t* browser);
/* A download of the browser has its file, or was refused one: a popup that never showed a page is reported to Go, once. */
void shim_download_placed(cef_browser_t* browser);
/* A page of the browser has a renderer now: it can be asked what it shows. */
void shim_download_frame_attached(cef_browser_t* browser, cef_frame_t* frame);
/* Native Chrome keeps its ordinary download UI, behind the same mode fence. */
void shim_download_install_gate(cef_download_handler_t* handler);

#endif
