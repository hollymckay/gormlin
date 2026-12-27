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

// sealedfile_caller.go covers opening a caller-keyed file.

import (
	"errors"
	"fmt"
	"os"
)

// OpenKey is name's sealed file under dataRoot with the caller's 32-byte key: it
// reads and writes no key file and asks no secret store.
func OpenKey(dataRoot, name string, key []byte) (*File, error) {
	_, dir, dataPath, _, markPath, err := locate(dataRoot, name)
	if err != nil {
		return nil, err
	}
	if len(key) != keyLen {
		return nil, errors.New("sealedfile: the key must be 32 bytes")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("sealedfile: create secure directory: %w", err)
	}
	if _, err := os.Stat(markPath); err == nil {
		if err := finishRemoval(dataPath, "", markPath, ""); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrRemovalPending, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: %v", ErrRemovalPending, err)
	}
	f := &File{name: name, dataPath: dataPath, markPath: markPath}
	if err := f.seal(key); err != nil {
		return nil, err
	}
	return f, nil
}
