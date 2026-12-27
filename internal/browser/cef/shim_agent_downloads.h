#ifndef CEF_SHIM_AGENT_DOWNLOADS_H
#define CEF_SHIM_AGENT_DOWNLOADS_H

#include "shim_internal.h"

/* An agent page's download callbacks, handed to Go's table (agent_downloads.go). CEF UI thread only. */

/* Takes callback's reference and borrows item: 1 when Go holds it, 0 when Go has released it. */
int shim_agent_download_before(const shim_lifecycle_browser_t* page, cef_download_item_t* item,
    const cef_string_t* name, cef_before_download_callback_t* callback);
/* Takes callback's reference and borrows item. */
void shim_agent_download_update(const shim_lifecycle_browser_t* page, cef_download_item_t* item,
    cef_download_item_callback_t* callback);
extern int goCefAgentDownloadAllowed(unsigned long long epoch, unsigned long long token, int handle);
extern void goCefAgentDownloadClosed(unsigned long long epoch, unsigned long long token, int handle);

#endif
