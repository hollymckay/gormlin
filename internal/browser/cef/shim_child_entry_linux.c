//go:build linux

#include "shim.h"

#include <dirent.h>
#include <errno.h>
#include <fcntl.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

#define CHILD_ARG_BYTES (256 * 1024)
#define CHILD_PATH_BYTES 4096
#define CHILD_PATH_UNITS 2001
#define CHILD_TYPE_BYTES 64

extern int shim_utf8_to_utf16(const char*, unsigned short*, int);
extern unsigned int shim_last_error(void);
extern const char* shim_loader_error_detail(void);

static int child_arguments(char* data, size_t cap, int* has_type,
                           char type[CHILD_TYPE_BYTES],
                           const char** log_file) {
  int fd = open("/proc/self/cmdline", O_RDONLY | O_CLOEXEC);
  ssize_t n;
  size_t pos = 0;
  int first = 1, bad_type = 0;
  *has_type = 0;
  type[0] = 0;
  *log_file = NULL;
  if (fd < 0) return 0;
  n = read(fd, data, cap);
  close(fd);
  if (n <= 0 || (size_t)n == cap) return 0;
  while (pos < (size_t)n) {
    size_t start = pos, len;
    while (pos < (size_t)n && data[pos] != 0) pos++;
    if (pos == (size_t)n) return 0;
    len = pos - start;
    data[pos++] = 0;
    if (!first) {
      const char* arg = data + start;
      if (strcmp(arg, "--computer-use-worker") == 0 ||
          strcmp(arg, "--internal-browser-capture-worker") == 0 ||
          strcmp(arg, "--gormlin-job-guard") == 0)
        return 0;
      if (len > 11 && memcmp(arg, "--log-file=", 11) == 0) *log_file = arg + 11;
      if (len > 7 && memcmp(arg, "--type=", 7) == 0) {
        size_t i, count = len - 7;
        *has_type = 1;
        if (count >= CHILD_TYPE_BYTES) { bad_type = 1; count = 0; }
        for (i = 0; i < count; i++) {
          unsigned char c = (unsigned char)arg[7 + i];
          if (!((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
                (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.')) {
            bad_type = 1;
            break;
          }
          type[i] = (char)c;
        }
        type[i] = 0;
      }
    }
    first = 0;
  }
  if (bad_type) return 2;
  return *has_type ? 1 : 0;
}

static int selected_cef_dir(char out[CHILD_PATH_BYTES]) {
  const char* override = getenv("GORMLIN_CEF_DIR");
  if (override != NULL && override[0] != 0) {
    size_t n = strlen(override);
    if (n >= CHILD_PATH_BYTES) return 0;
    memcpy(out, override, n + 1);
    return 1;
  }
  char executable[CHILD_PATH_BYTES];
  ssize_t n = readlink("/proc/self/exe", executable, sizeof(executable) - 1);
  if (n <= 0 || (size_t)n >= sizeof(executable) - 1) return 0;
  executable[n] = 0;
  char* slash = strrchr(executable, '/');
  if (slash == NULL) return 0;
  int root = slash == executable;
  if (root) slash[1] = 0;
  else *slash = 0;
  int written = snprintf(out, CHILD_PATH_BYTES, "%s%scef", executable,
                         root ? "" : "/");
  return written > 0 && written < CHILD_PATH_BYTES;
}

static int task_count(void) {
  DIR* tasks = opendir("/proc/self/task");
  struct dirent* entry;
  int count = 0;
  if (tasks == NULL) return -1;
  while ((entry = readdir(tasks)) != NULL) {
    if (entry->d_name[0] == '.') continue;
    if (++count > 4096) { count = -2; break; }
  }
  closedir(tasks);
  return count;
}

static int is_static_tls_failure(int rc) {
  const char* detail = shim_loader_error_detail();
  return rc == -1000 && detail != NULL &&
         strstr(detail, "cannot allocate memory in static TLS block") != NULL;
}

static void printable(const char* detail, char* safe, size_t cap) {
  size_t i = 0;
  if (detail != NULL) {
    while (detail[i] != 0 && i + 1 < cap) {
      unsigned char c = (unsigned char)detail[i];
      safe[i] = (c >= 32 && c <= 126 && c != '"' && c != '\\')
                    ? (char)c : '?';
      i++;
    }
  }
  safe[i] = 0;
}

static void report_child(const char* action, const char* type, int threads,
                         const char* result, unsigned int native_error,
                         const char* detail) {
  char safe[320];
  printable(detail, safe, sizeof(safe));
  fprintf(stderr,
      "gormlin: stage=cef-child-entry action=%s type=%s pid=%ld threads_before=%d result=%s native_error=%u cause=\"%s\"\n",
      action, type, (long)getpid(), threads, result, native_error, safe);
  fflush(stderr);
}

/* Ends a child that cannot start, with the receipt and exit status
 * cmd/gormlin/cefchild.go gives on the other platforms: one line to stderr and
 * to the --log-file (cef.log), and the status the host names
 * helper_bootstrap_failed. */
static void fail_child(const char* log_file, const char* stage, int rc,
                       const char* detail) {
  char safe[1024], line[1280];
  printable(detail, safe, sizeof(safe));
  int n = snprintf(line, sizeof(line),
                   "CEF_SANDBOX|child|outcome=refused|cause=child_bootstrap_failed|"
                   "stage=%s|pid=%ld|error=cef:%d %s\n",
                   stage, (long)getpid(), rc, safe);
  fputs(line, stderr);
  if (log_file != NULL) {
    int fd = open(log_file, O_WRONLY | O_APPEND | O_CREAT | O_CLOEXEC, 0600);
    if (fd < 0 || write(fd, line, (size_t)n) != n)
      fprintf(stderr, "CEF_SANDBOX|child|log_unavailable|path=%s|errno=%d\n",
              log_file, errno);
  }
  fflush(stderr);
  _exit(SHIM_HELPER_EXIT_BOOTSTRAP_FAILED);
}

static void run_native_child(void) {
  char args[CHILD_ARG_BYTES], type[CHILD_TYPE_BYTES];
  char dir[CHILD_PATH_BYTES];
  unsigned short wide[CHILD_PATH_UNITS];
  const char* log_file;
  int has_type;
  int found = child_arguments(args, sizeof(args), &has_type, type, &log_file);
  if (found == 0 || !has_type) return;
  int thread_count = task_count();
  if (found != 1 || type[0] == 0)
    fail_child(log_file, "type", -1004, "invalid or oversized child process type");
  if (!selected_cef_dir(dir))
    fail_child(log_file, "release_dir", -1002,
               "selected CEF release directory unavailable or too long");
  int units = shim_utf8_to_utf16(dir, wide, CHILD_PATH_UNITS);
  if (units <= 0 || units >= CHILD_PATH_UNITS)
    fail_child(log_file, "release_dir", -1002,
               "selected CEF release directory is not valid bounded UTF-8");
  report_child("enter", type, thread_count, "started", 0, "");
  int rc = shim_bootstrap(wide, units);
  const char* detail = shim_loader_error_detail();
  char result[24];
  snprintf(result, sizeof(result), "cef:%d", rc);
  report_child("complete", type, thread_count, result, shim_last_error(), detail);
  if (rc >= 0) _exit(rc);
  if (is_static_tls_failure(rc) &&
      getenv("_GORMLIN_CEF_TLS_RETRY") == NULL)
    return;
  fail_child(log_file, "bootstrap", rc, detail);
}

__attribute__((constructor)) static void shim_linux_child_entry(void) {
  run_native_child();
}
