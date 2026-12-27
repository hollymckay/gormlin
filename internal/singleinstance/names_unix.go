//go:build darwin || linux

package singleinstance

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

func unixNames(dataRoot string, create bool) (Names, string, error) {
	root, err := ResolveRoot(dataRoot)
	if err != nil {
		return Names{}, "", err
	}
	// A profile adoption can atomically replace the root directory. Its claim
	// must therefore survive inode replacement and must not create the target.
	// Canonical paths also give an absent root and its later publication one key.
	keyBytes := sha256.Sum256([]byte(root))
	key := hex.EncodeToString(keyBytes[:])
	lockDir := filepath.Join("/tmp", fmt.Sprintf("gormlin-ownership-%d", os.Getuid()))
	if create {
		if err := os.MkdirAll(lockDir, 0o700); err != nil {
			return Names{}, "", fmt.Errorf("singleinstance: create ownership directory: %w", err)
		}
		if err := privateDir(lockDir); err != nil {
			return Names{}, "", err
		}
	}
	lockPath := filepath.Join(lockDir, key+".lock")
	// Keep the existing short socket namespace within sockaddr_un limits.
	socketPath := filepath.Join("/tmp", "gormlin-"+key+".sock")
	return Names{Key: key, Mutex: lockPath, Pipe: socketPath}, root, nil
}

// lockOnlyNames puts the root's lock in lockDir, not /tmp; the lock in the root does not cover a root that does not exist yet.
func lockOnlyNames(dataRoot, lockDir string) (Names, string, error) {
	names, root, err := unixNames(dataRoot, false)
	if err != nil {
		return Names{}, "", err
	}
	// The parent is checked before the folder is made, so a refused claim makes nothing.
	if err := privateDir(filepath.Dir(lockDir)); err != nil {
		return Names{}, "", err
	}
	if err := os.Mkdir(lockDir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return Names{}, "", fmt.Errorf("singleinstance: create ownership directory: %w", err)
	}
	if err := privateDir(lockDir); err != nil {
		return Names{}, "", err
	}
	return Names{Key: names.Key, Mutex: filepath.Join(lockDir, names.Key+".lock")}, root, nil
}

// privateDir refuses anything but a directory, not a symlink, owned by and private to this account.
func privateDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	identity, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || identity.Uid != uint32(os.Getuid()) || info.Mode().Perm()&0o077 != 0 {
		return errors.New("singleinstance: ownership directory must be private and owned by the current user")
	}
	return nil
}

func platformNamesFor(dataRoot string) (Names, bool) {
	names, _, err := unixNames(dataRoot, false)
	if err != nil {
		return Names{}, true
	}
	return names, true
}

func lockRoot(names Names, create bool) (*os.File, bool, error) {
	flags := os.O_RDWR | syscall.O_NOFOLLOW
	if create {
		flags |= os.O_CREATE
	}
	file, err := os.OpenFile(names.Mutex, flags, 0o600)
	if err != nil {
		return nil, false, err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = file.Close()
		return nil, false, fmt.Errorf("singleinstance: ownership lock must be a regular file: %s", names.Mutex)
	}
	err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		return file, true, nil
	}
	_ = file.Close()
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
		return nil, false, nil
	}
	return nil, false, err
}

// removeStaleSocket reports whether a socket was left behind. The caller holds
// the root lock, so a leftover socket means its previous owner exited without
// releasing it: a crash, a kill, or a force quit.
func removeStaleSocket(path string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if info.Mode()&os.ModeSocket == 0 {
		return false, fmt.Errorf("singleinstance: refusing to replace non-socket at %s", path)
	}
	return true, os.Remove(path)
}
