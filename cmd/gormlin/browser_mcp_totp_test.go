//go:build linux

package main

// browser_mcp_totp_test.go covers authenticator storage.

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// Class 6: a filled code is the one the site expects, under RFC 6238's defaults and under the URI's own algorithm, digits and period.
func TestBrowserMCPTOTPRFC6238Vectors(t *testing.T) {
	seeds := map[string]string{
		"SHA1":   "12345678901234567890",
		"SHA256": "12345678901234567890123456789012",
		"SHA512": "1234567890123456789012345678901234567890123456789012345678901234",
	}
	// RFC 6238 Appendix B, eight digits.
	vectors := []struct {
		unix int64
		want map[string]string
	}{
		{59, map[string]string{"SHA1": "94287082", "SHA256": "46119246", "SHA512": "90693936"}},
		{1111111109, map[string]string{"SHA1": "07081804", "SHA256": "68084774", "SHA512": "25091201"}},
		{1111111111, map[string]string{"SHA1": "14050471", "SHA256": "67062674", "SHA512": "99943326"}},
		{1234567890, map[string]string{"SHA1": "89005924", "SHA256": "91819424", "SHA512": "93441116"}},
		{2000000000, map[string]string{"SHA1": "69279037", "SHA256": "90698825", "SHA512": "38618901"}},
		{20000000000, map[string]string{"SHA1": "65353130", "SHA256": "77737706", "SHA512": "47863826"}},
	}
	for _, v := range vectors {
		for algorithm, want := range v.want {
			parsed, err := parseBrowserMCPOTPAuth(totpURI(seeds[algorithm], "RFC", "vector", "&algorithm="+algorithm+"&digits=8"))
			if err != nil {
				t.Fatalf("%s: %v", algorithm, err)
			}
			if got := parsed.code(time.Unix(v.unix, 0)); got != want {
				t.Errorf("%s at %d: code %s, want %s", algorithm, v.unix, got, want)
			}
		}
	}
	defaults, err := parseBrowserMCPOTPAuth(totpURI(seeds["SHA1"], "RFC", "defaults", ""))
	if err != nil {
		t.Fatal(err)
	}
	if got := defaults.code(time.Unix(59, 0)); got != "287082" {
		t.Errorf("defaults at 59: code %s, want SHA1, 6 digits, 30 s: 287082", got)
	}
	if got := defaults.code(time.Unix(60, 0)); got == "287082" {
		t.Errorf("defaults at 60: the code did not change at the 30 s boundary")
	}
	long, err := parseBrowserMCPOTPAuth(totpURI(seeds["SHA1"], "RFC", "period", "&period=60"))
	if err != nil {
		t.Fatal(err)
	}
	if got := long.code(time.Unix(119, 0)); got != "287082" {
		t.Errorf("period=60 at 119: code %s, want the counter-1 code 287082", got)
	}
	for _, bad := range []string{
		"otpauth://hotp/RFC:x?secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ&issuer=RFC",
		"otpauth://totp/RFC:x?issuer=RFC",
		"otpauth://totp/RFC:x?secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ&issuer=RFC&digits=12",
		"otpauth://totp/RFC:x?secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ&issuer=RFC&algorithm=MD5",
		"otpauth://totp/RFC:x?secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ&issuer=Other",
	} {
		if _, err := parseBrowserMCPOTPAuth(bad); err == nil {
			t.Errorf("incomplete or inconsistent setup URI %d was accepted", len(bad))
		} else if strings.Contains(err.Error(), "GEZDGNBV") {
			t.Errorf("a setup refusal carries the secret")
		}
	}
}

// Class 4: the agent enrolling account 21 is told the per-profile cap is 20 secrets, and the 20 it has keep working after a restart.
func TestBrowserMCPTOTPCapRefusal(t *testing.T) {
	f := newTOTPFixture(t)
	claim, store := totpClaim(t, f, "work")
	for i := range browserMCPTOTPCap {
		if _, err := store.add("https://site.test", totpURI("12345678901234567890", "Site", fmt.Sprintf("user%d", i), "")); err != nil {
			t.Fatalf("account %d: %v", i+1, err)
		}
	}
	before := totpSealedBytes(t, f, "work")
	_, err := store.add("https://site.test", totpURI("12345678901234567890", "Site", "user20", ""))
	if err == nil || !strings.Contains(err.Error(), "20 TOTP secrets, the per-profile cap of 20") {
		t.Fatalf("account 21: %v, want a refusal naming the 20-secret per-profile cap", err)
	}
	if !bytes.Equal(before, totpSealedBytes(t, f, "work")) {
		t.Errorf("the refused account 21 rewrote the sealed record")
	}
	// Before a click the refusal names the unconfirmed accounts alone, or none; nothing is removed to make room.
	full, err := store.load()
	if err != nil {
		t.Fatal(err)
	}
	for i := range full.Accounts {
		full.Accounts[i].Confirmed = i != 3
	}
	for _, want := range []string{`Not confirmed: issuer "Site" label "user3" for site.test, set up less than an hour ago. Only`, "Not confirmed: none. Only"} {
		if err := store.with(func(browserMCPTOTPRecord) error { return store.save(full) }); err != nil {
			t.Fatal(err)
		}
		if err := store.room(time.Now()); err == nil || !strings.Contains(err.Error(), "all 20 places are used; nothing was clicked. "+want) {
			t.Errorf("a full store: %v, want %q", err, want)
		}
		full.Accounts[3].Confirmed = true
	}
	claim.close()
	_, restarted := totpClaim(t, f, "work")
	record, err := restarted.load()
	if err != nil || len(record.Accounts) != browserMCPTOTPCap {
		t.Fatalf("after restart: %d accounts, %v; want all %d kept", len(record.Accounts), err, browserMCPTOTPCap)
	}
	if _, err := restarted.lookup(browserMCPTOTPHandle{Issuer: "Site", Label: "user0"}); err != nil {
		t.Errorf("after restart the first account is not found: %v", err)
	}
}

// Class 6: a refused or unreadable enrolment never replaces the accounts a profile has, an ambiguous handle fills nothing, and a handle is the bound profile's alone and only on its enrolled origin.
func TestBrowserMCPTOTPStoreFailsClosed(t *testing.T) {
	f := newTOTPFixture(t)
	_, store := totpClaim(t, f, "work")
	seed := "12345678901234567890"
	for _, issuer := range []string{"Alpha", "Beta"} {
		if _, err := store.add("https://"+strings.ToLower(issuer)+".test", totpURI(seed, issuer, "me", "")); err != nil {
			t.Fatal(err)
		}
	}
	before := totpSealedBytes(t, f, "work")
	if _, err := store.add("https://alpha.test", totpURI(seed, "Alpha", "me", "&digits=8")); err == nil {
		t.Errorf("a duplicate handle was enrolled")
	}
	if !bytes.Equal(before, totpSealedBytes(t, f, "work")) {
		t.Errorf("the refused duplicate rewrote the sealed record")
	}
	if _, err := store.lookup(browserMCPTOTPHandle{Label: "me"}); err == nil || !strings.Contains(err.Error(), "name the issuer") {
		t.Errorf("an ambiguous handle resolved: %v", err)
	}
	account, err := store.lookup(browserMCPTOTPHandle{Issuer: "Beta", Label: "me"})
	if err != nil {
		t.Fatal(err)
	}
	if err := account.fillOrigin("https://beta.test/login?next=1"); err != nil {
		t.Errorf("fill on the enrolled origin refused: %v", err)
	}
	for _, page := range []string{"https://alpha.test/login", "http://beta.test/login", "https://beta.test:8443/login", "https://evil.test/beta.test"} {
		if err := account.fillOrigin(page); err == nil || !strings.Contains(err.Error(), "enrolled for https://beta.test only") {
			t.Errorf("fill on %s: %v, want a refusal naming https://beta.test", page, err)
		}
	}
	_, other := totpClaim(t, f, "home")
	if _, err := other.lookup(browserMCPTOTPHandle{Issuer: "Beta", Label: "me"}); err == nil {
		t.Errorf("another profile used the work profile's handle")
	}
	// A record this build cannot read is refused and never overwritten, whatever the mutation.
	for _, plain := range []string{
		`{"version":2,"accounts":[]}`,
		`{"version":1,"accounts":[{"origin":"https://a.test","issuer":"A","label":"x","uri":"otpauth://totp/A:x?issuer=A"}]}`,
		`{"version":1,"accounts":[],"extra":true}`,
		totpPlanted("http://a.test", ""),
		totpPlanted("https://a.test", "&period=14"),
		totpPlanted("https://a.test", "&period=61"),
		`{"version":1,"accounts":[]}` + strings.Repeat(" ", 128<<10),
	} {
		written := totpPlant(t, f, "work", plain)
		if _, err := store.add("https://gamma.test", totpURI(seed, "Gamma", "me", "")); err == nil {
			t.Errorf("enrolment over an unreadable record succeeded")
		}
		if _, err := store.lookup(browserMCPTOTPHandle{Issuer: "Alpha", Label: "me"}); err == nil {
			t.Errorf("lookup over an unreadable record succeeded")
		}
		if !bytes.Equal(written, totpSealedBytes(t, f, "work")) {
			t.Errorf("an unreadable record was overwritten")
		}
	}
	// Under another key the record is unreadable and stays; an unbound key route has no store at all.
	sealed := totpPlant(t, f, "keyed", totpPlanted("https://a.test", ""))
	totpKey(t, 8)
	claim, wrong := totpClaim(t, f, "keyed")
	if _, err := wrong.add("https://gamma.test", totpURI(seed, "Gamma", "me", "")); err == nil {
		t.Errorf("enrolment under a wrong key succeeded")
	}
	if !bytes.Equal(sealed, totpSealedBytes(t, f, "keyed")) {
		t.Errorf("a wrong key changed the record")
	}
	claim.close()
	unkeyed, err := f.binding(t, "unkeyed").claim(slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(unkeyed.close)
	if _, err := unkeyed.totp(); err == nil {
		t.Errorf("a claim without the service key opened a TOTP store")
	}
}
