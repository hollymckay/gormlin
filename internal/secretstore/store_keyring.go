//go:build !windows

package secretstore

import (
	"errors"
	"log/slog"
	"runtime"
	"time"

	"github.com/zalando/go-keyring"
)

var platformMethod = func() string {
	if runtime.GOOS == "darwin" {
		return "macOS Keychain"
	}
	return "Secret Service"
}()

// keyringOps is the keychain this build talks to: go-keyring on Linux, and on
// macOS the posix_spawn'd /usr/bin/security (store_security_darwin.go).
type keyringOps interface {
	Set(service, user, secret string) error
	Get(service, user string) (string, error)
	Delete(service, user string) error
}

type goKeyring struct{}

func (goKeyring) Set(service, user, secret string) error   { return keyring.Set(service, user, secret) }
func (goKeyring) Get(service, user string) (string, error) { return keyring.Get(service, user) }
func (goKeyring) Delete(service, user string) error        { return keyring.Delete(service, user) }

var keychainOps keyringOps = goKeyring{}

func platformProtect(id string, plain []byte) (string, error) {
	wire, value := keyringPrefix+id, plain
	if len(plain) > maxKeychainValue {
		var err error
		if wire, value, err = seal(id, plain); err != nil {
			return "", err
		}
		defer clear(value)
	}
	started := time.Now()
	err := keychainOps.Set(KeyringService, id, string(value))
	keyringReceipt("set", id, started, err)
	if err != nil {
		return "", err
	}
	return wire, nil
}

func platformDPAPIOpen([]byte) ([]byte, error) {
	return nil, errors.New("DPAPI value on a non-Windows platform")
}

func platformKeyringGet(id string) ([]byte, error) {
	started := time.Now()
	v, err := keychainOps.Get(KeyringService, id)
	keyringReceipt("get", id, started, err)
	if err != nil {
		return nil, err
	}
	return []byte(v), nil
}

func platformKeyringDelete(id string) error {
	started := time.Now()
	err := keychainOps.Delete(KeyringService, id)
	keyringReceipt("delete", id, started, err)
	if errors.Is(err, keyring.ErrNotFound) {
		return nil
	}
	return err
}

// keyringUI says whether an access can need the user. On macOS the items are
// created and read by /usr/bin/security, the one application their ACL and
// partition trust, so the Keychain never asks; the Secret Service may show its
// own unlock prompt.
var keyringUI = func() string {
	if runtime.GOOS == "darwin" {
		return "false"
	}
	return "unknown"
}()

// keyringReceipt records one keychain access: the item (service and account),
// the operation, how long it took and how it ended, never the value.
func keyringReceipt(op, id string, started time.Time, err error) {
	result, cause := "ok", ""
	switch {
	case errors.Is(err, keyring.ErrNotFound):
		result = "not_found"
	case err != nil:
		result, cause = "error", err.Error()
	}
	slog.Default().Info("credential.keychain", "module", "credential", "receipt", true,
		"store", platformMethod, "op", op, "service", KeyringService, "account", id,
		"ms", time.Since(started).Milliseconds(), "result", result, "cause", cause,
		"ui_required", keyringUI)
}
