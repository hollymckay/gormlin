//go:build windows || darwin || linux

#include "shim_internal.h"
#include "shim_slot_state.h"
#include "include/capi/cef_devtools_message_observer_capi.h"

/* A headless agent page's in-process DevTools channel for gormlin's own
 * WebAuthn virtual authenticator (agent_passkeys.go). No remote debugging
 * listener is opened: messages go through cef_browser_host_t's in-process
 * send_dev_tools_message, and replies reach only the attached bridge. Every
 * entry runs on the CEF UI thread. */

extern void goCefAgentPasskeyMessage(unsigned long long bridge, void* message, int size);

/* AGENT_PASSKEY_MESSAGE_MAX bounds one forwarded DevTools message; a larger one is reported as size only, never copied. */
#define AGENT_PASSKEY_MESSAGE_MAX (1 << 20)

typedef struct {
  cef_dev_tools_message_observer_t api;
  LONG refs;
  uint64_t bridge;
} agent_passkey_observer_t;

typedef struct agent_passkey_attachment {
  int handle;
  uint64_t bridge;
  cef_registration_t* registration;
  struct agent_passkey_attachment* next;
} agent_passkey_attachment_t;

static agent_passkey_attachment_t* agent_passkey_attachments = NULL;

static LONG apo_ref_read(LONG* p) {
#ifdef _WIN32
  return InterlockedCompareExchange(p, 0, 0);
#else
  return __atomic_load_n(p, __ATOMIC_ACQUIRE);
#endif
}

static void CEF_CALLBACK apo_add_ref(cef_base_ref_counted_t* b) { InterlockedIncrement(&((agent_passkey_observer_t*)b)->refs); }
static int CEF_CALLBACK apo_release(cef_base_ref_counted_t* b) {
  agent_passkey_observer_t* o = (agent_passkey_observer_t*)b;
  if (InterlockedDecrement(&o->refs) != 0) return 0;
  free(o);
  return 1;
}
static int CEF_CALLBACK apo_has_one(cef_base_ref_counted_t* b) { return apo_ref_read(&((agent_passkey_observer_t*)b)->refs) == 1; }
static int CEF_CALLBACK apo_has_any(cef_base_ref_counted_t* b) { return apo_ref_read(&((agent_passkey_observer_t*)b)->refs) >= 1; }

static int CEF_CALLBACK apo_message(cef_dev_tools_message_observer_t* self, cef_browser_t* browser, const void* message, size_t size) {
  agent_passkey_observer_t* o = (agent_passkey_observer_t*)self;
  (void)browser;
  if (message == NULL || size > AGENT_PASSKEY_MESSAGE_MAX) {
    goCefAgentPasskeyMessage(o->bridge, NULL, -1);
    return 1;
  }
  goCefAgentPasskeyMessage(o->bridge, (void*)message, (int)size);
  return 1;
}
static void CEF_CALLBACK apo_result(cef_dev_tools_message_observer_t* self, cef_browser_t* browser, int id, int success,
    const void* result, size_t size) {
  (void)self; (void)browser; (void)id; (void)success; (void)result; (void)size;
}
static void CEF_CALLBACK apo_event(cef_dev_tools_message_observer_t* self, cef_browser_t* browser, const cef_string_t* method,
    const void* params, size_t size) {
  (void)self; (void)browser; (void)method; (void)params; (void)size;
}
static void CEF_CALLBACK apo_attached(cef_dev_tools_message_observer_t* self, cef_browser_t* browser) { (void)self; (void)browser; }
static void CEF_CALLBACK apo_detached(cef_dev_tools_message_observer_t* self, cef_browser_t* browser) { (void)self; (void)browser; }

/* The live agent page's host, add-ref'd, or NULL. */
static cef_browser_host_t* agent_passkey_host(int handle) {
  shim_slot_t* slot = shim_slot_get(handle);
  cef_browser_t* br;
  if (slot == NULL || slot->retiring || slot->context_kind != SHIM_CONTEXT_AGENT) return NULL;
  br = shim_table_get(handle);
  if (br == NULL) return NULL;
  return br->get_host(br);
}

static agent_passkey_attachment_t* agent_passkey_find(uint64_t bridge) {
  agent_passkey_attachment_t* a;
  for (a = agent_passkey_attachments; a != NULL; a = a->next) {
    if (a->bridge == bridge) return a;
  }
  return NULL;
}

/* 1 when bridge's observer is registered on handle's page; a bridge attaches once. */
int shim_agent_passkeys_attach(int handle, uint64_t bridge) {
  cef_browser_host_t* host;
  agent_passkey_observer_t* o;
  agent_passkey_attachment_t* a;
  if (agent_passkey_find(bridge) != NULL) return 0;
  host = agent_passkey_host(handle);
  if (host == NULL) return 0;
  o = (agent_passkey_observer_t*)calloc(1, sizeof(*o));
  a = (agent_passkey_attachment_t*)calloc(1, sizeof(*a));
  if (o == NULL || a == NULL || host->add_dev_tools_message_observer == NULL) {
    free(o);
    free(a);
    host->base.release(&host->base);
    return 0;
  }
  o->api.base.size = sizeof(cef_dev_tools_message_observer_t);
  o->api.base.add_ref = apo_add_ref;
  o->api.base.release = apo_release;
  o->api.base.has_one_ref = apo_has_one;
  o->api.base.has_at_least_one_ref = apo_has_any;
  o->api.on_dev_tools_message = apo_message;
  o->api.on_dev_tools_method_result = apo_result;
  o->api.on_dev_tools_event = apo_event;
  o->api.on_dev_tools_agent_attached = apo_attached;
  o->api.on_dev_tools_agent_detached = apo_detached;
  o->refs = 1;
  o->bridge = bridge;
  o->api.base.add_ref(&o->api.base); /* consumed by the call */
  a->registration = host->add_dev_tools_message_observer(host, &o->api);
  o->api.base.release(&o->api.base);
  host->base.release(&host->base);
  if (a->registration == NULL) {
    free(a);
    return 0;
  }
  a->handle = handle;
  a->bridge = bridge;
  a->next = agent_passkey_attachments;
  agent_passkey_attachments = a;
  return 1;
}

/* 1 when the message was submitted on bridge's own attached page. */
int shim_agent_passkeys_send(uint64_t bridge, const char* message, int size) {
  agent_passkey_attachment_t* a = agent_passkey_find(bridge);
  cef_browser_host_t* host;
  int ok;
  if (a == NULL || message == NULL || size <= 0) return 0;
  host = agent_passkey_host(a->handle);
  if (host == NULL) return 0;
  ok = host->send_dev_tools_message(host, message, (size_t)size);
  host->base.release(&host->base);
  return ok;
}

/* Releases bridge's registration, so no later message reaches it; also after the page has retired. */
void shim_agent_passkeys_detach(uint64_t bridge) {
  agent_passkey_attachment_t** p;
  for (p = &agent_passkey_attachments; *p != NULL; p = &(*p)->next) {
    if ((*p)->bridge == bridge) {
      agent_passkey_attachment_t* a = *p;
      *p = a->next;
      a->registration->base.release(&a->registration->base);
      free(a);
      return;
    }
  }
}
