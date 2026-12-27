package objects

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestReplayGuardRefValidationAndCancelledPublication(t *testing.T) {
	store := Store{Root: filepath.Join(t.TempDir(), "objects")}
	ref := Ref{Digest: strings.Repeat("a", 64), MediaType: "image/png", Size: 4}
	_, err := store.Read(context.Background(), ref)
	assertCode(t, err, CodeMissing)
	for _, mime := range []string{"", "Image/PNG", "image/png ", "image/png; charset=utf-8", "image/*"} {
		_, err := store.Put(context.Background(), []byte("test"), mime)
		assertCode(t, err, CodeInvalid)
	}
	invalid := ref
	invalid.Digest = "../" + invalid.Digest
	if _, err := store.Path(invalid); err == nil || store.URI(invalid) != "" {
		t.Fatal("invalid digest accepted")
	}
	oversize := ref
	oversize.Size = MaxSize + 1
	_, err = store.Read(context.Background(), oversize)
	assertCode(t, err, CodeTooLarge)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	returned, err := store.Put(ctx, []byte("test"), "image/png")
	assertCode(t, err, CodeCancelled)
	if returned != (Ref{}) || !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled put lost cause or returned reference")
	}
	if _, err := os.Stat(store.Root); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("invalid/cancelled writes created store")
	}

	// Neither a fresh nor a shared name can be acknowledged before its ancestors are durable.
	original := objectDirSync
	t.Cleanup(func() { objectDirSync = original })
	for _, data := range []string{"stream", "checked"} {
		sum := sha256.Sum256([]byte(data))
		ref := Ref{Digest: hex.EncodeToString(sum[:]), MediaType: "image/png", Size: int64(len(data))}
		path, err := store.Path(ref)
		if err != nil {
			t.Fatal(err)
		}
		leaf := filepath.Dir(path)
		want := []string{leaf, filepath.Dir(leaf), filepath.Join(store.Root, "sha256"), store.Root, filepath.Dir(store.Root)}
		var dirs []string
		objectDirSync = func(dir string) error {
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("sync before link: %v", err)
			}
			dirs = append(dirs, dir)
			if dir == filepath.Dir(store.Root) {
				return os.ErrPermission
			}
			return nil
		}
		for _, dedup := range []bool{false, true} {
			dirs = nil
			var got Ref
			if data == "stream" {
				got, err = store.PutReader(t.Context(), strings.NewReader(data), ref.MediaType)
			} else {
				got, _, err = store.PutChecked(t.Context(), []byte(data), ref.MediaType, nil, nil)
			}
			var failure *Error
			if !errors.As(err, &failure) || failure.Op != "sync" || failure.Code != CodeIO || got != (Ref{}) {
				t.Errorf("%s dedup=%t: want sync IO failure without reference, got %v", data, dedup, err)
			}
			if !slices.Equal(dirs, want) {
				t.Errorf("%s dedup=%t: synced %v, want %v", data, dedup, dirs, want)
			}
		}
	}
}

func assertCode(t *testing.T, err error, code string) {
	t.Helper()
	var objectErr *Error
	if !errors.As(err, &objectErr) || objectErr.Code != code {
		t.Fatalf("wanted code %s, got %v", code, err)
	}
}
