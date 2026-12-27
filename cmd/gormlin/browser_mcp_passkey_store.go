package main

// browser_mcp_passkey_store.go -- a bound profile's passkeys at rest: one
// sealed record (internal/sealedfile/sealedfile.go#Open, name "passkeys")
// under the claimed profile root, beside the cookie jar and never inside it.
// The record holds private keys, so it is never written in plaintext: a
// store that cannot protect its key refuses to open. Each write replaces the
// whole record atomically, so a failed or interrupted write leaves the last
// good record.

import (
	"encoding/json"
	"errors"
	"os"
	"regexp"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/sealedfile"
)

const (
	// browserMCPPasskeyName is the sealed record's name; its files are <root>/secure/passkeys.{key,sealed}.
	browserMCPPasskeyName = "passkeys"
	// browserMCPPasskeyRecordMax bounds the record's plaintext; cef.PasskeyCap credentials of a few hundred bytes each stay far below it.
	browserMCPPasskeyRecordMax = 256 << 10
	// browserMCPPasskeyFieldMax bounds one credential's id, user handle and key, each well above a P-256 PKCS#8 key.
	browserMCPPasskeyFieldMax = 2048
	browserMCPPasskeyVersion  = 1
)

// browserMCPPasskeyRPID is the relying-party id form a record may hold: a lower-case DNS name.
var browserMCPPasskeyRPID = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)

// browserMCPPasskeyStore is one profile's sealed passkey record.
type browserMCPPasskeyStore interface {
	Load() ([]cef.Passkey, error)
	Save(passkeys []cef.Passkey) error
}

type browserMCPPasskeyRecord struct {
	Version  int           `json:"version"`
	Passkeys []cef.Passkey `json:"passkeys"`
}

type sealedPasskeys struct{ file *sealedfile.File }

// openBrowserMCPPasskeys opens root's sealed passkey record, creating its key on first use; it never falls back to plaintext.
func openBrowserMCPPasskeys(root string) (browserMCPPasskeyStore, error) {
	file, err := sealedfile.Open(root, browserMCPPasskeyName)
	if err != nil {
		return nil, err
	}
	return sealedPasskeys{file: file}, nil
}

// Load is the last good record; a missing record is none, and any other failure is an error rather than an empty profile.
func (s sealedPasskeys) Load() ([]cef.Passkey, error) {
	plain, err := s.file.ReadMax(browserMCPPasskeyRecordMax)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var record browserMCPPasskeyRecord
	if err := json.Unmarshal(plain, &record); err != nil || record.Version != browserMCPPasskeyVersion {
		return nil, errors.New("the passkey record is not readable")
	}
	if err := checkBrowserMCPPasskeys(record.Passkeys); err != nil {
		return nil, err
	}
	return record.Passkeys, nil
}

// Save replaces the record with passkeys, refusing a set that breaks the record's bounds, so the previous record stays.
func (s sealedPasskeys) Save(passkeys []cef.Passkey) error {
	if err := checkBrowserMCPPasskeys(passkeys); err != nil {
		return err
	}
	plain, err := json.Marshal(browserMCPPasskeyRecord{Version: browserMCPPasskeyVersion, Passkeys: passkeys})
	if err != nil {
		return err
	}
	if len(plain) > browserMCPPasskeyRecordMax {
		return errors.New("the passkey record exceeds its bound")
	}
	return s.file.Write(plain)
}

// checkBrowserMCPPasskeys refuses more than cef.PasskeyCap credentials, a
// relying party that is not a DNS name, a repeated credential id, or a
// credential with no key; a refused set is never stored or loaded.
func checkBrowserMCPPasskeys(passkeys []cef.Passkey) error {
	if len(passkeys) > cef.PasskeyCap {
		return errors.New("the profile holds more passkeys than its bound")
	}
	seen := map[string]bool{}
	for _, p := range passkeys {
		if !browserMCPPasskeyRPID.MatchString(p.RPID) || len(p.RPID) > 253 || len(p.CredentialID) == 0 ||
			len(p.PrivateKey) == 0 || len(p.CredentialID) > browserMCPPasskeyFieldMax ||
			len(p.PrivateKey) > browserMCPPasskeyFieldMax || len(p.UserHandle) > browserMCPPasskeyFieldMax {
			return errors.New("a passkey in the profile is malformed")
		}
		if seen[string(p.CredentialID)] {
			return errors.New("a passkey in the profile is repeated")
		}
		seen[string(p.CredentialID)] = true
	}
	return nil
}
