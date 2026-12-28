// Package secretstore protects secrets at rest with the platform's own store:
// DPAPI on Windows, the OS keychain on macOS and Linux. A protected value is a
// self-describing string ("gormsec1:dpapi:<base64>", "gormsec1:keyring:<id>" or,
// for a value too large for a keychain item, "gormsec1:sealed:<base64>:<id>");
// anything without that prefix is plaintext and is returned as it is.
//
// A missing store is never a hold: Protect reports the cause and the caller
// keeps the plaintext, records the cause with NoteUnprotected, and the Admin
// notice (Notices) shows it.
package secretstore

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

const (
	prefix        = "gormsec1:"
	dpapiPrefix   = prefix + "dpapi:"
	keyringPrefix = prefix + "keyring:"
	sealedPrefix  = prefix + "sealed:"
	// KeyringService is the OS keychain service every keyring-held secret uses.
	KeyringService = "gormlin-secret"
	maxSecret      = 1 << 20
)

// Method names the platform store this build uses, for Admin.
func Method() string { return platformMethod }

// IsProtected reports whether wire is a protected value rather than plaintext.
func IsProtected(wire string) bool { return strings.HasPrefix(wire, prefix) }

// Protect returns the protected form of plain. id names the keychain item on
// platforms that keep a reference; Windows ignores it. An error means the
// store refused or is absent and carries the cause; plain is not stored.
func Protect(id string, plain []byte) (string, error) {
	if len(plain) == 0 || len(plain) > maxSecret || id == "" {
		return "", errors.New("secret to protect is empty, too large or has no id")
	}
	return platformProtect(id, plain)
}

// ProtectVersion stages immutable material; choosing a version is a separate
// settings publication. Existing references (including legacy IDs) stay valid.
func ProtectVersion(id string, plain []byte) (string, error) {
	if id == "" {
		return "", errors.New("secret to protect has no id")
	}
	// Never overwrite a referenced item: settings publication chooses the version.
	var version [16]byte
	if _, err := rand.Read(version[:]); err != nil {
		return "", err
	}
	return Protect(id+"/"+hex.EncodeToString(version[:]), plain)
}

// Unprotect returns the secret behind wire. protected is false when wire was
// plaintext, in which case plain is wire's own bytes and the caller may
// upgrade it.
func Unprotect(wire string) (plain []byte, protected bool, err error) {
	switch {
	case strings.HasPrefix(wire, dpapiPrefix):
		raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(wire, dpapiPrefix))
		if err != nil {
			return nil, true, fmt.Errorf("protected secret is not valid base64: %w", err)
		}
		plain, err = platformDPAPIOpen(raw)
		return plain, true, err
	case strings.HasPrefix(wire, keyringPrefix):
		plain, err = platformKeyringGet(strings.TrimPrefix(wire, keyringPrefix))
		return plain, true, err
	case strings.HasPrefix(wire, sealedPrefix):
		plain, err = openSealed(wire)
		return plain, true, err
	case strings.HasPrefix(wire, prefix):
		return nil, true, errors.New("protected secret names an unknown store")
	}
	return []byte(wire), false, nil
}

// Delete removes the keychain item a protected value refers to; plaintext and
// DPAPI values hold nothing outside themselves.
func Delete(wire string) error {
	if sealed, ok := strings.CutPrefix(wire, sealedPrefix); ok {
		_, id, _ := strings.Cut(sealed, ":")
		return platformKeyringDelete(id)
	}
	if !strings.HasPrefix(wire, keyringPrefix) {
		return nil
	}
	return platformKeyringDelete(strings.TrimPrefix(wire, keyringPrefix))
}
