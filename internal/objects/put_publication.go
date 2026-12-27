package objects

// put_publication.go covers object publication rollback.

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
)

// A bounded process-wide table also covers Store copies and streaming puts.
var publicationLocks [256]sync.Mutex

func publicationLock(digest string) *sync.Mutex {
	return &publicationLocks[(digest[0]*17)^digest[1]]
}

func rollbackPublication(path string, linked os.FileInfo) error {
	current, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return rollbackIOFailure(err)
	}
	if linked == nil || !os.SameFile(linked, current) {
		return failure("cleanup", CodeIO, errors.New("object changed before rollback"))
	}
	if err = os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return rollbackIOFailure(err)
	}
	return nil
}

// A rollback error may reach the screenshot refusal receipt; the pathname
// contains the precise digest of pixels that the recipient was refused.
func rollbackIOFailure(err error) error {
	var path *os.PathError
	if errors.As(err, &path) {
		err = path.Err
	}
	return failure("cleanup", CodeIO, err)
}

// Another publisher may have linked the name without flushing it or the newly created store root.
func (s Store) syncPublication(path string) error {
	parent := filepath.Dir(filepath.Clean(s.Root))
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		if err := objectDirSync(dir); err != nil {
			return failure("sync", CodeIO, err)
		}
		if dir == parent {
			return nil
		}
	}
}

var objectDirSync = func(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	dir, err := os.Open(path)
	if err == nil {
		err = dir.Sync()
		if closeErr := dir.Close(); err == nil {
			err = closeErr
		}
	}
	if errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOTSUP) {
		return nil
	}
	return err
}

func writePrepared(ctx context.Context, file *os.File, data []byte, ref Ref) error {
	for len(data) > 0 {
		if err := checkContext(ctx, "put"); err != nil {
			return err
		}
		chunk := min(len(data), 64<<10)
		n, err := file.Write(data[:chunk])
		if err != nil {
			return failure("put", CodeIO, err)
		}
		if n != chunk {
			return failure("put", CodeIO, io.ErrShortWrite)
		}
		data = data[n:]
	}
	if err := file.Sync(); err != nil {
		return failure("sync", CodeIO, err)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return failure("verify", CodeIO, err)
	}
	_, err := readVerified(ctx, file, ref, false, MaxSize)
	return err
}
