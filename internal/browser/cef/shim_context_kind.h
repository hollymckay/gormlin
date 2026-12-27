#ifndef CEF_SHIM_CONTEXT_KIND_H
#define CEF_SHIM_CONTEXT_KIND_H

/* slot->context_kind names the request context (profile) a browser runs in.
 * Content (1) is the persistent page profile, shell (2) the Gormlin UI. The
 * windowless web_fetch (3) and agent (4) browsers each get a throwaway
 * in-memory context (shim_fetch_browser.c). Secure (5) is the in-memory
 * secure-tab profile, created at host start with an empty cache_path and
 * replaced by a new one when a secure session ends (shim_secure_context_renew).
 * Private is a separate memory-only page profile shared by live private tabs.
 *
 * Sites decide by the predicates below, never by a digit:
 *  - page browser: an operator tab showing web content (close, presentation,
 *    focus, keyboard chords, page menus, popups, permission prompts);
 *  - host readable: native page read support. The agent tool additionally
 *    checks private-tab access before dispatch and before returning results.
 *    A secure page never has native page read support;
 *  - memory only: a page browser whose text promises that nothing typed in it
 *    is saved. Chromium still writes an added dictionary word to disk. */
enum {
  SHIM_CONTEXT_CONTENT = 1,
  SHIM_CONTEXT_SHELL = 2,
  SHIM_CONTEXT_FETCH = 3,
  SHIM_CONTEXT_AGENT = 4,
  SHIM_CONTEXT_SECURE = 5,
  SHIM_CONTEXT_NATIVE_CHROME = 6, /* Chrome default client, without a Gormlin slot */
  SHIM_CONTEXT_PRIVATE = 7
};

static inline int shim_kind_is_page(int kind) {
  return kind == SHIM_CONTEXT_CONTENT || kind == SHIM_CONTEXT_SECURE || kind == SHIM_CONTEXT_PRIVATE;
}

/* A browser the person never sees: an agent's page fetch or headless browsing. */
static inline int shim_kind_is_hidden(int kind) {
  return kind == SHIM_CONTEXT_FETCH || kind == SHIM_CONTEXT_AGENT;
}

static inline int shim_kind_is_host_readable(int kind) {
  return kind == SHIM_CONTEXT_CONTENT || kind == SHIM_CONTEXT_PRIVATE;
}

static inline int shim_kind_is_memory_only(int kind) {
  return kind == SHIM_CONTEXT_SECURE || kind == SHIM_CONTEXT_PRIVATE;
}

#ifdef CEF_INCLUDE_CAPI_CEF_REQUEST_CONTEXT_CAPI_H_
/* Context objects are owned until shim_shutdown. CEF may retain browser refs. */
int shim_contexts_start(const unsigned short* content_dir, int content_len,
                        const unsigned short* shell_dir, int shell_len);
void shim_contexts_stop(void);
cef_request_context_t* shim_context_for_kind(int kind);
int shim_profile_is_dark(cef_request_context_t* context);
void shim_context_readiness_reset(void);
void shim_context_readiness_clear(int kind);
unsigned int shim_context_readiness_state(void);
cef_request_context_t* shim_context_create_ready(
    const cef_request_context_settings_t* settings, int kind);

/* shim_contexts_secure.c: the secure context, shared by every platform. */
int shim_secure_context_start(void); /* after content and shell; 1 when distinct */
void shim_secure_context_stop(void);
cef_request_context_t* shim_secure_context(void);
int shim_secure_context_renew(void); /* a new profile for the next secure session */
/* 1 when actual is, or shares storage with, any Gormlin context but kind's. */
int shim_context_shares_other(cef_request_context_t* actual, int kind);
cef_request_context_t* shim_private_context(void);
void shim_private_context_stop(void);
void shim_private_context_created(int kind, int handle);
void shim_private_context_prune(int kind);
int shim_private_context_prepare(void);
int shim_extension_source_context_kind(cef_browser_t* browser);
int shim_create_private_page(void* parent, int x, int y, int w, int h,
                             const unsigned short* url, int len);
/* shim_secure_nav.c: the secure tab handle that owns browser (itself, or the
 * tab that opened this popup), else 0. */
int shim_secure_browser(cef_browser_t* browser);
#endif

#endif
