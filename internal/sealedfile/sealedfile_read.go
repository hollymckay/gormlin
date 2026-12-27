// Package sealedfile keeps one small file encrypted at rest. The AES-256-GCM
// key is 32 random bytes held by internal/secretstore (DPAPI or the OS
// keychain). Unlike the secret store's own callers, a sealed file never falls
// back to a plaintext key: when the store cannot protect the key, Open fails
// with the cause.
//
// Layout: <dataRoot>/secure/<name>.key holds the protected key wire string;
// <dataRoot>/secure/<name>.sealed holds version byte 1, a 12-byte nonce, then
// the ciphertext, authenticated with AAD "gormlin-sealedfile-v1:"+name.
// <dataRoot>/secure/<name>.removing marks a Remove that has not finished: until
// it is gone, Open finishes the removal and never reads what it marks.
package sealedfile

// sealedfile_read.go covers bounded sealed reads.

import (
	"errors"
	"fmt"
	"io"
	"os"
)

// Read returns the plaintext, os.ErrNotExist when no data file exists, or an
// error when the file is tampered with, sealed under another name, sealed
// under a different key, or larger than a MaxPlaintext seal.
func (f *File) Read() ([]byte, error) {
	return f.ReadMax(MaxPlaintext)
}

// ReadMax is Read for a plaintext of at most limit bytes (MaxPlaintext when
// limit is outside 0..MaxPlaintext); a larger file is refused after reading at
// most one byte past its sealed bound, so its size never sets an allocation.
func (f *File) ReadMax(limit int) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.removed {
		return nil, errRemoved
	}
	if limit < 0 || limit > MaxPlaintext {
		limit = MaxPlaintext
	}
	ns := f.aead.NonceSize()
	sealedMax := int64(1 + ns + limit + f.aead.Overhead())
	file, err := os.Open(f.dataPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, os.ErrNotExist
		}
		return nil, fmt.Errorf("sealedfile: read: %w", err)
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, sealedMax+1))
	if err != nil {
		return nil, fmt.Errorf("sealedfile: read: %w", err)
	}
	if int64(len(raw)) > sealedMax {
		return nil, fmt.Errorf("sealedfile: file exceeds its %d byte bound", sealedMax)
	}
	if len(raw) < 1+ns+f.aead.Overhead() {
		return nil, errors.New("sealedfile: file is truncated")
	}
	if raw[0] != version {
		return nil, fmt.Errorf("sealedfile: unknown version %d", raw[0])
	}
	plain, err := f.aead.Open(nil, raw[1:1+ns], raw[1+ns:], []byte(aadPrefix+f.name))
	if err != nil {
		return nil, errors.New("sealedfile: authentication failed: file was altered, sealed under another name, or the key is wrong")
	}
	return plain, nil
}
