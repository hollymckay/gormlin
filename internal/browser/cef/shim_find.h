#ifndef CEF_SHIM_FIND_H
#define CEF_SHIM_FIND_H

#include "include/capi/cef_client_capi.h"

extern void goCefFindResult(int handle, int search, int count,
                            int active_ordinal, int final_update);
void shim_find_install(cef_client_t* client);
void shim_find_start(int handle, int search, const unsigned short* text,
                     int len, int forward, int find_next);
void shim_find_stop(int handle);
void shim_reload_ignore_cache(int handle);

#endif
