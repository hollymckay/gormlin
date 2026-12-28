//go:build windows || darwin

package credentialauthority

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/siwc"
)

// These run against the platform's own store: the login Keychain on a Mac, DPAPI
// on Windows. Linux CI has no Secret Service.

// bigSession is the size of a real one: about 3,800 bytes was measured, and more is allowed.
func bigSession(size int) siwc.Session {
	return siwc.Session{ClientID: "client", Subject: "subject", AccessToken: strings.Repeat("a", size/2), RefreshToken: "refresh",
		IDToken: strings.Repeat("i", size/2), ExpiresAt: time.Now().Add(time.Hour).UTC().Truncate(time.Second), Scopes: []string{"chatgpt.tokens.use.direct"}}
}

func openStore(t *testing.T, root string) *SIWCStore {
	t.Helper()
	h, err := homes.Open(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	return NewSIWCStore(h)
}

// gormlin_bugs:824: the session of a finished ChatGPT sign-in is saved and read back.
func TestChatGPTSessionIsSavedAndReplaced(t *testing.T) {
	store := openStore(t, t.TempDir())
	t.Cleanup(func() { siwcSignIn = siwc.SignIn; _ = store.Remove(context.Background(), "source") })
	for _, size := range []int{3800, 12000} {
		want := bigSession(size)
		siwcSignIn = func(context.Context, string, *siwc.Session, func(string) error) (siwc.Session, error) {
			return want, nil
		}
		if err := store.SignIn(t.Context(), "source", func(string) error { return nil }); err != nil {
			t.Fatalf("%d bytes: sign in: %v", size, err)
		}
		got, err := store.Load(t.Context(), "source")
		if err != nil || got.AccessToken != want.AccessToken || got.IDToken != want.IDToken || !got.CanUseDirect() {
			t.Fatalf("%d bytes: the saved session did not come back whole: %v", size, err)
		}
	}
}

// A sign-in without plan access is refused before it can replace the session that works.
func TestSignInWithoutPlanAccessKeepsTheSavedSession(t *testing.T) {
	store := openStore(t, t.TempDir())
	t.Cleanup(func() { siwcSignIn = siwc.SignIn; _ = store.Remove(context.Background(), "source") })
	result := bigSession(3800)
	siwcSignIn = func(context.Context, string, *siwc.Session, func(string) error) (siwc.Session, error) {
		return result, nil
	}
	open := func(string) error { return nil }
	if err := store.SignIn(t.Context(), "source", open); err != nil {
		t.Fatal(err)
	}
	result.Scopes, result.RefreshToken = nil, "no plan"
	if err := store.SignIn(t.Context(), "source", open); !errors.Is(err, ErrSIWCPlanAccess) {
		t.Fatalf("a sign-in without plan access ended with %v", err)
	}
	if got, err := store.Load(t.Context(), "source"); err != nil || got.RefreshToken != "refresh" {
		t.Fatalf("the working session is gone: %v", err)
	}
}

// Two sign-ins for a source that had none: the second must not put another ChatGPT account under the first one's name.
func TestSecondSignInCannotSwitchTheAccount(t *testing.T) {
	store := openStore(t, t.TempDir())
	t.Cleanup(func() { siwcSignIn = siwc.SignIn; _ = store.Remove(context.Background(), "source") })
	first, other := bigSession(3800), bigSession(3800)
	other.Subject = "someone else"
	if err := store.saveSignIn(t.Context(), "source", nil, first); err != nil {
		t.Fatal(err)
	}
	if err := store.saveSignIn(t.Context(), "source", nil, other); err == nil {
		t.Fatal("another account replaced the saved one")
	}
	if got, err := store.Load(t.Context(), "source"); err != nil || got.Subject != first.Subject {
		t.Fatalf("the first account's session is gone: %v", err)
	}
}

// An attempt that ends its exchange after a newer one has saved must not replace the newer session.
func TestEndedSignInNeverReplacesANewerOne(t *testing.T) {
	store := openStore(t, t.TempDir())
	t.Cleanup(func() { siwcSignIn = siwc.SignIn; _ = store.Remove(context.Background(), "source") })
	newer := bigSession(3800)
	newer.RefreshToken = "newer"
	siwcSignIn = func(context.Context, string, *siwc.Session, func(string) error) (siwc.Session, error) {
		// While the older attempt is between its exchange and its save, a newer one runs to its end.
		siwcSignIn = func(context.Context, string, *siwc.Session, func(string) error) (siwc.Session, error) {
			return newer, nil
		}
		if err := store.SignIn(t.Context(), "source", func(string) error { return nil }); err != nil {
			t.Errorf("the newer sign-in failed: %v", err)
		}
		return bigSession(3800), nil
	}
	if err := store.SignIn(t.Context(), "source", func(string) error { return nil }); !errors.Is(err, ErrSIWCSuperseded) {
		t.Fatalf("the older sign-in ended with %v", err)
	}
	if got, err := store.Load(t.Context(), "source"); err != nil || got.RefreshToken != "newer" {
		t.Fatalf("the saved session is not the newer one: %v", err)
	}
}

// gormlin_bugs:823: a waiting sign-in has no clock, holds no other account, and ends when a newer one starts.
func TestWaitingSignInHoldsNothing(t *testing.T) {
	store := openStore(t, t.TempDir())
	t.Cleanup(func() { siwcSignIn = siwc.SignIn; _ = store.Remove(context.Background(), "in-use") })
	siwcSignIn = func(context.Context, string, *siwc.Session, func(string) error) (siwc.Session, error) {
		return bigSession(3800), nil
	}
	if err := store.SignIn(t.Context(), "in-use", func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	siwcSignIn = siwc.SignIn // the real one: it opens the page and waits for the person
	wait := func(ctx context.Context) chan error {
		opened, ended := make(chan struct{}), make(chan error, 1)
		go func() {
			ended <- store.SignIn(ctx, "new", func(string) error { close(opened); return nil })
		}()
		select {
		case <-opened:
		case err := <-ended:
			t.Fatalf("the sign-in ended before its page opened: %v", err)
		}
		return ended
	}
	first := wait(t.Context())
	if _, err := store.Load(t.Context(), "in-use"); err != nil {
		t.Fatalf("an account in use was held by a waiting sign-in: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	second := wait(ctx)
	if err := <-first; !errors.Is(err, ErrSIWCSuperseded) {
		t.Fatalf("the earlier sign-in ended with %v", err)
	}
	cancel()
	if err := <-second; !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled sign-in ended with %v", err)
	}
}
