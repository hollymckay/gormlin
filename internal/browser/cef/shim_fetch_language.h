#ifndef CEF_SHIM_FETCH_LANGUAGE_H
#define CEF_SHIM_FETCH_LANGUAGE_H

/* A web_fetch browser asked for a language (shim_fetch_language.c): its
 * request context gets the language as intl.accept_languages from the
 * context's own initialized callback, and the browser loads its URL only
 * after that, from an about:blank placeholder. UI thread only. */
typedef struct shim_fetch_language shim_fetch_language_t;

/* NULL when no language was given. The returned object carries two
 * references: one for create_context to adopt through the handler, one kept
 * here until attach has loaded the URL or drop releases it. */
shim_fetch_language_t* shim_fetch_language_new(const unsigned short* language, int language_len,
                                               const unsigned short* url, int url_len);
struct _cef_request_context_handler_t* shim_fetch_language_handler(shim_fetch_language_t* c);
void shim_fetch_language_drop(shim_fetch_language_t* c);
/* The browser exists: load the URL now if the language is already set,
 * else when the context's initialized callback sets it. */
void shim_fetch_language_attach(shim_fetch_language_t* c, int handle);
/* The first URL to create the browser with: about:blank for a language fetch,
 * else url. Whether a load event's URL or frame belongs to a language fetch's
 * placeholder (those events are not the fetch's). */
void shim_fetch_initial_url(shim_fetch_language_t* c, cef_string_t* u, const unsigned short* url, int url_len);
int shim_fetch_placeholder_url(int h, const cef_string_t* url);
int shim_fetch_frame_is_placeholder(int h, struct _cef_frame_t* frame);

#endif