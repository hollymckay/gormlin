//go:build linux

package main

// browser_mcp_totp_action_targets_test.go covers authenticator targets and submission.

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Class 6: a code is typed only on the enrolled https origin, into the document that was checked, and only an outcome that typed nothing leaves the view open.
func TestBrowserMCPTOTPActionTargets(t *testing.T) {
	r := newTOTPRig(t)
	c := r.connect(t, "alpha")
	refused := func(way string, c *totpConn, want string) {
		t.Helper()
		if text, isError := c.call(t, totpFill); !isError || !strings.Contains(text, want) || r.site.typedNow() != "" || c.closed(t) {
			t.Errorf("%s: fill_totp = %q (error %v) typing %q, want a refusal with %q, nothing typed, the view open", way, text, isError, r.site.typedNow(), want)
		}
	}
	for _, origin := range []string{"http://site.test", "https://site.test:8443", "https://sub.site.test", "null"} {
		r.site.origin = origin
		refused(origin, c, "is enrolled for "+totpSite+" only")
	}
	r.site.origin = totpSite
	refused("another profile", r.connect(t, "beta"), "has no TOTP account")
	unbound := newFakeMCPClient(t, r.pool)
	unbound.tab = unbound.openTab(t)
	if text, isError := unbound.call(t, map[string]any{"action": "fill_totp", "selector": "#code", "label": "x"}); !isError || !strings.Contains(text, "not available") {
		t.Errorf("unbound fill_totp = %q (error %v)", text, isError)
	}
	r.site.between = func() {
		r.site.mu.Lock()
		r.site.document++
		r.site.between = nil // the page navigates once
		r.site.mu.Unlock()
	}
	refused("navigated between check and fill", c, "stale_context")
	secure := filepath.Join(r.f.profiles, "alpha", "secure")
	move := func(from, to string) {
		if err := os.Rename(from, to); err != nil {
			t.Error(err)
		}
	}
	// The folder gone right after the record is read makes its sync fail, under any account.
	r.site.between = func() {
		r.site.mu.Lock()
		r.site.between = nil
		r.site.mu.Unlock()
		move(secure, secure+"-gone")
	}
	refused("an unconfirmed account that cannot be synced", c, "not yet safe from a power cut, so nothing was typed")
	move(secure+"-gone", secure)
	for _, outcome := range []string{"not_found", "disabled", "read_only", "not_text_field", "bad_selector"} {
		r.site.outcome = outcome
		refused(outcome, c, outcome)
	}
	r.site.outcome = ""
	// The sync that failed above succeeds now, which proves nothing about the lost write: the record is written anew first.
	file := func() os.FileInfo {
		info, err := os.Stat(filepath.Join(secure, "totp.sealed"))
		if err != nil {
			t.Error(err)
		}
		return info
	}
	before := file()
	var typedInto os.FileInfo
	r.site.typing = func() { typedInto = file() }
	c.filled(t)
	r.site.typing = nil
	if typedInto == nil || os.SameFile(before, typedInto) {
		t.Error("a code of an unconfirmed account was typed with no new record file")
	}
	if !c.closed(t) || r.site.typedNow() != "287082" {
		t.Errorf("the right page typed %q", r.site.typedNow())
	}
	for i, outcome := range []string{"value_rejected", "unconfirmed"} {
		r.clock.set(120 * (i + 1))
		r.site.outcome = outcome
		if text, _ := c.call(t, totpFill); !strings.Contains(text, outcome) || !c.closed(t) {
			t.Errorf("%s: fill_totp = %q, want the view closed", outcome, text)
		}
	}
}

// Class 6: a screenshot admitted before a fill finishes before anything is typed, and one that does not finish types nothing.
func TestBrowserMCPTOTPActionAdmitted(t *testing.T) {
	for _, order := range []string{"screenshot ends", "screenshot stalls"} {
		t.Run(order, func(t *testing.T) {
			r := newTOTPRig(t)
			c := r.connect(t, "alpha")
			second := c.open(t)
			entered, release := make(chan struct{}), make(chan struct{})
			r.site.capture = func() {
				close(entered)
				<-release
			}
			shot, fill := make(chan string, 1), make(chan string, 1)
			go func() { text, _ := c.on(t, second, `{"action":"screenshot"}`); shot <- text }()
			totpAwait(t, entered)
			go func() { text, _ := c.call(t, totpFill); fill <- text }()
			select {
			case <-r.clock.draining:
			case text := <-fill:
				close(release)
				t.Fatalf("fill_totp = %q while a screenshot was admitted", text)
			}
			if r.site.typedNow() != "" {
				t.Error("typed while a screenshot was admitted")
			}
			if order == "screenshot stalls" {
				r.clock.drain <- time.Time{}
				if text := <-fill; !strings.Contains(text, "nothing was typed") || r.site.typedNow() != "" || c.closed(t) {
					t.Errorf("fill_totp past the bound = %q typing %q", text, r.site.typedNow())
				}
				close(release)
				<-shot
				return
			}
			close(release)
			if text := <-shot; !strings.Contains(text, "IMAGE") {
				t.Errorf("the admitted screenshot = %q", text)
			}
			if text := <-fill; !strings.Contains(text, `"placed"`) || r.site.typedNow() != "287082" {
				t.Errorf("fill_totp = %q typing %q", text, r.site.typedNow())
			}
		})
	}
}

func totpAwait(t *testing.T, reached <-chan struct{}) {
	t.Helper()
	select {
	case <-reached:
	case <-time.After(5 * time.Second):
		t.Fatal("the rendezvous was not reached within 5 s")
	}
}

// Class 6: one code per period, never one about to end, none for an earlier period, and none without the end time on disk.
func TestBrowserMCPTOTPActionPeriods(t *testing.T) {
	r := newTOTPRig(t)
	r.clock.set(59)
	c := r.connect(t, "alpha")
	c.filled(t)
	if r.site.typedNow() != "359152" || len(r.clock.waits) != 1 || r.clock.waits[0] != time.Second {
		t.Fatalf("at 59 typed %q after waits %v, want the code of 60 after 1 s", r.site.typedNow(), r.clock.waits)
	}
	r.clock.set(180)
	r.clock.skew = -120 * time.Second // the wall clock reads 60, the period already used
	if text, isError := c.call(t, totpFill); !isError || !strings.Contains(text, "30 s") || r.site.typedNow() != "359152" || c.closed(t) {
		t.Errorf("a clock set back: fill_totp = %q (error %v) typing %q", text, isError, r.site.typedNow())
	}
	r.clock.skew = 0
	end := filepath.Join(r.f.profiles, "alpha", "totp-closed")
	c.filled(t)
	if raw, err := os.ReadFile(end); err != nil || string(raw) != "240" {
		t.Errorf("the end file = %q, %v, want 240", raw, err)
	}
	if info, err := os.Stat(end); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the end file's mode: %v, %v", info, err)
	}
	r.clock.set(300)
	// A folder that takes the rename but cannot be opened to sync it: the end is not durable, so nothing is typed.
	if os.Geteuid() != 0 {
		profile := filepath.Dir(end)
		t.Cleanup(func() { _ = os.Chmod(profile, 0o700) })
		if err := os.Chmod(profile, 0o300); err != nil {
			t.Fatal(err)
		}
		typed := r.site.typedNow()
		if text, isError := c.call(t, totpFill); !isError || !strings.Contains(text, "nothing was typed") || r.site.typedNow() != typed {
			t.Errorf("an end time whose folder cannot be synced: fill_totp = %q (error %v) typing %q", text, isError, r.site.typedNow())
		}
		if err := os.Chmod(profile, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(end); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(end, 0o700); err != nil {
		t.Fatal(err)
	}
	before := r.site.typedNow()
	if text, isError := c.call(t, totpFill); !isError || !strings.Contains(text, "nothing was typed") || r.site.typedNow() != before {
		t.Errorf("an end time that cannot be written: fill_totp = %q (error %v) typing %q", text, isError, r.site.typedNow())
	}
	c.end()
	for stored, left := range map[string]string{"": " 120 s", "junk": " 120 s", "999999999": " 120 s", "350": " 50 s"} {
		if err := os.RemoveAll(end); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(end, []byte(stored), 0o600); err != nil {
			t.Fatal(err)
		}
		next := r.connect(t, "alpha")
		if text, _ := next.call(t, `{"action":"read_page"}`); !strings.Contains(text, left) {
			t.Errorf("stored %q: a new connection read %q, want%s", stored, text, left)
		}
		next.end()
	}
}

// Class 4 and 6: submit presses Enter in the filled field, a page that already went on still answers placed, and the answer's time does not tell whether submit found the field.
func TestBrowserMCPTOTPActionSubmit(t *testing.T) {
	r := newTOTPRig(t)
	c := r.connect(t, "alpha")
	submit := strings.Replace(totpFill, `}`, `,"submit":true}`, 1)
	for i, want := range []int{1, 1} {
		r.clock.set(120*i + 30)
		r.site.gone = i == 1
		if text, isError := c.call(t, submit); isError || !strings.Contains(text, `"outcome":"placed"`) || r.site.enters != want {
			t.Errorf("submit %d = %q (error %v) with %d Enter keys, want placed and %d", i, text, isError, r.site.enters, want)
		}
	}
	r.site.gone, r.site.slow, r.clock.waits = false, 2*time.Second, nil
	var took []time.Duration
	for i, call := range []string{submit, strings.Replace(submit, "#code", "#miss", 1)} {
		r.clock.set(120*i + 270)
		start := r.clock.mono()
		if text, isError := c.call(t, call); isError {
			t.Fatalf("fill_totp = %q", text)
		}
		r.clock.waited(t)
		took = append(took, r.clock.mono().Sub(start))
	}
	if took[0] != took[1] || !slices.Equal(r.clock.waits, []time.Duration{10 * time.Second, 10 * time.Second}) {
		t.Errorf("submit answered after %v (found, not found), asking the clock for %v; want one fixed time", took, r.clock.waits)
	}
}
