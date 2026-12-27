//go:build linux

package main

// browser_mcp_totp_fixture_test.go covers authenticator storage fixtures.

import (
	"bytes"
	"encoding/base32"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

// totpURI is an otpauth URI for seed under issuer and label, with extra query parameters.
func totpURI(seed, issuer, label, extra string) string {
	secret := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString([]byte(seed))
	return "otpauth://totp/" + url.PathEscape(issuer+":"+label) + "?secret=" + secret + "&issuer=" + url.QueryEscape(issuer) + extra
}

// newTOTPFixture is a profile fixture served as the unit serves it: a state folder and a credentials folder holding the key.
func newTOTPFixture(t *testing.T) *profileFixture {
	t.Helper()
	f := newProfileFixture(t)
	state := resolvedTempDir(t)
	if err := os.Chmod(state, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(browserMCPStateEnv, state)
	totpKey(t, 7)
	f.profiles = filepath.Join(state, "profiles")
	return f
}

// totpKey points the credentials folder at a new one whose key is 32 bytes of fill.
func totpKey(t *testing.T, fill byte) {
	t.Helper()
	creds := resolvedTempDir(t)
	if err := os.WriteFile(filepath.Join(creds, browserMCPKeyName), bytes.Repeat([]byte{fill}, 32), 0o400); err != nil {
		t.Fatal(err)
	}
	t.Setenv(browserMCPCredentialsEnv, creds)
}

func totpBinding(t *testing.T, name string) *browserMCPProfileBinding {
	t.Helper()
	b, err := browserMCPServiceBinding(name, nil)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// totpPlant seals plain as name's TOTP record under the fixture's key, past every check of add.
func totpPlant(t *testing.T, f *profileFixture, name, plain string) []byte {
	t.Helper()
	file, err := totpBinding(t, name).sealed(f.binding(t, name).root, browserMCPTOTPSealedName)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Write([]byte(plain)); err != nil {
		t.Fatal(err)
	}
	return totpSealedBytes(t, f, name)
}

// totpPlanted is a one-account record for origin whose URI carries extra.
func totpPlanted(origin, extra string) string {
	return fmt.Sprintf(`{"version":1,"accounts":[{"origin":%q,"issuer":"A","label":"x","uri":%q}]}`,
		origin, totpURI("12345678901234567890", "A", "x", extra))
}

// totpClaim claims name on the fixture's real sealed store and opens its TOTP record; cleanup frees the claim.
func totpClaim(t *testing.T, f *profileFixture, name string) (*browserMCPProfileClaim, *browserMCPTOTPStore) {
	t.Helper()
	claim, err := totpBinding(t, name).claim(slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("claim %s: %v", name, err)
	}
	t.Cleanup(claim.close)
	store, err := claim.totp()
	if err != nil {
		t.Fatalf("open %s's TOTP store: %v", name, err)
	}
	return claim, store
}

// totpSealedBytes is the profile's sealed TOTP file as it is on disk.
func totpSealedBytes(t *testing.T, f *profileFixture, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.binding(t, name).root, browserMCPSealedDir, browserMCPTOTPSealedName+".sealed"))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
