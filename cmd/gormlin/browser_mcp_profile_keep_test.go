//go:build unix

package main

// browser_mcp_profile_keep_test.go covers retained sign-ins.

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

// Class 3: where the last save meets a running one, the newest cookies win, and a
// running save holds the profile's lock until it ends.
func TestBrowserMCPProfileSaveOrder(t *testing.T) {
	t.Run("running first", func(t *testing.T) {
		f := newProfileFixture(t)
		b := f.binding(t, "alpha")
		tick := make(chan time.Time)
		b.tick = tick
		entered, release := stallFirst(b)
		log, waiting := logAt("browser MCP profile last save waiting for a running save")
		claim, page := begin(t, f, b, log)
		page.set("cookie.sid", "OLDER-ZQ")
		if !tickTurn(tick) {
			t.Fatal("the running browser takes no saving turn")
		}
		await(t, entered, "the saving turn saved nothing")
		page.set("cookie.sid", "NEWEST-ZQ")
		done := make(chan struct{})
		go func() {
			defer close(done)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			claim.export(ctx, page)
		}()
		await(t, waiting, "the last save did not wait for the running one")
		close(release)
		await(t, done, "the last save did not end")
		claim.close()
		if got := f.keptAt(t, f.binding(t, "alpha"), time.Now()); got != "sid=NEWEST-ZQ" {
			t.Fatalf("the store holds %q, want sid=NEWEST-ZQ", got)
		}
	})
	t.Run("last first", func(t *testing.T) {
		f := newProfileFixture(t)
		b := f.binding(t, "alpha")
		entered, release := stallFirst(b)
		claim, page := begin(t, f, b, slog.New(slog.NewTextHandler(io.Discard, nil)))
		page.set("cookie.sid", "LAST-ZQ")
		done := make(chan struct{})
		go func() {
			defer close(done)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			claim.export(ctx, page)
		}()
		await(t, entered, "the last save saved nothing")
		page.set("cookie.sid", "AFTER-ZQ")
		turned := make(chan struct{})
		go func() {
			defer close(turned)
			claim.turn(page)
		}()
		await(t, turned, "a saving turn after the end did not return")
		close(release)
		await(t, done, "the last save did not end")
		claim.close()
		if got := f.keptAt(t, f.binding(t, "alpha"), time.Now()); got != "sid=LAST-ZQ" {
			t.Fatalf("the store holds %q, want sid=LAST-ZQ", got)
		}
	})
	t.Run("lock held", func(t *testing.T) {
		f := newProfileFixture(t)
		b := f.binding(t, "alpha")
		tick := make(chan time.Time)
		b.tick = tick
		entered, release := stallFirst(b)
		log, saved := logAt("browser MCP profile saved")
		claim, page := begin(t, f, b, log)
		page.set("cookie.sid", "HELD-ZQ")
		if !tickTurn(tick) {
			t.Fatal("the running browser takes no saving turn")
		}
		await(t, entered, "the saving turn saved nothing")
		claim.close()
		if next, err := f.binding(t, "alpha").claim(log); err == nil {
			next.close()
			t.Fatal("a second claim got the profile while a save was still running")
		}
		close(release)
		await(t, saved, "the running save did not end")
	})
}

// orderBridge records the order in which the restore sets cookies.
type orderBridge struct {
	keepPage
	got *[]string
}

func (b orderBridge) ImportCookies(ctx context.Context, cookies []cef.SecureCookie) error {
	for _, c := range cookies {
		if c.Domain != browserMCPMarkerDomain {
			*b.got = append(*b.got, c.Name)
		}
	}
	return b.keepPage.ImportCookies(ctx, cookies)
}

// Class 3: a list the engine lost never replaces the store and is told, a
// sign-out in the page empties it, and a restore sets cookies without Secure first.
func TestBrowserMCPProfileLostAndSignOut(t *testing.T) {
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, fresh := range []string{"", "NEW-ZQ"} {
		f := newProfileFixture(t)
		f.seed(t, "alpha", "GOOD-ZQ")
		b := f.binding(t, "alpha")
		claim, page := begin(t, f, b, quiet)
		sealed := filepath.Join(b.root, "secure", "cookies.sealed")
		before := f.files(t)[sealed]
		page.lose()
		if fresh != "" {
			page.set("cookie.sid", fresh)
		}
		claim.turn(page)
		if got := claim.notices(false); len(got) != 1 || got[0] != browserMCPTextListLost {
			t.Fatalf("a lost list (new cookie %q) is told %q", fresh, got)
		}
		end(claim, page)
		if f.files(t)[sealed] != before {
			t.Fatalf("a lost list (new cookie %q) replaced the store", fresh)
		}
	}

	f := newProfileFixture(t)
	f.seed(t, "alpha", "ONLY-ZQ")
	b := f.binding(t, "alpha")
	claim, page := begin(t, f, b, quiet)
	page.drop("cookie.sid")
	end(claim, page)
	if got := f.keptAt(t, b, time.Now().Add(-48*time.Hour)); got != "" {
		t.Fatalf("after a sign-out of the only site the store holds %q", got)
	}
	claim, page = begin(t, f, b, quiet)
	page.set("cookie.one", "ONE-ZQ")
	page.set("cookie.two", "TWO-ZQ")
	end(claim, page)
	claim, page = begin(t, f, b, quiet)
	page.drop("cookie.one")
	end(claim, page)
	if got := f.keptAt(t, b, time.Now()); got != "two=TWO-ZQ" {
		t.Fatalf("after one sign-out of two the store holds %q", got)
	}

	now := time.Now()
	jar, err := openSealedJar(b.root)
	if err != nil {
		t.Fatal(err)
	}
	if err := jar.Save([]cef.SecureCookie{
		{Name: "secure", Value: "v", Domain: "example.test", Path: "/", Secure: true, Creation: now, Expires: now.Add(time.Hour)},
		{Name: "plain", Value: "v", Domain: "example.test", Path: "/", Creation: now, Expires: now.Add(time.Hour)},
	}, now); err != nil {
		t.Fatal(err)
	}
	claim, err = b.claim(quiet)
	if err != nil {
		t.Fatal(err)
	}
	defer claim.close()
	var order []string
	if err := claim.restore(context.Background(), orderBridge{newKeepPage(f), &order}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(order, " ") != "plain secure" {
		t.Fatalf("the restore set %v, want the cookie without Secure first", order)
	}
}

// Class 3: a saved cookie ends 30 days after the site last renewed it, however
// long the browser runs and however often it saves.
func TestBrowserMCPProfileAge(t *testing.T) {
	const day = 24 * time.Hour
	f := newProfileFixture(t)
	b := f.binding(t, "alpha")
	start := time.Now()
	now := start
	b.now = func() time.Time { return now }
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	far := start.Add(365 * day).Format(time.RFC3339Nano)

	claim, page := begin(t, f, b, quiet)
	for _, name := range []string{"kept", "renewed"} {
		page.set("expires."+name, far)
		page.set("cookie."+name, "A")
	}
	claim.turn(page)
	for d := 1; d <= 29; d++ {
		now = start.Add(time.Duration(d) * day)
		if d == 10 {
			page.set("cookie.renewed", "B")
		}
		claim.turn(page)
	}
	end(claim, page)
	for at, want := range map[time.Duration]string{30*day - time.Second: "kept=A renewed=B", 30 * day: "renewed=B"} {
		if got := f.keptAt(t, b, start.Add(at)); got != want {
			t.Fatalf("%v after the sign-in the store holds %q, want %q", at, got, want)
		}
	}
	if got := f.keptAt(t, b, start.Add(29*day)); got != "kept=A renewed=B" {
		t.Fatalf("29 days after the sign-in the store holds %q", got)
	}
	if got := f.keptAt(t, b, start.Add(31*day)); got != "renewed=B" {
		t.Fatalf("31 days after the sign-in the store holds %q, want only the cookie renewed on day 10", got)
	}
	claim, page = begin(t, f, b, quiet)
	for d := 30; d <= 31; d++ {
		now = start.Add(time.Duration(d) * day)
		claim.turn(page)
	}
	end(claim, page)
	if got := f.keptAt(t, b, start); got != "renewed=B" {
		t.Fatalf("the file after day 31 holds %q, want the aged cookie gone", got)
	}
	// A store written without the limit: its date is capped at the restore.
	now = start
	older := f.binding(t, "older")
	older.now = b.now
	jar, err := openSealedJar(older.root)
	if err != nil {
		t.Fatal(err)
	}
	if err := jar.Save([]cef.SecureCookie{{Name: "old", Value: "A", Domain: "example.test", Path: "/", Secure: true,
		Creation: start, Expires: start.Add(365 * day)}}, start); err != nil {
		t.Fatal(err)
	}
	claim, page = begin(t, f, older, quiet)
	end(claim, page)
	if got, late := f.keptAt(t, older, start.Add(29*day)), f.keptAt(t, older, start.Add(31*day)); got != "old=A" || late != "" {
		t.Fatalf("an older store's date: day 29 holds %q, day 31 %q, want it capped at day 30", got, late)
	}
}
