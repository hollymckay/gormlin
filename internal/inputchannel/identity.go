package inputchannel

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"math/big"
	"time"
)

func transport() *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS13, MaxVersion: tls.VersionTLS13, NextProtos: []string{protocol}, SessionTicketsDisabled: true}
}

func identity() (*tls.Config, [32]byte, error) {
	var pin [32]byte
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, pin, err
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, pub, key)
	if err != nil {
		return nil, pin, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, pin, err
	}
	cfg := transport()
	cfg.Certificates = []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}}
	return cfg, sha256.Sum256(leaf.RawSubjectPublicKeyInfo), nil
}

func client(pin [32]byte) *tls.Config {
	cfg := transport()
	cfg.InsecureSkipVerify = true // The ticket pins the key instead of a CA and hostname.
	cfg.VerifyConnection = func(s tls.ConnectionState) error {
		if s.NegotiatedProtocol != protocol || len(s.PeerCertificates) == 0 {
			return errors.New(noKey)
		}
		got := sha256.Sum256(s.PeerCertificates[0].RawSubjectPublicKeyInfo)
		if subtle.ConstantTimeCompare(got[:], pin[:]) != 1 {
			return errors.New(noKey)
		}
		return nil
	}
	return cfg
}
