//go:build unix

package main

// browser_mcp_profile_keep_forget_test.go covers sign-in removal.

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

// Class 6: only an order by the profile's own account on a profile no browser
// holds forgets; it leaves no copy of a forgotten cookie and says none of them.
func TestBrowserMCPProfileForget(t *testing.T) {
	if browserEntry == nil {
		t.Skip("the forget command is Linux's")
	}
	f := newProfileFixture(t)
	state, creds := resolvedTempDir(t), resolvedTempDir(t)
	if err := os.Chmod(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(creds, "gormlin-browser-key"), bytes.Repeat([]byte{7}, 32), 0o400); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STATE_DIRECTORY", state)
	t.Setenv("CREDENTIALS_DIRECTORY", creds)
	f.profiles = filepath.Join(state, "profiles")
	b := keyedBinding(t, f.profiles)
	order := func(args ...string) (int, string) {
		t.Helper()
		old := os.Args
		defer func() { os.Args = old }()
		os.Args = append([]string{"gormlin"}, args...)
		var out bytes.Buffer
		code, handled := browserEntry(&out, &out)
		if !handled {
			t.Fatalf("%v is not handled", args)
		}
		return code, out.String()
	}
	forget := func(site string) (int, string) {
		t.Helper()
		return order("--browser-mcp-profile=alpha", "--browser-mcp-forget="+site)
	}
	refused := func(what, want string, code int, said string) {
		t.Helper()
		if code == exitOK || !strings.Contains(said, want) {
			t.Fatalf("%s: exit %d, %q, want a refusal with %q", what, code, said, want)
		}
		if got := left(b); got != "stage-* secure/cookies.sealed.tmp-* secure/cookies.sealed open" {
			t.Fatalf("%s: a refused order left %q", what, got)
		}
	}
	seedForgettable(t, b)
	others := []string{filepath.Join(b.root, "secure", "passkeys.sealed"), filepath.Join(b.root, "secure", "totp.sealed")}
	for _, path := range others {
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	claim, err := b.claim(slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	plantCopies(t, b) // the claim swept the stage
	code, said := forget("one.test")
	refused("a held profile", "end that browser", code, said)
	code, said = forget("all")
	refused("a held profile, all", "end that browser", code, said)
	claim.close()

	browserMCPForgetUID = func() int { return os.Getuid() + 1 }
	code, said = forget("all")
	browserMCPForgetUID = os.Getuid
	refused("another owner", "not private to this account", code, said)
	code, said = order("--no-window", "--browser-mcp", "--browser-mcp-profile=alpha", "--browser-mcp-forget=all")
	refused("a serving run that names the flag", "usage", code, said)
	code, said = forget("https://one.test/")
	refused("an address for a site", "usage", code, said)
	replies, _ := f.serve(t, f.pool(t), keyedBinding(t, f.profiles), profileCall(1, `{"action":"forget"}`))
	if r := replies[1]; !r.isError {
		t.Fatalf("a tool call that names forget answers %+v", r)
	}
	if got := f.keptAt(t, b, time.Now()); got != forgetStore {
		t.Fatalf("after the refusals the store holds %q", got)
	}
	plantCopies(t, b) // the run swept the stage

	code, said = forget("One.Test")
	if code != exitOK || !strings.Contains(said, "2 saved cookie(s)") || !strings.Contains(said, "passkeys") ||
		!strings.Contains(said, "does not end the session") || strings.Contains(said, "ZQ") {
		t.Fatalf("forget one.test: exit %d, %q", code, said)
	}
	if got := f.keptAt(t, b, time.Now()); got != "NEAR-ZQ=n" || left(b) != "secure/cookies.sealed open" {
		t.Fatalf("after forget one.test the store holds %q and the disk %q", got, left(b))
	}

	// A kept cookie of a shorter dotted domain still goes to the site: the reply says so and removes none of it.
	jar, err := b.open(b.root)
	if err != nil {
		t.Fatal(err)
	}
	said = ""
	held := func(domains ...string) { // "!" marks an ended cookie
		t.Helper()
		now := time.Now()
		var cookies []cef.SecureCookie
		for i, domain := range domains {
			c := cef.SecureCookie{Name: fmt.Sprint("n", i), Value: "V-ZQ", Path: "/", Creation: now, Expires: now.Add(time.Hour)}
			if c.Domain = strings.TrimPrefix(domain, "!"); c.Domain != domain {
				c.Expires = now.Add(-time.Hour)
			}
			cookies = append(cookies, c)
		}
		if err := jar.Save(cookies, now.Add(-2*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	domains := func() string {
		t.Helper()
		cookies, err := jar.Load(time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, c := range cookies {
			out = append(out, c.Domain)
		}
		return strings.Join(out, " ")
	}
	still := func(site string, n int, shorter string) string {
		return fmt.Sprintf("%s may still be signed in: %d saved cookie(s) of %s also work there and were kept. "+
			"To remove them, forget %s; that can also sign you out of its other sites.\n", site, n, shorter, shorter)
	}
	reply := func(site, want, kept string) {
		t.Helper()
		code, said := forget(site)
		if code != exitOK || !strings.HasPrefix(said, want+"Saved passkeys") || domains() != kept {
			t.Errorf("forget %s: exit %d, %q, the store holds %q; want %q and %q", site, code, said, domains(), want, kept)
		}
	}
	const www = "www.example.test"
	held(".example.test", "!.example.test")
	reply(www, "0 saved cookie(s) removed for www.example.test.\n"+still(www, 1, "example.test"), ".example.test .example.test")
	held(".example.test", www)
	reply(www, "1 saved cookie(s) removed for www.example.test.\n"+still(www, 1, "example.test"), ".example.test")
	held("example.test", ".ample.test")
	reply(www, "0 saved cookie(s) removed for www.example.test; none is left in the store.\n", "example.test .ample.test")
	held(".b.example.test", ".example.test", ".notexample.test")
	reply("a.b.example.test", "0 saved cookie(s) removed for a.b.example.test.\n"+still("a.b.example.test", 2, "example.test"),
		".b.example.test .example.test .notexample.test")
	reply("example.test", "2 saved cookie(s) removed for example.test.\n", ".notexample.test")
	// github.io is an ending that many owners share: it is refused, and one site below it goes alone.
	held(".one.github.io", ".two.github.io")
	if code, said := forget("github.io"); code == exitOK || !strings.Contains(said, "an ending that many sites share") || domains() != ".one.github.io .two.github.io" {
		t.Errorf("forget github.io: exit %d, %q, the store holds %q", code, said, domains())
	}
	held(".one.github.io", ".two.github.io")
	reply("one.github.io", "1 saved cookie(s) removed for one.github.io.\n", ".two.github.io")

	if err := os.WriteFile(filepath.Join(b.root, "secure", "cookies.sealed"), []byte("not a sealed file, but long enough to be one"), 0o600); err != nil {
		t.Fatal(err)
	}
	plantCopies(t, b)
	code, said = forget("one.test")
	refused("an unreadable store", "left unchanged", code, said)
	t.Setenv("CREDENTIALS_DIRECTORY", "") // all needs no key
	code, said = forget("all")
	if code != exitOK || !strings.Contains(said, "store is removed") || !strings.Contains(said, "does not end the session") || left(b) != "" {
		t.Fatalf("forget all: exit %d, %q, the disk holds %q", code, said, left(b))
	}
	for _, path := range others {
		if _, err := os.Lstat(path); err != nil {
			t.Fatalf("forget removed %s", filepath.Base(path))
		}
	}
}
