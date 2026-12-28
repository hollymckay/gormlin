//go:build !windows

package secretstore

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/zalando/go-keyring"
)

// macLimitKeychain refuses what the macOS store refuses: a value whose base64
// does not fit in one 4,096-character command line.
type macLimitKeychain map[string]string

func (k macLimitKeychain) Set(service, user, secret string) error {
	if len(service)+len(user)+base64.StdEncoding.EncodedLen(len(secret))+64 > 4096 {
		return keyring.ErrSetDataTooBig
	}
	k[service+"/"+user] = secret
	return nil
}

func (k macLimitKeychain) Get(service, user string) (string, error) {
	v, ok := k[service+"/"+user]
	if !ok {
		return "", keyring.ErrNotFound
	}
	return v, nil
}

func (k macLimitKeychain) Delete(service, user string) error {
	if _, ok := k[service+"/"+user]; !ok {
		return keyring.ErrNotFound
	}
	delete(k, service+"/"+user)
	return nil
}

// gormlin_bugs:824: a ChatGPT session did not fit in a macOS keychain item, so a
// finished sign-in could never be saved on a Mac.
func TestValueLargerThanAKeychainItemIsKept(t *testing.T) {
	fake := macLimitKeychain{}
	saved := keychainOps
	keychainOps = fake
	t.Cleanup(func() { keychainOps = saved })
	for _, size := range []int{1, maxKeychainValue, maxKeychainValue + 1, 6000, 64 << 10} {
		plain := bytes.Repeat([]byte("s"), size)
		wire, err := ProtectVersion("siwc/3f0e7f3a-6c1b-4a57-9d65-0c1e6f3a9b21", plain)
		if err != nil {
			t.Fatalf("%d bytes: protect: %v", size, err)
		}
		if size > 16 && strings.Contains(wire, "ssssssss") {
			t.Fatalf("%d bytes: the wire string shows the secret", size)
		}
		got, protected, err := Unprotect(wire)
		if err != nil || !protected || !bytes.Equal(got, plain) {
			t.Fatalf("%d bytes: read back %d bytes, protected %v, err %v", size, len(got), protected, err)
		}
		if size > maxKeychainValue {
			if _, _, err := Unprotect(strings.Replace(wire, sealedPrefix, sealedPrefix+"AAAA", 1)); err == nil {
				t.Fatalf("%d bytes: an altered value opened", size)
			}
		}
		if err := Delete(wire); err != nil {
			t.Fatalf("%d bytes: delete: %v", size, err)
		}
		if len(fake) != 0 {
			t.Fatalf("%d bytes: delete left %d keychain items", size, len(fake))
		}
	}
}
