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

// sealedfile.go covers sealed file access.

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/jeffpierce/gormlin/internal/secretstore"
)

const (
	// MaxPlaintext is the largest plaintext Write accepts.
	MaxPlaintext = 8 << 20
	version      = 1
	keyLen       = 32
	aadPrefix    = "gormlin-sealedfile-v1:"
)

var nameRe = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)

// File is one sealed file. Its methods may run on any goroutine: a Write publishes under the same lock Remove
// deletes under, so no Write lands after a Remove begins.
type File struct {
	name     string
	dataPath string
	keyPath  string
	markPath string
	wire     string
	aead     cipher.AEAD

	mu      sync.Mutex
	removed bool // set by Remove: the key is gone from disk, so this File may not read or write again
}

// ErrRemovalPending refuses Open while a Remove that did not finish is still marked on disk and cannot be finished
// now. Nothing it marks is read until it is.
var ErrRemovalPending = errors.New("sealedfile: an earlier removal is not finished, so the file is not read")

// The secret store, the file removal and the publish point are seams for tests; production uses the OS.
var (
	protectKey   = secretstore.Protect
	unprotectKey = secretstore.Unprotect
	isProtected  = secretstore.IsProtected
	deleteKey    = secretstore.Delete
	removeFile   = os.Remove
	beforeRename func(path string) // called with the destination just before a write is published
)

// errRemoved refuses use of a File after Remove. Its key no longer exists on
// disk, so a Write would seal data that no later Open could read; the caller
// must Open again, which creates a fresh key.
var errRemoved = errors.New("sealedfile: file was removed; Open it again before reading or writing")

func secretID(name, root string) string {
	sum := sha256.Sum256([]byte(root))
	return "gormlin-sealed:" + name + ":" + hex.EncodeToString(sum[:])[:12]
}

// locate names the secure directory and the files of name under dataRoot.
func locate(dataRoot, name string) (root, dir, dataPath, keyPath, markPath string, err error) {
	if !nameRe.MatchString(name) {
		return "", "", "", "", "", fmt.Errorf("sealedfile: name %q must match [a-z0-9-]{1,40}", name)
	}
	if root, err = filepath.Abs(dataRoot); err != nil {
		return "", "", "", "", "", fmt.Errorf("sealedfile: data root: %w", err)
	}
	root = filepath.Clean(root)
	dir = filepath.Join(root, "secure")
	return root, dir, filepath.Join(dir, name+".sealed"), filepath.Join(dir, name+".key"), filepath.Join(dir, name+".removing"), nil
}

// Present reports whether name's data file, key file or an unfinished removal is
// on disk, creating nothing, so a caller can skip Open (which creates a key) when
// nothing exists.
func Present(dataRoot, name string) (bool, error) {
	_, _, dataPath, keyPath, markPath, err := locate(dataRoot, name)
	if err != nil {
		return false, err
	}
	for _, p := range []string{dataPath, keyPath, markPath} {
		if _, err := os.Stat(p); err == nil {
			return true, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return false, fmt.Errorf("sealedfile: stat: %w", err)
		}
	}
	return false, nil
}

// Open loads or creates the key for name under dataRoot. An error means the
// file cannot be used safely; it names the cause and never falls back.
func Open(dataRoot, name string) (*File, error) {
	root, dir, dataPath, keyPath, markPath, err := locate(dataRoot, name)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("sealedfile: create secure directory: %w", err)
	}
	if _, err := os.Stat(markPath); err == nil {
		if err := finishRemoval(dataPath, keyPath, markPath, ""); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrRemovalPending, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: %v", ErrRemovalPending, err)
	}
	f := &File{name: name, dataPath: dataPath, keyPath: keyPath, markPath: markPath}
	key, err := f.loadOrCreateKey(secretID(name, root))
	if err != nil {
		return nil, err
	}
	if err := f.seal(key); err != nil {
		return nil, err
	}
	return f, nil
}

func (f *File) seal(key []byte) error {
	block, err := aes.NewCipher(key)
	if err != nil {
		return fmt.Errorf("sealedfile: cipher: %w", err)
	}
	if f.aead, err = cipher.NewGCM(block); err != nil {
		return fmt.Errorf("sealedfile: gcm: %w", err)
	}
	return nil
}

func (f *File) loadOrCreateKey(id string) ([]byte, error) {
	raw, err := os.ReadFile(f.keyPath)
	switch {
	case err == nil:
		wire := strings.TrimSpace(string(raw))
		if !isProtected(wire) {
			return nil, errors.New("sealedfile: key file is not protected by the OS secret store; refusing plaintext key")
		}
		key, protected, err := unprotectKey(wire)
		if err != nil {
			return nil, fmt.Errorf("sealedfile: secret store could not open the key: %w", err)
		}
		if !protected || len(key) != keyLen {
			return nil, errors.New("sealedfile: key file does not hold a 32-byte protected key")
		}
		f.wire = wire
		return key, nil
	case !errors.Is(err, os.ErrNotExist):
		return nil, fmt.Errorf("sealedfile: read key file: %w", err)
	}
	key := make([]byte, keyLen)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("sealedfile: generate key: %w", err)
	}
	wire, err := protectKey(id, key)
	if err != nil {
		return nil, fmt.Errorf("sealedfile: OS secret store unavailable: %w", err)
	}
	if !isProtected(wire) {
		return nil, errors.New("sealedfile: secret store returned an unprotected key; refusing")
	}
	if err := atomicWrite(f.keyPath, []byte(wire)); err != nil {
		return nil, fmt.Errorf("sealedfile: write key file: %w", err)
	}
	f.wire = wire
	return key, nil
}

// Write replaces the sealed file with plain atomically. It publishes under the lock Remove holds, so it is
// refused, never landed, once a Remove has begun.
func (f *File) Write(plain []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.removed {
		return errRemoved
	}
	if len(plain) > MaxPlaintext {
		return fmt.Errorf("sealedfile: plaintext of %d bytes exceeds the %d byte (8 MiB) bound", len(plain), MaxPlaintext)
	}
	nonce := make([]byte, f.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return fmt.Errorf("sealedfile: nonce: %w", err)
	}
	out := make([]byte, 0, 1+len(nonce)+len(plain)+f.aead.Overhead())
	out = append(out, version)
	out = append(out, nonce...)
	out = f.aead.Seal(out, nonce, plain, []byte(aadPrefix+f.name))
	if err := atomicWrite(f.dataPath, out); err != nil {
		return fmt.Errorf("sealedfile: write: %w", err)
	}
	return nil
}

func atomicWrite(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	fail := func(err error) error {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return fail(err)
	}
	if err := tmp.Sync(); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if beforeRename != nil {
		beforeRename(path)
	}
	if err := os.Rename(name, path); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}
