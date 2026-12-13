//go:build linux

package fs

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// Metadata is read through one descriptor of the source: the stage receives the
// source's user xattr, loses one the source does not have, and a source swapped
// for a symlink is refused instead of followed.
func TestPreserveMetadataReadsOneDescriptor(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	stage := filepath.Join(dir, "stage")
	if err := os.WriteFile(source, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stage, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := unix.Setxattr(source, "user.gormlin", []byte("kept"), 0); err != nil {
		t.Skipf("xattrs unavailable on this filesystem: %v", err)
	}
	if err := unix.Setxattr(stage, "user.stale", []byte("drop"), 0); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := preserveMetadata(source, stage, info); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 32)
	n, err := unix.Getxattr(stage, "user.gormlin", buf)
	if err != nil || string(buf[:n]) != "kept" {
		t.Fatalf("copied xattr = %q, %v", buf[:n], err)
	}
	if _, err := unix.Getxattr(stage, "user.stale", buf); !errors.Is(err, unix.ENODATA) {
		t.Fatalf("stage xattr the source lacks survived: %v", err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(source, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := preserveMetadata(link, stage, info); !errors.Is(err, syscall.ELOOP) {
		t.Fatalf("symlink source = %v, want ELOOP", err)
	}
}
