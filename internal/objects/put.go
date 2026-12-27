package objects

// put.go covers checked object writes.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
)

func (s Store) Put(ctx context.Context, data []byte, mediaType string) (Ref, error) {
	ref, _, err := s.PutChecked(ctx, data, mediaType, nil, nil)
	return ref, err
}

// PutChecked checks before publication and, if supplied, checks the result
// after publication before another in-process publisher can share its digest.
// created reports whether this call linked the canonical name, even if the
// late check refused and it rolled the name back. An existing name is never
// rolled back. Callbacks must not mutate the object store.
func (s Store) PutChecked(ctx context.Context, data []byte, mediaType string, check func() error,
	after func(Ref) error) (ref Ref, created bool, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err = checkContext(ctx, "put"); err != nil {
		return Ref{}, created, err
	}
	if int64(len(data)) > s.maxSize() {
		return Ref{}, created, failure("put", CodeTooLarge, nil)
	}
	if !validMediaType(mediaType) {
		return Ref{}, created, failure("put", CodeInvalid, nil)
	}
	digest := sha256.Sum256(data)
	ref = Ref{Digest: hex.EncodeToString(digest[:]), MediaType: mediaType, Size: int64(len(data))}
	path, err := s.Path(ref)
	if err != nil {
		return Ref{}, created, err
	}
	lock := publicationLock(ref.Digest)
	lock.Lock()
	defer lock.Unlock()
	var linkedInfo os.FileInfo
	defer func() {
		if created && after != nil && err != nil {
			// No in-process writer can deduplicate to this name before rollback.
			if cleanup := rollbackPublication(path, linkedInfo); cleanup != nil {
				err = errors.Join(err, cleanup)
			}
		}
	}()
	finish := func() (Ref, bool, error) {
		if err := s.syncPublication(path); err != nil {
			return Ref{}, created, err
		}
		if after != nil {
			if err := after(ref); err != nil {
				return Ref{}, created, err
			}
		}
		return ref, created, nil
	}
	if _, err = readPath(ctx, path, ref, false, s.maxSize()); err == nil {
		if check != nil {
			if err = check(); err != nil {
				return Ref{}, created, err
			}
		}
		return finish()
	} else {
		var objectErr *Error
		if !errors.As(err, &objectErr) || objectErr.Code != CodeMissing {
			return Ref{}, created, err
		}
	}
	if err = checkContext(ctx, "put"); err != nil {
		return Ref{}, created, err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return Ref{}, created, failure("put", CodeIO, err)
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".pending-")
	if err != nil {
		return Ref{}, created, failure("put", CodeIO, err)
	}
	tempPath := temp.Name()
	defer func() {
		_ = temp.Close()
		cleanupErr := os.Remove(tempPath)
		if cleanupErr != nil && !errors.Is(cleanupErr, os.ErrNotExist) {
			if err == nil {
				ref, err = Ref{}, failure("cleanup", CodeIO, cleanupErr)
			} else if check != nil {
				// Checked callers may have refused publication for privacy;
				// preserve that reason and report a failed staging cleanup.
				err = errors.Join(err, failure("cleanup", CodeIO, cleanupErr))
			}
		}
	}()
	if err = writePrepared(ctx, temp, data, ref); err != nil {
		return Ref{}, created, err
	}
	if after != nil {
		// Windows can defer file identity for a pathname stat until SameFile.
		// Capture it from the open handle: the staging path is already gone
		// by the time the rollback compares identities.
		linkedInfo, err = temp.Stat()
		if err != nil {
			return Ref{}, created, failure("publish", CodeIO, err)
		}
	}
	if err = temp.Close(); err != nil {
		return Ref{}, created, failure("put", CodeIO, err)
	}
	if err = checkContext(ctx, "publish"); err != nil {
		return Ref{}, created, err
	}
	if check != nil {
		if err = check(); err != nil {
			return Ref{}, created, err
		}
	}
	// Hard-link publication is atomic and cannot replace an existing name on
	// Windows or Unix. Both names are on the same filesystem. Unsupported
	// filesystems fail explicitly; there is no clobbering rename fallback.
	if err = os.Link(tempPath, path); err != nil {
		if errors.Is(err, os.ErrExist) {
			if _, err = readPath(ctx, path, ref, false, s.maxSize()); err == nil {
				return finish()
			}
			return Ref{}, created, err
		}
		return Ref{}, created, failure("publish", CodeIO, err)
	}
	created = true
	if err = checkContext(ctx, "publish"); err != nil {
		return Ref{}, created, err
	}
	return finish()
}

// PutReader stores a bounded stream without retaining it in memory. A caller
// may use it for large user artifacts while ordinary Put stays byte-oriented.
func (s Store) PutReader(ctx context.Context, input io.Reader, mediaType string) (Ref, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !validMediaType(mediaType) {
		return Ref{}, failure("put", CodeInvalid, nil)
	}
	if err := checkContext(ctx, "put"); err != nil {
		return Ref{}, err
	}
	if s.maxSize() <= 0 {
		return Ref{}, failure("put", CodeInvalid, nil)
	}
	if s.Root == "" || !filepath.IsAbs(s.Root) {
		return Ref{}, failure("path", CodeInvalid, nil)
	}
	// Stage once while hashing, then publish the staged file at its digest path.
	tmpDir := filepath.Join(s.Root, ".staging")
	if err := os.MkdirAll(tmpDir, 0700); err != nil {
		return Ref{}, failure("put", CodeIO, err)
	}
	f, err := os.CreateTemp(tmpDir, ".pending-")
	if err != nil {
		return Ref{}, failure("put", CodeIO, err)
	}
	name := f.Name()
	defer os.Remove(name)
	h := sha256.New()
	n, err := io.CopyBuffer(io.MultiWriter(f, h), &contextReader{ctx: ctx, reader: io.LimitReader(input, s.maxSize()+1)}, make([]byte, 64<<10))
	if err != nil {
		_ = f.Close()
		return Ref{}, failure("put", CodeIO, err)
	}
	if n > s.maxSize() {
		_ = f.Close()
		return Ref{}, failure("put", CodeTooLarge, nil)
	}
	if err = f.Sync(); err == nil {
		err = f.Close()
	} else {
		_ = f.Close()
	}
	if err != nil {
		return Ref{}, failure("put", CodeIO, err)
	}
	ref := Ref{Digest: hex.EncodeToString(h.Sum(nil)), MediaType: mediaType, Size: n}
	path, err := s.Path(ref)
	if err != nil {
		return Ref{}, err
	}
	lock := publicationLock(ref.Digest)
	lock.Lock()
	defer lock.Unlock()
	if err = checkContext(ctx, "publish"); err != nil {
		return Ref{}, err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return Ref{}, failure("put", CodeIO, err)
	}
	if err = os.Link(name, path); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return Ref{}, failure("publish", CodeIO, err)
		}
		if _, err = readPath(ctx, path, ref, false, s.maxSize()); err != nil {
			return Ref{}, err
		}
	}
	if err := s.syncPublication(path); err != nil {
		return Ref{}, err
	}
	return ref, nil
}
