package secretstore

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

// maxKeychainValue is the largest value stored whole in the OS keychain. macOS
// takes an item on one command line of at most 4,096 characters, and base64 plus
// the item's name must fit in it. A ChatGPT session is larger. A larger value is
// encrypted with a fresh AES-256-GCM key; the keychain holds only that key, and
// the ciphertext travels in the wire string: "gormsec1:sealed:<base64>:<id>".
const maxKeychainValue = 2048

const sealedKeyLen = 32

// seal returns the wire form of plain and the key that opens it.
func seal(id string, plain []byte) (wire string, key []byte, err error) {
	key = make([]byte, sealedKeyLen)
	if _, err := rand.Read(key); err != nil {
		return "", nil, err
	}
	aead, err := sealedAEAD(key)
	if err != nil {
		return "", nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", nil, err
	}
	sealed := aead.Seal(nonce, nonce, plain, []byte(sealedPrefix+id))
	return sealedPrefix + base64.StdEncoding.EncodeToString(sealed) + ":" + id, key, nil
}

// openSealed reads the key of a sealed wire string from the keychain and opens it.
func openSealed(wire string) ([]byte, error) {
	encoded, id, ok := strings.Cut(strings.TrimPrefix(wire, sealedPrefix), ":")
	if !ok || id == "" {
		return nil, errors.New("sealed secret names no keychain item")
	}
	sealed, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("sealed secret is not valid base64: %w", err)
	}
	key, err := platformKeyringGet(id)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	aead, err := sealedAEAD(key)
	if err != nil {
		return nil, err
	}
	if len(sealed) < aead.NonceSize() {
		return nil, errors.New("sealed secret is truncated")
	}
	plain, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], []byte(sealedPrefix+id))
	if err != nil {
		return nil, errors.New("sealed secret does not open with its keychain key")
	}
	return plain, nil
}

func sealedAEAD(key []byte) (cipher.AEAD, error) {
	if len(key) != sealedKeyLen {
		return nil, errors.New("sealed secret's keychain key has the wrong length")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
