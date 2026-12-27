package sealedfile

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

// Remove deletes the data file and key file and any keychain item. Missing
// files are not an error. No Write publishes once it begins, and the File may
// not be used after it, even when it fails.
//
// A mark goes down first and comes up last. When a deletion fails, the mark
// stays, and every later Open finishes the removal before it reads anything,
// or refuses with ErrRemovalPending. The key goes before the data: without it
// the data can never be read again.
func (f *File) Remove() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = true
	if err := finishRemoval(f.dataPath, f.keyPath, f.markPath, f.wire); err != nil {
		return fmt.Errorf("sealedfile: remove: %w", err)
	}
	return nil
}

// Discard removes name under dataRoot without opening it: it needs neither the key nor the OS secret store to say
// the file must go. The removal mark is written first and durably, so even when the secret store or a file removal
// fails, every later Open finishes the removal before it reads anything, or refuses with ErrRemovalPending, across
// restarts. With nothing on disk it writes nothing. An error says the removal did not finish; whether the intent is
// on disk is then MarkedForRemoval's to say.
func Discard(dataRoot, name string) error {
	_, dir, dataPath, keyPath, markPath, err := locate(dataRoot, name)
	if err != nil {
		return err
	}
	present, err := Present(dataRoot, name)
	if err != nil {
		// Unknown is not absent: mark it anyway.
		present = true
	}
	if !present {
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("sealedfile: discard: secure directory: %w", err)
	}
	if err := finishRemoval(dataPath, keyPath, markPath, ""); err != nil {
		return fmt.Errorf("sealedfile: discard: %w", err)
	}
	return nil
}

// MarkedForRemoval reports whether an unfinished removal of name is marked on disk.
func MarkedForRemoval(dataRoot, name string) bool {
	_, _, _, _, markPath, err := locate(dataRoot, name)
	if err != nil {
		return false
	}
	_, err = os.Stat(markPath)
	return err == nil
}

// finishRemoval deletes the key file, the data file and the keychain item (wire, or the key file's own when wire
// is "", or the one an earlier attempt kept in the mark), under a mark that comes up only once all of them are gone.
func finishRemoval(dataPath, keyPath, markPath, wire string) error {
	var errs []error
	if wire == "" && keyPath != "" {
		if raw, err := os.ReadFile(keyPath); err == nil {
			wire = strings.TrimSpace(string(raw))
		} else if raw, err := os.ReadFile(markPath); err == nil {
			// An earlier attempt removed the key file but not the secret-store item: the mark kept its wire.
			wire = strings.TrimSpace(string(raw))
		}
	}
	// The mark goes down before anything is removed, and keeps the key's wire (already protected by the secret
	// store, so it reveals nothing) so a later attempt can still delete the secret-store item.
	markErr := atomicWrite(markPath, []byte(wire))
	for _, p := range []string{keyPath, dataPath} {
		if p == "" {
			continue
		}
		if err := removeFile(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	if wire != "" && isProtected(wire) {
		if err := deleteKey(wire); err != nil {
			errs = append(errs, fmt.Errorf("secret store: %w", err))
		}
	}
	if len(errs) > 0 {
		if markErr != nil {
			errs = append(errs, fmt.Errorf("the unfinished removal could not be marked on disk: %w", markErr))
		}
		return errors.Join(errs...)
	}
	// Everything the mark guards is gone. A mark that stays only makes the next Open look again.
	_ = removeFile(markPath)
	return nil
}

// atomicWrite replaces path via a temp file in the same directory, fsync, rename.
