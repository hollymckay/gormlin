//go:build linux

package main

// browser_mcp_totp_add_test.go covers authenticator enrollment.

import (
	"bytes"
	"encoding/base32"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Class 6: an enrolment the store cannot keep is refused, and writes nothing.
func TestBrowserMCPTOTPAddRefusals(t *testing.T) {
	f := newTOTPFixture(t)
	_, store := totpClaim(t, f, "work")
	uri := totpURI("12345678901234567890", "Site", "me", "")
	for name, add := range map[string][2]string{
		"an http origin":      {"http://site.test", uri},
		"a 14 s period":       {"https://site.test", uri + "&period=14"},
		"a 61 s period":       {"https://site.test", uri + "&period=61"},
		"a record past bound": {"https://" + strings.Repeat("a", 128<<10) + ".test", uri},
	} {
		if _, err := store.add(add[0], add[1]); err == nil {
			t.Errorf("%s was enrolled", name)
		}
		if _, err := os.Lstat(filepath.Join(f.binding(t, "work").root, "secure", "totp.sealed")); !os.IsNotExist(err) {
			t.Fatalf("%s wrote a record: %v", name, err)
		}
	}
	// A handle that holds the key would show it to the agent.
	const key = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	for name, bad := range map[string]string{
		"the key as label":              totpURI("12345678901234567890", "Site", key, ""),
		"the key in groups, lower case": totpURI("12345678901234567890", "Site", "me gezd-gnbv gy3t qojq gezd gnbv gy3t qojq =", ""),
		"the key in the issuer":         totpURI("12345678901234567890", "s "+key, "me", ""),
	} {
		_, err := store.add("https://site.test", bad)
		if err == nil || !strings.Contains(err.Error(), "contains the key; nothing was saved") || strings.Contains(strings.ToUpper(err.Error()), "GEZD") {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := os.Lstat(filepath.Join(f.binding(t, "work").root, "secure", "totp.sealed")); !os.IsNotExist(err) {
			t.Fatalf("%s wrote a record: %v", name, err)
		}
	}
	if handle, err := browserMCPTOTPName("https://site.test:8443", "  me: 2 "); err != nil || handle != (browserMCPTOTPHandle{Issuer: "site.test", Label: "me: 2"}) {
		t.Errorf("the handle before a click = %+v, %v", handle, err)
	}
	for name, ask := range map[string][2]string{
		"an empty label":     {"https://site.test", "  "},
		"a label past bound": {"https://site.test", strings.Repeat("a", 201)},
		"a host past bound":  {"https://" + strings.Repeat("a", 201), "me"},
		"an http page":       {"http://site.test", "me"},
	} {
		if _, err := browserMCPTOTPName(ask[0], ask[1]); err == nil {
			t.Errorf("%s was not refused before the click", name)
		}
	}
	for _, period := range []string{"&period=15", "&period=60"} {
		if _, err := parseBrowserMCPOTPAuth(uri + period); err != nil {
			t.Errorf("%s refused: %v", period, err)
		}
	}
	// A byte that is not UTF-8 is stored as another character, which no load accepts again.
	totpAdd(t, store, "me")
	before := totpSealedBytes(t, f, "work")
	for name, bad := range map[string]string{
		"a label that is not UTF-8":   "otpauth://totp/A:%FF?issuer=A",
		"an issuer that is not UTF-8": "otpauth://totp/x?issuer=%FF",
		"a raw byte in the address":   "otpauth://totp/A:x?issuer=A&image=\xff",
	} {
		_, err := store.add("https://site.test", bad+"&secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ")
		if err == nil || !strings.Contains(err.Error(), "incomplete or not an otpauth") {
			t.Errorf("%s: %v, want the setup refusal", name, err)
		}
		if !bytes.Equal(before, totpSealedBytes(t, f, "work")) {
			t.Errorf("%s changed the record", name)
		}
		if _, err := store.lookup(browserMCPTOTPHandle{Issuer: "Site", Label: "me"}); err != nil {
			t.Errorf("after %s the saved account is not found: %v", name, err)
		}
	}
	if err := store.trial(); err != nil || totpLabels(t, store) != "me" {
		t.Errorf("the trial write: %v", err)
	}
	store.file = totpUnwritable{store.file}
	if err := store.trial(); err == nil || err.Error() != "accounts cannot be saved now; nothing was clicked. Tell the user" {
		t.Errorf("a failed trial write: %v", err)
	}
	store.file = store.file.(totpUnwritable).browserMCPTOTPSealed
	totpAdd(t, store, "é")
	if _, err := store.lookup(browserMCPTOTPHandle{Issuer: "Site", Label: "é"}); err != nil {
		t.Errorf("a label outside ASCII is not found: %v", err)
	}
}

type totpUnwritable struct{ browserMCPTOTPSealed }

func (totpUnwritable) Write([]byte) error { return errors.New("no space") }

// Class 6: an enrolled secret is in no file and no log line in plaintext, and the sealed file is its account's alone.
func TestBrowserMCPTOTPSecretSealed(t *testing.T) {
	f := newTOTPFixture(t)
	logs := &lockedBuffer{}
	claim, err := totpBinding(t, "work").claim(slog.New(slog.NewTextHandler(logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(claim.close)
	store, err := claim.totp()
	if err != nil {
		t.Fatal(err)
	}
	seed := "invented-seed-0123456789"
	if _, err := store.add("https://site.test", totpURI(seed, "Site", "me", "")); err != nil {
		t.Fatal(err)
	}
	claim.close()
	secret := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString([]byte(seed))
	files := f.files(t)
	files["the log"] = logs.String()
	for path, raw := range files {
		if strings.Contains(raw, seed) || strings.Contains(raw, secret) {
			t.Errorf("%s holds the secret", path)
		}
		if strings.HasSuffix(path, "totp.key") {
			t.Errorf("a TOTP key file exists")
		}
	}
	secure := filepath.Join(f.binding(t, "work").root, "secure")
	for path, want := range map[string]os.FileMode{secure: 0o700, filepath.Join(secure, "totp.sealed"): 0o600} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != want {
			t.Errorf("%s: %v, want mode %o", path, err, want)
		}
	}
}

// totpLabels is the labels of the store's accounts, in order.
func totpLabels(t *testing.T, store *browserMCPTOTPStore) string {
	t.Helper()
	record, err := store.load()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, account := range record.Accounts {
		out = append(out, account.Label)
	}
	return strings.Join(out, " ")
}

func totpAdd(t *testing.T, store *browserMCPTOTPStore, label string) {
	t.Helper()
	if _, err := store.add("https://site.test", totpURI("12345678901234567890", "Site", label, "")); err != nil {
		t.Fatalf("add %s: %v", label, err)
	}
}

// Class 3: what a killed write leaves beside the record loses no account, blocks no enrolment and is removed.
func TestBrowserMCPTOTPLeftovers(t *testing.T) {
	for name, keep := range map[string]int{"cut short": 9, "complete, not renamed": 0} {
		t.Run(name, func(t *testing.T) {
			f := newTOTPFixture(t)
			claim, store := totpClaim(t, f, "work")
			totpAdd(t, store, "old")
			old := totpSealedBytes(t, f, "work")
			totpAdd(t, store, "lost")
			left := totpSealedBytes(t, f, "work")
			if keep > 0 {
				left = left[:keep]
			}
			claim.close()
			secure := filepath.Join(f.binding(t, "work").root, "secure")
			other := filepath.Join(secure, "cookies.sealed.tmp-1")
			for path, raw := range map[string][]byte{filepath.Join(secure, "totp.sealed"): old,
				filepath.Join(secure, "totp.sealed.tmp-1"): left, other: left} {
				if err := os.WriteFile(path, raw, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			_, next := totpClaim(t, f, "work")
			if got := totpLabels(t, next); got != "old" {
				t.Errorf("accounts %q, want the old one", got)
			}
			totpAdd(t, next, "new")
			if got, _ := filepath.Glob(filepath.Join(secure, "totp.sealed.tmp-*")); len(got) != 0 {
				t.Errorf("%d leftovers stayed", len(got))
			}
			if _, err := os.Lstat(other); err != nil {
				t.Errorf("another record's temporary file was removed: %v", err)
			}
		})
	}
}
