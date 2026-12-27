package main

// browser_mcp_totp_store.go covers sealed authenticator records.

// browser_mcp_totp_store.go -- a bound profile's enrolled TOTP accounts. The
// accounts live in a sealed v1 record beside the profile's cookie jar
// (<profile root>/secure/totp.sealed), read and written only under the
// profile's claim, so one connection at a time holds them. The agent names an
// account by its handle (issuer, label) and never receives its secret or a
// code; the code is made here and typed by the fill.
//
// The key is a credential that systemd gives to the browser's own service
// account; the file is 0600 in a 0700 directory of that account. The seal
// protects a copy of the store without the key. It does not protect against
// root or against a process of the service account. Nothing clears an account but
// the user's own act: removing one can lock the user out of a site.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// browserMCPTOTPSealedName is the sealed file's name under the profile root, beside the cookie jar's "cookies".
	browserMCPTOTPSealedName = "totp"
	// browserMCPTOTPVersion is the only record version read or written; any other fails closed and is never overwritten.
	browserMCPTOTPVersion = 1
	// browserMCPTOTPCap is the per-profile cap on enrolled secrets.
	browserMCPTOTPCap = 20
	// browserMCPTOTPMinPeriod keeps a code alive longer than the 5 s a fill needs.
	browserMCPTOTPMinPeriod = 15
	// browserMCPTOTPMaxPeriod bounds the URI's period, so a hostile page cannot enrol a code that never changes.
	browserMCPTOTPMaxPeriod = 60
	// browserMCPTOTPRecordMax bounds the record's plaintext, for add and for load.
	browserMCPTOTPRecordMax = 128 << 10
	// browserMCPTOTPMaxField bounds the issuer and the label, which reach the agent as the handle.
	browserMCPTOTPMaxField = 200
	// browserMCPTOTPMaxURI bounds one stored otpauth URI.
	browserMCPTOTPMaxURI = 2048
)

// browserMCPTOTPAccount is one stored account: the origin it was enrolled from,
// its handle (Issuer, Label) and the complete otpauth URI with its parameters.
type browserMCPTOTPAccount struct {
	Origin string `json:"origin"`
	Issuer string `json:"issuer"`
	Label  string `json:"label"`
	URI    string `json:"uri"`
	// Confirmed says that both signs of the site's acceptance were seen; a missing one reads as no.
	Confirmed bool `json:"confirmed"`
	// Since is the wall time of enrolment in unix seconds, only ever shown; 0 is unknown.
	Since int64 `json:"since"`
}

// browserMCPTOTPRecord is the sealed file's plaintext.
type browserMCPTOTPRecord struct {
	Version  int                     `json:"version"`
	Accounts []browserMCPTOTPAccount `json:"accounts"`
}

// browserMCPTOTPHandle is how the agent names an account; an empty Issuer matches any issuer, so it must select exactly one account.
type browserMCPTOTPHandle struct {
	Issuer string `json:"issuer"`
	Label  string `json:"label"`
}

// browserMCPTOTPSealed is the sealed file a store reads and writes; *sealedfile.File implements it.
type browserMCPTOTPSealed interface {
	ReadMax(limit int) ([]byte, error)
	Write(plain []byte) error
}

// browserMCPTOTPStore is one claimed profile's TOTP record. Every mutation
// reads and validates the whole record first, so an unreadable, unknown or
// invalid record is refused and never overwritten.
type browserMCPTOTPStore struct {
	claim *browserMCPProfileClaim
	file  browserMCPTOTPSealed
}

var (
	errBrowserMCPTOTPUnsynced = errors.New("may not last; do not confirm it at the site")
	errBrowserMCPTOTPTooLarge = errors.New("the record would exceed its bound")
)

// totp is the claim's one TOTP store, opened on first use under the caller's key only; it never falls back to plaintext.
func (c *browserMCPProfileClaim) totp() (*browserMCPTOTPStore, error) {
	c.totpMu.Lock()
	defer c.totpMu.Unlock()
	if c.totpStore != nil {
		return c.totpStore, nil
	}
	unavailable := fmt.Errorf("browser MCP: profile %q's sealed TOTP store is unavailable", c.name)
	// The open makes the folder and removes files, so it holds the profile lock like a write.
	if c.sealed == nil || !c.admitTOTP() {
		return nil, unavailable
	}
	defer c.endTOTP()
	file, err := c.sealed(c.root, browserMCPTOTPSealedName)
	if err != nil {
		return nil, unavailable
	}
	// A killed write leaves its temporary file (internal/sealedfile/sealedfile.go#atomicWrite); update this prefix with it.
	dir := filepath.Join(c.root, browserMCPSealedDir)
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), browserMCPTOTPSealedName+".sealed.tmp-") {
				_ = os.Remove(filepath.Join(dir, e.Name()))
			}
		}
	}
	c.totpStore = &browserMCPTOTPStore{claim: c, file: file}
	return c.totpStore, nil
}

// admitTOTP holds the profile lock until endTOTP, unless the claim is closed or closing; the caller holds totpMu, so one writer runs.
func (c *browserMCPProfileClaim) admitTOTP() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.closeWanted {
		return false
	}
	c.totpWriting = true
	return true
}

// endTOTP ends a TOTP write and releases a lock whose close waited for it.
func (c *browserMCPProfileClaim) endTOTP() {
	c.mu.Lock()
	c.totpWriting = false
	release := c.closeWanted && !c.closed && !c.renaming && !c.passkeyWriting
	c.closed = c.closed || release
	c.mu.Unlock()
	if release {
		_ = c.holder.Close()
	}
}

// load is the validated record; a missing file is an empty v1 record.
func (s *browserMCPTOTPStore) load() (browserMCPTOTPRecord, error) {
	unreadable := fmt.Errorf("browser MCP: profile %q's TOTP store is unreadable; it is left unchanged and no account was used or added", s.claim.name)
	plain, err := s.file.ReadMax(browserMCPTOTPRecordMax)
	if errors.Is(err, os.ErrNotExist) {
		return browserMCPTOTPRecord{Version: browserMCPTOTPVersion}, nil
	}
	if err != nil {
		return browserMCPTOTPRecord{}, unreadable
	}
	dec := json.NewDecoder(strings.NewReader(string(plain)))
	dec.DisallowUnknownFields()
	var record browserMCPTOTPRecord
	if dec.Decode(&record) != nil || dec.More() {
		return browserMCPTOTPRecord{}, unreadable
	}
	if record.Version != browserMCPTOTPVersion {
		return browserMCPTOTPRecord{}, fmt.Errorf("browser MCP: profile %q's TOTP store has record version %d, which this build does not read; it is left unchanged", s.claim.name, record.Version)
	}
	if len(record.Accounts) > browserMCPTOTPCap {
		return browserMCPTOTPRecord{}, unreadable
	}
	seen := map[browserMCPTOTPHandle]bool{}
	for _, account := range record.Accounts {
		parsed, err := parseBrowserMCPOTPAuth(account.URI)
		if err != nil || browserMCPTOTPOrigin(account.Origin) != nil || parsed.issuer != account.Issuer || parsed.label != account.Label {
			return browserMCPTOTPRecord{}, unreadable
		}
		handle := browserMCPTOTPHandle{Issuer: account.Issuer, Label: account.Label}
		if seen[handle] {
			return browserMCPTOTPRecord{}, unreadable
		}
		seen[handle] = true
	}
	return record, nil
}

// add enrols uri from origin and returns its handle. A refusal leaves the record as it was.
func (s *browserMCPTOTPStore) add(origin, uri string) (browserMCPTOTPHandle, error) {
	if err := browserMCPTOTPOrigin(origin); err != nil {
		return browserMCPTOTPHandle{}, err
	}
	parsed, err := parseBrowserMCPOTPAuth(uri)
	if err != nil {
		return browserMCPTOTPHandle{}, err
	}
	s.claim.totpMu.Lock()
	defer s.claim.totpMu.Unlock()
	// Admitted before the read, so the whole read and write stay under the profile lock.
	if !s.claim.admitTOTP() {
		return browserMCPTOTPHandle{}, fmt.Errorf("browser MCP: profile %q is closing; nothing was added", s.claim.name)
	}
	defer s.claim.endTOTP()
	record, err := s.load()
	if err != nil {
		return browserMCPTOTPHandle{}, err
	}
	// The handle reaches the agent, so it never holds the key.
	if key := browserMCPTOTPFold(parsed.key); strings.Contains(browserMCPTOTPFold(parsed.label), key) || strings.Contains(browserMCPTOTPFold(parsed.issuer), key) {
		return browserMCPTOTPHandle{}, errors.New("browser MCP: the label or issuer contains the key; nothing was saved")
	}
	handle := browserMCPTOTPHandle{Issuer: parsed.issuer, Label: parsed.label}
	for _, account := range record.Accounts {
		if account.Issuer == handle.Issuer && account.Label == handle.Label {
			return browserMCPTOTPHandle{}, fmt.Errorf("browser MCP: profile %q already has a TOTP account with issuer %q and label %q; nothing was added", s.claim.name, handle.Issuer, handle.Label)
		}
	}
	if len(record.Accounts) >= browserMCPTOTPCap {
		return browserMCPTOTPHandle{}, fmt.Errorf("browser MCP: profile %q already holds %d TOTP secrets, the per-profile cap of %d; nothing was added and the existing accounts are kept", s.claim.name, len(record.Accounts), browserMCPTOTPCap)
	}
	record.Accounts = append(record.Accounts, browserMCPTOTPAccount{Origin: origin, Issuer: handle.Issuer, Label: handle.Label, URI: uri, Since: s.claim.now().Unix()})
	switch err := s.save(record); {
	case errors.Is(err, errBrowserMCPTOTPTooLarge):
		return browserMCPTOTPHandle{}, fmt.Errorf("browser MCP: profile %q's TOTP record would exceed its %d byte bound; nothing was added and the existing accounts are kept", s.claim.name, browserMCPTOTPRecordMax)
	case errors.Is(err, errBrowserMCPTOTPUnsynced):
		// The handle goes with this error: the account stands.
		return handle, fmt.Errorf("browser MCP: profile %q's TOTP account %w", s.claim.name, err)
	case err != nil:
		return browserMCPTOTPHandle{}, fmt.Errorf("browser MCP: profile %q's TOTP account was not saved; the existing accounts are kept", s.claim.name)
	}
	return handle, nil
}

// save writes record whole and syncs its folder; the caller holds totpMu and an admitted write.
func (s *browserMCPTOTPStore) save(record browserMCPTOTPRecord) error {
	plain, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if len(plain) > browserMCPTOTPRecordMax {
		return errBrowserMCPTOTPTooLarge
	}
	if err := s.file.Write(plain); err != nil {
		return err
	}
	// The write syncs the file alone; a power loss could undo its rename after the site took the secret.
	if s.durable() != nil {
		return errBrowserMCPTOTPUnsynced
	}
	return nil
}

// durable syncs the record's folder, so that the last rename outlasts a power cut.
func (s *browserMCPTOTPStore) durable() error {
	return syncBrowserMCPDir(filepath.Join(s.claim.root, browserMCPSealedDir))
}

// with runs do on the whole record under the profile lock; a closing profile or an unreadable record runs nothing.
func (s *browserMCPTOTPStore) with(do func(browserMCPTOTPRecord) error) error {
	s.claim.totpMu.Lock()
	defer s.claim.totpMu.Unlock()
	if !s.claim.admitTOTP() {
		return fmt.Errorf("browser MCP: profile %q is closing; no account was used", s.claim.name)
	}
	defer s.claim.endTOTP()
	record, err := s.load()
	if err != nil {
		return err
	}
	return do(record)
}

// unconfirmed names every unconfirmed account of record with its host and age.
func (record browserMCPTOTPRecord) unconfirmed(now time.Time) []string {
	var out []string
	for _, account := range record.Accounts {
		if account.Confirmed {
			continue
		}
		out = append(out, fmt.Sprintf("issuer %q label %q for %s, set up %s", account.Issuer, account.Label,
			strings.TrimPrefix(account.Origin, "https://"), browserMCPTOTPAge(account.Since, now)))
	}
	return out
}

// room refuses an enrolment while every place is used; nothing makes room by itself.
func (s *browserMCPTOTPStore) room(now time.Time) error {
	return s.with(func(record browserMCPTOTPRecord) error {
		if len(record.Accounts) < browserMCPTOTPCap {
			return nil
		}
		names := strings.Join(record.unconfirmed(now), "; ")
		if names == "" {
			names = "none"
		}
		return fmt.Errorf("all %d places are used; nothing was clicked. Not confirmed: %s. Only the user can remove one, with their own step on the host. Tell the user.", browserMCPTOTPCap, names)
	})
}

// trial writes the accounts unchanged and syncs: before a site is asked for a key, and before an unconfirmed account's
// code is typed, since a failed sync is told once and a later one proves nothing about the lost write.
func (s *browserMCPTOTPStore) trial() error {
	if s.with(s.save) != nil {
		return errors.New("accounts cannot be saved now; nothing was clicked. Tell the user")
	}
	return nil
}
