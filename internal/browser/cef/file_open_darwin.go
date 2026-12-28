//go:build darwin

package cef

/*
#include <fcntl.h>
#include <stdlib.h>
#include <string.h>
#include <sys/param.h>
#include <unistd.h>

static int file_open_here(const char* path) {
	char wanted[PATH_MAX], held[MAXPATHLEN];
	if (realpath(path, wanted) == NULL) return 0;
	int count = getdtablesize();
	for (int fd = 0; fd < count; fd++)
		if (fcntl(fd, F_GETPATH, held) == 0 && strcmp(held, wanted) == 0) return 1;
	return 0;
}
*/
import "C"

import "unsafe"

// FileOpenHere tells whether this process, which is the browser process too,
// holds the file at path open.
func FileOpenHere(path string) bool {
	text := C.CString(path)
	defer C.free(unsafe.Pointer(text))
	return C.file_open_here(text) != 0
}
