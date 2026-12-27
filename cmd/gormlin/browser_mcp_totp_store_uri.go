package main

// browser_mcp_totp_store_uri.go covers authenticator URI and code processing.

import (
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// browserMCPOTPAuth is one parsed otpauth://totp URI.
type browserMCPOTPAuth struct {
	issuer, label string
	key           string // the secret as the address spells it
	secret        []byte
	algorithm     func() hash.Hash
	digits        int
	period        int64
}

// parseBrowserMCPOTPAuth reads otpauth://totp/[issuer:]label?secret=…; algorithm, digits and period default to RFC 6238's SHA1, 6 and 30.
// Its refusals never quote the URI, which carries the secret.
func parseBrowserMCPOTPAuth(uri string) (browserMCPOTPAuth, error) {
	incomplete := errors.New("browser MCP: the page's TOTP setup is incomplete or not an otpauth://totp URI with a base32 secret; nothing was added")
	if len(uri) > browserMCPTOTPMaxURI {
		return browserMCPOTPAuth{}, incomplete
	}
	parsed, err := url.Parse(uri)
	if err != nil || parsed.Scheme != "otpauth" || parsed.Host != "totp" || parsed.User != nil || parsed.Fragment != "" {
		return browserMCPOTPAuth{}, incomplete
	}
	query, err := url.ParseQuery(parsed.RawQuery)
	if err != nil {
		return browserMCPOTPAuth{}, incomplete
	}
	for key, values := range query {
		if len(values) != 1 {
			return browserMCPOTPAuth{}, incomplete
		}
		switch key {
		case "secret", "issuer", "algorithm", "digits", "period", "image":
		default:
			return browserMCPOTPAuth{}, incomplete
		}
	}
	out := browserMCPOTPAuth{algorithm: sha1.New, digits: 6, period: 30}
	label := strings.TrimPrefix(parsed.Path, "/")
	prefix, name, hasPrefix := strings.Cut(label, ":")
	out.label = strings.TrimSpace(name)
	if !hasPrefix {
		out.label = strings.TrimSpace(prefix)
	}
	out.issuer = query.Get("issuer")
	if hasPrefix && out.issuer == "" {
		out.issuer = strings.TrimSpace(prefix)
	}
	if hasPrefix && strings.TrimSpace(prefix) != out.issuer {
		return browserMCPOTPAuth{}, incomplete
	}
	if out.label == "" || out.issuer == "" || len(out.label) > browserMCPTOTPMaxField || len(out.issuer) > browserMCPTOTPMaxField ||
		strings.ContainsAny(out.label+out.issuer, "\x00\r\n") || !utf8.ValidString(uri) || !utf8.ValidString(out.label) || !utf8.ValidString(out.issuer) {
		return browserMCPOTPAuth{}, incomplete
	}
	out.key = query.Get("secret")
	secret := strings.ToUpper(strings.TrimRight(out.key, "="))
	out.secret, err = base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	if err != nil || len(out.secret) < 10 {
		return browserMCPOTPAuth{}, incomplete
	}
	if a := query.Get("algorithm"); a != "" {
		switch strings.ToUpper(a) {
		case "SHA1":
		case "SHA256":
			out.algorithm = sha256.New
		case "SHA512":
			out.algorithm = sha512.New
		default:
			return browserMCPOTPAuth{}, incomplete
		}
	}
	if d := query.Get("digits"); d != "" {
		if out.digits, err = strconv.Atoi(d); err != nil || out.digits < 6 || out.digits > 8 {
			return browserMCPOTPAuth{}, incomplete
		}
	}
	if p := query.Get("period"); p != "" {
		if out.period, err = strconv.ParseInt(p, 10, 64); err != nil || out.period < browserMCPTOTPMinPeriod || out.period > browserMCPTOTPMaxPeriod {
			return browserMCPOTPAuth{}, incomplete
		}
	}
	return out, nil
}

// code is the RFC 6238 code at now: HOTP (RFC 4226 §5.3) over the count of whole periods since the Unix epoch.
func (o browserMCPOTPAuth) code(now time.Time) string {
	var counter [8]byte
	binary.BigEndian.PutUint64(counter[:], uint64(now.Unix()/o.period))
	mac := hmac.New(o.algorithm, o.secret)
	mac.Write(counter[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	value := binary.BigEndian.Uint32(sum[offset:offset+4]) & 0x7fffffff
	modulus := uint32(1)
	for range o.digits {
		modulus *= 10
	}
	return fmt.Sprintf("%0*d", o.digits, value%modulus)
}
