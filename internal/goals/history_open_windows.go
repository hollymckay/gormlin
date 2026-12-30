//go:build windows

package goals

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

func openHistory(path string) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_SEQUENTIAL_SCAN, 0)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return nil, os.ErrNotExist
		}
		return nil, err
	}
	return os.NewFile(uintptr(handle), path), nil
}

// Ordinary Windows replacement can fail while even a delete-sharing page
// still reads the destination. FileRenameInformationEx with POSIX semantics
// leaves the open handles on the old file (internal/tools/renameOpen).
func replaceHistory(tmp, path string) error {
	name, err := windows.UTF16PtrFromString(tmp)
	if err != nil {
		return err
	}
	f, err := windows.CreateFile(name, windows.DELETE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(f)
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	units, err := windows.UTF16FromString(filepath.Base(path))
	if err != nil {
		return err
	}
	units = units[:len(units)-1]
	// FILE_RENAME_INFORMATION on Windows x64: flags, aligned directory
	// handle, length in bytes, then the UTF-16 leaf name without a NUL.
	buf := make([]byte, max(24, 20+2*len(units)))
	binary.LittleEndian.PutUint32(buf, windows.FILE_RENAME_REPLACE_IF_EXISTS|windows.FILE_RENAME_POSIX_SEMANTICS)
	binary.LittleEndian.PutUint64(buf[8:], uint64(dir.Fd()))
	binary.LittleEndian.PutUint32(buf[16:], uint32(2*len(units)))
	for i, u := range units {
		binary.LittleEndian.PutUint16(buf[20+2*i:], u)
	}
	const fileRenameInformationEx = 65
	var status windows.IO_STATUS_BLOCK
	if err := windows.NtSetInformationFile(f, &status, &buf[0], uint32(len(buf)), fileRenameInformationEx); err != nil {
		return &os.LinkError{Op: "replace goal history", Old: tmp, New: path, Err: err}
	}
	return nil
}
