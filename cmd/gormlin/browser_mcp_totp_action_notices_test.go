//go:build linux

package main

// browser_mcp_totp_action_notices_test.go covers authenticator notices.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Class 4: an unknown account is answered with the names that exist, and an unreadable record or a closing profile uses none.
func TestBrowserMCPTOTPActionAccounts(t *testing.T) {
	r := newTOTPRig(t)
	c := r.connect(t, "alpha")
	if text, isError := c.call(t, `{"action":"fill_totp","selector":"#code","label":"nobody"}`); !isError || !strings.Contains(text, `issuer "A" label "x"`) {
		t.Errorf("an unknown account = %q (error %v), want the profile's handles", text, isError)
	}
	c.end()
	totpPlant(t, r.f, "alpha", "{")
	next := r.connect(t, "alpha")
	if text, isError := next.call(t, totpFill); !isError || !strings.Contains(text, "unreadable") || next.closed(t) {
		t.Errorf("an unreadable record = %q (error %v)", text, isError)
	}
	if n := strings.Count(r.logs.String(), "TOTP record cannot be read"); n != 1 {
		t.Errorf("%d log lines for the unreadable record, want 1", n)
	}
	next.end()
	claim, store := totpClaim(t, r.f, "alpha")
	claim.close()
	if _, err := store.lookup(browserMCPTOTPHandle{Label: "x"}); err == nil || !strings.Contains(err.Error(), "closing") {
		t.Errorf("a lookup on a closed claim = %v, want a refusal", err)
	}
}

// Class 4, 6: a closed view tells a failure before disconnect but reserves account and download details for reopening.
func TestBrowserMCPTOTPActionNotice(t *testing.T) {
	stubDownloadStore(t, func(*browserMCPDownloads) {})
	r := newTOTPRig(t)
	const now, day = 4000 * 24 * 3600, 24 * 3600
	record := func(confirmed bool) string {
		var accounts []string
		for _, a := range []struct {
			label string
			since int
			done  bool
		}{{"x", now - 1800, confirmed}, {"hours", now - 47*3600, confirmed}, {"days", now - 48*3600, confirmed},
			{"missing", 0, confirmed}, {"later", now + 3600, confirmed}, {"done", now, true}} {
			age := ""
			if a.since != 0 {
				age = fmt.Sprintf(`,"since":%d`, a.since)
			}
			accounts = append(accounts, fmt.Sprintf(`{"origin":%q,"issuer":"A","label":%q,"uri":%q,"confirmed":%v%s}`,
				totpSite, a.label, totpURI(totpSeed, "A", a.label, ""), a.done, age))
		}
		return `{"version":1,"accounts":[` + strings.Join(accounts, ",") + `]}`
	}
	totpPlant(t, r.f, "alpha", record(false))
	r.clock.set(now)
	end := filepath.Join(r.f.profiles, "alpha", "totp-closed")
	if err := os.WriteFile(end, []byte(strconv.Itoa(now+60)), 0o600); err != nil {
		t.Fatal(err)
	}
	const head = "Authenticator accounts not confirmed: "
	c := r.connect(t, "alpha")
	const running = `A download is running: "page-chosen.txt"`
	sink := offeredSink(t, r.native, 1)
	d := sink.BeginDownload("page-chosen.txt", "text/plain", -1)
	if d == nil {
		t.Fatal("the tab refused its download")
	}
	closed, _ := c.call(t, `{"action":"click_selector","selector":"#code"}`)
	r.clock.waited(t)
	if strings.Contains(c.first+closed, head) || strings.Contains(closed, running) {
		t.Errorf("a closed view named accounts or a download: %q, %q", c.first, closed)
	}
	const warning = "A download did not come through; any available name will follow when the page can be read again."
	const refused = "Download refused: over 200 MiB a file. Nothing was kept."
	const read = `{"action":"read_page"}`
	beforeFailure, _ := c.call(t, read)
	if strings.Contains(closed+beforeFailure, warning) {
		t.Error("a running download was reported as a failure")
	}
	if sink.BeginDownload("hidden.txt", "", 201<<20) != nil {
		t.Fatal("an oversized download was accepted")
	}
	first, _ := c.call(t, read)
	again, _ := c.call(t, read)
	if first != beforeFailure+"\n"+warning || again != beforeFailure {
		t.Errorf("closed refusal must add just one fixed warning: %q then %q", first, again)
	}
	r.clock.set(now + 61)
	if text, isError := c.on(t, "no-such-tab", `{"action":"read_page"}`); !isError || strings.Contains(text, head) {
		t.Errorf("a failed reply = %q (error %v)", text, isError)
	}
	want := head
	for i, a := range [][2]string{{"x", "less than an hour ago"}, {"hours", "47 hours ago"}, {"days", "2 days ago"},
		{"missing", "at an unknown time"}, {"later", "at an unknown time"}} {
		if i > 0 {
			want += "; "
		}
		want += fmt.Sprintf(`issuer "A" label %q for site.test, set up %s`, a[0], a[1])
	}
	want += ". The site may already ask for their codes. Check there, then use confirm_totp after a sign-in. Only the user can remove one, with their own step on the host. Tell the user."
	// The view closes between the reading of the names and the reply: none is named and the connection stays untold.
	store, err := c.view.session.lease.profile.totp()
	if err != nil {
		t.Fatal(err)
	}
	sealed := store.file
	store.file = totpClosing{sealed, func() {
		if _, shut := c.view.shut(t.Context()); !shut {
			t.Error("the view did not close")
		}
	}}
	if text, _ := c.call(t, `{"action":"click_selector","selector":"#code"}`); strings.Contains(text, head) || strings.Contains(text, running) {
		t.Errorf("a reply named accounts or a download after its view closed: %q", text)
	}
	store.file = sealed
	c.view.release()
	if text, _ := c.call(t, `{"action":"click_selector","selector":"#code"}`); !strings.Contains(text, want) || !strings.Contains(text, running) {
		t.Errorf("the first successful open reply = %q, want %q and %q", text, want, running)
	} else if strings.Count(first+"\n"+text, warning) != 1 || strings.Contains(text, warning) || strings.Count(text, refused) != 1 {
		t.Errorf("expected one closed warning followed by one open refusal: %q then %q", first, text)
	}
	if text, _ := c.call(t, `{"action":"click_selector","selector":"#code"}`); strings.Contains(text, head) {
		t.Errorf("the second reply named them again: %q", text)
	} else if strings.Contains(text, refused) || strings.Contains(text, warning) {
		t.Errorf("the second open reply repeated a failure: %q", text)
	}
	if _, shut := c.view.shut(t.Context()); !shut {
		t.Fatal("the view did not close again")
	}
	d.End(false)
	if sink.BeginDownload("hidden.txt", "", 201<<20) != nil {
		t.Fatal("an oversized download was accepted before disconnect")
	}
	last, _ := c.call(t, read)
	c.end()

	// Ten years back and forward the record holds the same bytes, however often it is sealed anew, and the account still fills.
	plain := func() string {
		claim, store := totpClaim(t, r.f, "alpha")
		defer claim.close()
		record, err := store.load()
		raw, marshalErr := json.Marshal(record)
		if err := errors.Join(err, marshalErr); err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	before := plain()
	for _, at := range []int{now - 3650*day, now + 3650*day} {
		r.clock.set(at)
		if err := os.RemoveAll(end); err != nil {
			t.Fatal(err)
		}
		next := r.connect(t, "alpha")
		if at < now && (strings.Count(last, warning) != 1 || strings.Contains(last, ".txt") || strings.Contains(last, refused) || strings.Contains(next.first, warning)) {
			t.Errorf("the failures must be told without details before disconnect: %q then %q", last, next.first)
		}
		if !strings.Contains(next.first, head) {
			t.Errorf("a new connection at %d was not told: %q", at, next.first)
		}
		next.filled(t)
		next.end()
		if plain() != before {
			t.Errorf("the clock at %d changed the record", at)
		}
	}
	totpPlant(t, r.f, "alpha", record(true))
	r.clock.set(now + 3650*day + 600)
	next := r.connect(t, "alpha")
	if strings.Contains(next.first, head) {
		t.Errorf("confirmed accounts are still named: %q", next.first)
	}
	sealedBefore := totpSealedBytes(t, r.f, "alpha")
	next.filled(t)
	if !bytes.Equal(sealedBefore, totpSealedBytes(t, r.f, "alpha")) {
		t.Error("the fill of a confirmed account wrote the record")
	}
}

// totpClosing runs closing after each read of the record, before the reader has used it.
type totpClosing struct {
	browserMCPTOTPSealed
	closing func()
}

func (p totpClosing) ReadMax(limit int) ([]byte, error) {
	plain, err := p.browserMCPTOTPSealed.ReadMax(limit)
	p.closing()
	return plain, err
}

// Class 6: the served connection lists fill_totp for a bound profile and starts closed while the stored end time runs.
func TestBrowserMCPTOTPActionServed(t *testing.T) {
	r := newTOTPRig(t)
	end := strconv.FormatInt(time.Now().Add(time.Minute).Unix(), 10)
	if err := os.WriteFile(filepath.Join(r.f.profiles, "alpha", "totp-closed"), []byte(end), 0o600); err != nil {
		t.Fatal(err)
	}
	conn := r.f.open(t, r.pool, totpBinding(t, "alpha"))
	list := conn.exchange(t, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`+"\n")
	if !strings.Contains(list, `"fill_totp"`) || !strings.Contains(list, `"label"`) {
		t.Errorf("tools/list lacks fill_totp: %s", list)
	}
	conn.send(t, profileCall(2, `{"action":"read_page"}`))
	r.f.close(t, conn)
	if text := profileReplies(t, conn.wire.String())[2].text; !strings.Contains(text, totpClosed) {
		t.Errorf("the served connection read %q, want it closed", text)
	}
}
