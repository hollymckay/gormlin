package sealedfile

import (
	"crypto/rand"
	"errors"
	"os"
	"testing"
)

// Class 6: a caller key must not reopen data left by an interrupted removal.
func TestReplayGuardCallerKeyRemoval(t *testing.T) {
	root := t.TempDir()
	key := make([]byte, 32)
	rand.Read(key)
	open := func() *File {
		f, err := OpenKey(root, "test", key)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	f := open()
	if err := f.Write([]byte("example")); err != nil {
		t.Fatal(err)
	}
	if got, err := f.Read(); err != nil || string(got) != "example" {
		t.Fatalf("read before removal: %v", err)
	}
	if err := os.WriteFile(f.markPath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	reopened := open()
	if _, err := reopened.ReadMax(7); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("marked data survived: %v", err)
	}
	if err := reopened.Remove(); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.Read(); !errors.Is(err, errRemoved) {
		t.Fatalf("removed handle still usable: %v", err)
	}
}
