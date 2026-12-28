//go:build linux

#include "shim_internal.h"
#include "shim_webrtc.h"
#include "shim_branding.h"
#include "shim_display_loader.h"
#include "shim_signal.h"
#include "shim_proxy_relay.h"
#include "include/capi/cef_task_capi.h"

#include <dlfcn.h>
#include <errno.h>
#include <stdio.h>
#include <sys/types.h>

extern int shim_utf16_to_utf8(const unsigned short*, int, char*, int);
extern int shim_utf8_to_utf16(const char*, unsigned short*, int);

fp_execute_process_t p_cef_execute_process;
fp_api_hash_t p_cef_api_hash;
fp_initialize_t p_cef_initialize;
fp_plain_t p_cef_shutdown;
fp_command_id_t p_cef_id_for_command_id_name;
fp_plain_t p_cef_do_message_loop_work;
fp_register_scheme_handler_factory_t p_cef_register_scheme_handler_factory;
fp_create_browser_sync_t p_cef_browser_host_create_browser_sync;
fp_create_request_context_t p_cef_request_context_create_context;
fp_create_window_t p_cef_window_create_top_level;
fp_create_browser_view_t p_cef_browser_view_create;
fp_get_browser_view_t p_cef_browser_view_get_for_browser;
Display* (*p_cef_get_xdisplay)(void);
struct _cef_image_t* (*p_cef_image_create)(void); /* shim_views_icon.c */
cef_task_runner_t* (*p_cef_task_runner_get_for_current_thread)(void);
cef_v8value_t* (*p_cef_v8value_create_function)(const cef_string_t*, cef_v8handler_t*);
cef_v8value_t* (*p_cef_v8value_create_string)(const cef_string_t*);
cef_v8value_t* (*p_cef_v8value_create_undefined)(void);
cef_v8value_t* (*p_cef_v8value_create_int)(int32_t);
cef_v8value_t* (*p_cef_v8value_create_double)(double);
cef_v8context_t* (*p_cef_v8context_get_current_context)(void);
cef_shared_process_message_builder_t* (*p_cef_shared_message_builder_create)(const cef_string_t*, size_t);
fp_string_userfree_free_t p_cef_string_userfree_utf16_free;
fp_process_message_create_t p_cef_process_message_create;
fp_display_nearest_point_t p_cef_display_get_nearest_point;
fp_display_primary_t p_cef_display_get_primary;
cef_app_t* g_app;
int g_pending_handle;

static void* g_cef;
static unsigned int g_last_error;
static char g_loader_error[512];
static char g_release_dir[4096];
static char g_args[256 * 1024];
static char* g_argv[4096];
static int g_argc;

unsigned int shim_last_error(void) { return g_last_error; }
const char* shim_loader_error_detail(void) { return g_loader_error; }

static void record_loader_error(const char* operation, const char* symbol,
                                const char* detail) {
  snprintf(g_loader_error, sizeof(g_loader_error), "%s%s%s%s%s",
      operation ? operation : "loader",
      symbol ? " " : "", symbol ? symbol : "",
      detail ? ": " : "", detail ? detail : "failure");
  g_loader_error[sizeof(g_loader_error) - 1] = 0;
}

void shim_set_str(cef_string_t* out, const unsigned short* value, int len) {
  memset(out, 0, sizeof(*out));
  if (value != NULL && len > 0) {
    out->str = (void*)value;
    out->length = (size_t)len;
  }
}

#define LOAD_REQUIRED(name, type) do { \
  dlerror(); \
  void* symbol = dlsym(g_cef, #name); \
  const char* error = dlerror(); \
  if (error != NULL || symbol == NULL) { \
    record_loader_error("dlsym", #name, error); \
    return -1001; \
  } \
  p_##name = (type)symbol; \
} while (0)
#define LOAD_OPTIONAL(name, type) do { \
  dlerror(); \
  p_##name = (type)dlsym(g_cef, #name); \
  (void)dlerror(); \
} while (0)
static int load_cef(const unsigned short* dir, int len) {
  char path[4352];
  g_last_error = 0;
  g_loader_error[0] = 0;
  if (len <= 0 || len > 2000 ||
      shim_utf16_to_utf8(dir, len, g_release_dir, sizeof(g_release_dir)) < 0)
    return -1002;
  int n = snprintf(path, sizeof(path), "%s/libcef.so", g_release_dir);
  if (n < 0 || (size_t)n >= sizeof(path)) return -1002;
  dlerror();
  g_cef = dlopen(path, RTLD_NOW | RTLD_GLOBAL);
  if (g_cef == NULL) {
    int os_error = errno;
    const char* error = dlerror();
    g_last_error = (unsigned int)os_error;
    record_loader_error("dlopen", "libcef.so", error);
    return -1000;
  }
  LOAD_REQUIRED(cef_execute_process, fp_execute_process_t);
  LOAD_REQUIRED(cef_api_hash, fp_api_hash_t);
  LOAD_REQUIRED(cef_initialize, fp_initialize_t);
  LOAD_REQUIRED(cef_shutdown, fp_plain_t);
  LOAD_REQUIRED(cef_id_for_command_id_name, fp_command_id_t);
  LOAD_REQUIRED(cef_do_message_loop_work, fp_plain_t);
  LOAD_REQUIRED(cef_register_scheme_handler_factory, fp_register_scheme_handler_factory_t);
  LOAD_OPTIONAL(cef_browser_host_create_browser_sync, fp_create_browser_sync_t);
  LOAD_REQUIRED(cef_request_context_create_context, fp_create_request_context_t);
  LOAD_REQUIRED(cef_window_create_top_level, fp_create_window_t);
  LOAD_REQUIRED(cef_browser_view_create, fp_create_browser_view_t);
  LOAD_REQUIRED(cef_browser_view_get_for_browser, fp_get_browser_view_t);
  LOAD_REQUIRED(cef_get_xdisplay, void*);
  LOAD_REQUIRED(cef_image_create, void*);
  LOAD_REQUIRED(cef_task_runner_get_for_current_thread, void*);
  p_cef_v8value_create_function = (void*)dlsym(g_cef, "cef_v8_value_create_function");
  p_cef_v8value_create_string = (void*)dlsym(g_cef, "cef_v8_value_create_string");
  p_cef_v8value_create_undefined = (void*)dlsym(g_cef, "cef_v8_value_create_undefined");
  p_cef_v8value_create_int = (void*)dlsym(g_cef, "cef_v8_value_create_int");
  p_cef_v8value_create_double = (void*)dlsym(g_cef, "cef_v8_value_create_double");
  p_cef_v8context_get_current_context = (void*)dlsym(g_cef, "cef_v8_context_get_current_context");
  dlerror();
  p_cef_shared_message_builder_create = (void*)
      dlsym(g_cef, "cef_shared_process_message_builder_create");
  const char* shared_error = dlerror();
  if (shared_error != NULL || !p_cef_shared_message_builder_create) {
    record_loader_error("dlsym", "cef_shared_process_message_builder_create", shared_error);
    return -1001;
  }
  LOAD_REQUIRED(cef_string_userfree_utf16_free, fp_string_userfree_free_t);
  LOAD_REQUIRED(cef_process_message_create, fp_process_message_create_t);
  LOAD_OPTIONAL(cef_display_get_nearest_point, fp_display_nearest_point_t);
  LOAD_OPTIONAL(cef_display_get_primary, fp_display_primary_t);
  LOAD_OPTIONAL(cef_dictionary_value_create, cef_dictionary_value_t* (*)(void));
  LOAD_OPTIONAL(cef_value_create, cef_value_t* (*)(void));
  LOAD_OPTIONAL(cef_request_create, void*);
  LOAD_OPTIONAL(cef_urlrequest_create, void*);
  LOAD_OPTIONAL(cef_post_task, int (*)(cef_thread_id_t, struct _cef_task_t*));
  LOAD_OPTIONAL(cef_post_delayed_task, int (*)(cef_thread_id_t, struct _cef_task_t*, int64_t));
  /* As on Windows (shim_core_optional_windows.c): favicons, the page
   * permission sweep and extension browsers read CEF string lists. */
  LOAD_OPTIONAL(cef_string_list_alloc, fp_string_list_alloc_t);
  LOAD_OPTIONAL(cef_string_list_append, fp_string_list_append_t);
  LOAD_OPTIONAL(cef_string_list_free, fp_string_list_free_t);
  LOAD_OPTIONAL(cef_string_list_size, fp_string_list_size_t);
  LOAD_OPTIONAL(cef_string_list_value, fp_string_list_value_t);
  if (!p_cef_api_hash || !p_cef_execute_process || !p_cef_initialize || !p_cef_shutdown || !p_cef_id_for_command_id_name ||
      !p_cef_do_message_loop_work || !p_cef_register_scheme_handler_factory ||
      !p_cef_request_context_create_context || !p_cef_window_create_top_level ||
      !p_cef_browser_view_create || !p_cef_browser_view_get_for_browser ||
      !p_cef_get_xdisplay || !p_cef_task_runner_get_for_current_thread ||
      !p_cef_v8value_create_function || !p_cef_v8value_create_string ||
      !p_cef_v8value_create_undefined || !p_cef_v8context_get_current_context ||
      !p_cef_shared_message_builder_create || !p_cef_string_userfree_utf16_free ||
      !p_cef_process_message_create) {
    record_loader_error("resolve", "required CEF symbol", "missing");
    return -1001;
  }
  return 0;
}

int shim_verify_cef_api_hash(void) {
  const char* actual = p_cef_api_hash ? p_cef_api_hash(CEF_API_VERSION, 0) : NULL;
  if (actual == NULL || strcmp(actual, CEF_API_HASH_PLATFORM) != 0) {
    fprintf(stderr, "CEF_API_HASH|version=%d|actual=%s|expected=%s\n",
            CEF_API_VERSION, actual ? actual : "<null>", CEF_API_HASH_PLATFORM);
    return 0;
  }
  return 1;
}

static int read_process_args(void) {
  FILE* f = fopen("/proc/self/cmdline", "rb");
  if (!f) { g_last_error = (unsigned int)errno; return 0; }
  size_t used = fread(g_args, 1, sizeof(g_args), f);
  int failed = ferror(f) || used == sizeof(g_args);
  fclose(f);
  if (failed || used == 0) return 0;
  g_argc = 0;
  size_t i = 0;
  while (i < used && g_argc < (int)(sizeof(g_argv) / sizeof(g_argv[0]))) {
    g_argv[g_argc++] = &g_args[i];
    while (i < used && g_args[i] != 0) i++;
    if (i == used) return 0;
    i++;
  }
  return g_argc > 0;
}

static int helper_process(void) {
  for (int i = 1; i < g_argc; ++i)
    if (strncmp(g_argv[i], "--type=", 7) == 0) return 1;
  return 0;
}

int shim_bootstrap(const unsigned short* release_dir, int dir_len) {
  int rc = load_cef(release_dir, dir_len);
  if (rc != 0) return rc;
  if (!shim_verify_cef_api_hash()) return -1004;
  if (!read_process_args()) return -1004;
  g_app = (cef_app_t*)shim_rc_new(sizeof(*g_app));
  if (g_app == NULL) return -1003;
  g_app->get_browser_process_handler = shim_app_get_browser_process_handler;
  g_app->get_render_process_handler = shim_read_get_render_process_handler;
  g_app->on_register_custom_schemes = shim_home_on_register_custom_schemes;
  g_app->on_before_command_line_processing = shim_app_on_before_command_line_processing;
  if (!helper_process()) return -1;
  (void)shim_rtc_shared_open(getenv(SHIM_RTC_SWITCH));
  cef_main_args_t args;
  memset(&args, 0, sizeof(args));
  args.argc = g_argc; args.argv = g_argv;
  g_app->base.add_ref(&g_app->base);
  return p_cef_execute_process(&args, g_app, NULL);
}

static int set_utf8_path(cef_string_t* target, const char* path) {
  unsigned short wide[4096];
  int len = shim_utf8_to_utf16(path, wide, (int)(sizeof(wide) / sizeof(wide[0])));
  if (len < 0) return 0;
  typedef int (*set_fn)(const unsigned short*, size_t, cef_string_t*, int);
  set_fn set = (set_fn)dlsym(g_cef, "cef_string_utf16_set");
  return set != NULL && set(wide, (size_t)len, target, 1);
}

int shim_start(const unsigned short* content, int content_len,
               const unsigned short* root, int root_len,
               const unsigned short* shell, int shell_len,
               const unsigned short* log_file, int log_len) {
  if (!p_cef_initialize || !p_cef_shutdown || !p_cef_id_for_command_id_name || !g_argc || !g_argv[0]) return -1001;
  cef_settings_t settings;
  cef_main_args_t args;
  char executable[4096];
  ssize_t n = readlink("/proc/self/exe", executable, sizeof(executable) - 1);
  if (n <= 0 || (size_t)n >= sizeof(executable) - 1) return -5;
  executable[n] = 0;
  memset(&settings, 0, sizeof(settings));
  settings.size = sizeof(settings);
  /* Linux sandbox remains enabled; a missing host sandbox is a real startup error. */
  settings.log_severity = LOGSEVERITY_WARNING;
  settings.remote_debugging_port = 0;
  settings.windowless_rendering_enabled = 1; /* web_fetch's offscreen browsers need it at init */
  settings.external_message_pump = 1;
  settings.multi_threaded_message_loop = 0;
  /* CEF Chrome bootstrap always persists user preferences. */
  char locales[4352];
  int locales_len = snprintf(locales, sizeof(locales), "%s/locales", g_release_dir);
  if (locales_len < 0 || (size_t)locales_len >= sizeof(locales) ||
      !set_utf8_path(&settings.resources_dir_path, g_release_dir) ||
      !set_utf8_path(&settings.locales_dir_path, locales)) return -5;
  if (!set_utf8_path(&settings.browser_subprocess_path, executable)) return -5;
  shim_set_str(&settings.cache_path, content, content_len);
  shim_set_str(&settings.root_cache_path, root, root_len);
  shim_set_str(&settings.log_file, log_file, log_len);
  shim_branding_settings(&settings);
  args.argc = g_argc; args.argv = g_argv;
  g_app->base.add_ref(&g_app->base);
  shim_signal_capture();
  shim_rtc_shared_create();
  goCefInitializeEntering(shim_lifecycle_epoch);
  int initialized = p_cef_initialize(&args, &settings, g_app, NULL);
  shim_signal_restore();
  shim_signal_onstack();
  if (!initialized) return -2;
  shim_lifecycle_initialized();
  shim_branding_started();
  if (!shim_contexts_start(content, content_len, shell, shell_len)) return -4;
  if (!shim_home_register()) return -3;
  return 0;
}

void shim_do_work(void) { if (p_cef_do_message_loop_work) p_cef_do_message_loop_work(); shim_lifecycle_poll_windows(); }

int shim_signals_replaced(void) { return shim_signal_restored(); }

unsigned long long shim_signals_onstack_added(void) { return shim_signal_onstack_added(); }
