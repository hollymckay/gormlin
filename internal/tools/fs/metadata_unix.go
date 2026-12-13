//go:build linux

package fs

import (
	"errors"
	"os"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// preserveMetadata copies owner and extended attributes (including ACLs) from
// the file being replaced to the private stage. Every value is read through one
// descriptor of the source and written through one descriptor of the stage: the
// earlier path-based Listxattr/Getxattr pair could list one file and read
// another if the source was swapped in between. O_NOFOLLOW and O_NONBLOCK keep
// a source swapped for a symlink or FIFO from redirecting or blocking the open;
// the caller's pre-publication check then refuses that swap. If metadata cannot
// be copied, retain the original file rather than silently weakening it.
func preserveMetadata(source, stage string, _ os.FileInfo) error {
	src, err := os.OpenFile(source, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(stage, os.O_WRONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer dst.Close()
	var from, to unix.Stat_t
	if err := unix.Fstat(int(src.Fd()), &from); err != nil {
		return err
	}
	if err := unix.Fstat(int(dst.Fd()), &to); err != nil {
		return err
	}
	if from.Uid != to.Uid || from.Gid != to.Gid {
		if err := unix.Fchown(int(dst.Fd()), int(from.Uid), int(from.Gid)); err != nil {
			return err
		}
	}
	n, err := unix.Flistxattr(int(src.Fd()), nil)
	if errors.Is(err, unix.ENOTSUP) {
		return nil
	}
	if err != nil {
		return err
	}
	names := make([]byte, n)
	n, err = unix.Flistxattr(int(src.Fd()), names)
	if err != nil {
		return err
	}
	sourceNames := strings.Split(string(names[:n]), "\x00")
	wanted := make(map[string]bool)
	for _, name := range sourceNames {
		wanted[name] = true
	}
	stageSize, err := unix.Flistxattr(int(dst.Fd()), nil)
	if err != nil {
		return err
	}
	stageNames := make([]byte, stageSize)
	stageSize, err = unix.Flistxattr(int(dst.Fd()), stageNames)
	if err != nil {
		return err
	}
	for _, name := range strings.Split(string(stageNames[:stageSize]), "\x00") {
		if name != "" && !wanted[name] {
			if err := unix.Fremovexattr(int(dst.Fd()), name); err != nil {
				return err
			}
		}
	}
	for _, name := range sourceNames {
		if name == "" {
			continue
		}
		size, err := unix.Fgetxattr(int(src.Fd()), name, nil)
		if err != nil {
			return err
		}
		data := make([]byte, size)
		size, err = unix.Fgetxattr(int(src.Fd()), name, data)
		if err != nil {
			return err
		}
		if err := unix.Fsetxattr(int(dst.Fd()), name, data[:size], 0); err != nil {
			return err
		}
	}
	return nil
}
