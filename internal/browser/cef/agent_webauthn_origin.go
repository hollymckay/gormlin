package cef

// agent_webauthn_origin.go -- the WebAuthn hook's origin policy: the RP
// allowlist, the browser origin's shape, the RP ID check of WebAuthn Level 3
// §5.1.3 step 8 and §5.1.4.1 step 7 (HTML's "is a registrable domain suffix
// of or is equal to"), and clientDataJSON built from the browser's origin.

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/url"
	"strconv"
	"strings"

	"golang.org/x/net/publicsuffix"
)

// Only an oversized refusal returns decoded bytes because its receipt needs their count.
func decodeWebAuthnChallenge(s string) ([]byte, string) {
	if s == "" {
		return nil, "challenge_empty"
	}
	if strings.Contains(s, "=") {
		return nil, "challenge_base64_padded"
	}
	if strings.ContainsAny(s, "+/") {
		return nil, "challenge_base64_std_alphabet"
	}
	// Check the alphabet explicitly because even Strict ignores CR and LF.
	for i := 0; i < len(s); i++ {
		b := s[i]
		if !(b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '-' || b == '_') {
			return nil, "challenge_base64_invalid_char"
		}
	}
	if len(s)%4 == 1 {
		return nil, "challenge_base64_bad_length"
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(s)
	if err != nil {
		return nil, "challenge_base64_nonzero_tail"
	}
	if len(decoded) > webAuthnChallengeMax {
		return decoded, "challenge_too_long"
	}
	return decoded, ""
}

// webAuthnAllowedRPs is every RP ID whose ceremonies reach the helper; only the user may widen it.
var webAuthnAllowedRPs = map[string]bool{"google.com": true}

// webAuthnRPAllowed reports whether rpID is exactly an allowlisted RP ID.
func webAuthnRPAllowed(rpID string) bool { return webAuthnAllowedRPs[rpID] }

// webAuthnDomain reports whether host is a lowercase ASCII DNS name of LDH
// labels with no empty label, no trailing dot and no IP literal; anything else
// is refused rather than normalised, so no two spellings name one RP.
func webAuthnDomain(host string) bool {
	if host == "" || len(host) > 253 || net.ParseIP(host) != nil {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	// A numeric last label is no domain (HTML's host parser reads it as IPv4).
	last := host[strings.LastIndexByte(host, '.')+1:]
	return strings.Trim(last, "0123456789") != ""
}

// webAuthnRPValid is HTML's "rpID is a registrable domain suffix of or is
// equal to host": equal, or rpID is whole trailing labels of host, is no
// public suffix itself, and lies within host's public suffix.
func webAuthnRPValid(rpID, host string) bool {
	if !webAuthnDomain(rpID) || !webAuthnDomain(host) {
		return false
	}
	if rpID == host {
		return true
	}
	if !strings.HasSuffix(host, "."+rpID) {
		return false
	}
	if suffix, _ := publicsuffix.PublicSuffix(rpID); suffix == rpID {
		return false
	}
	hostSuffix, _ := publicsuffix.PublicSuffix(host)
	return strings.HasSuffix(rpID, "."+hostSuffix)
}

// webAuthnReceipt accepts only shim markers; malformed values follow the fixed request_malformed path.
func webAuthnReceipt(payload string, caller *webAuthnContext) (WebAuthnOutcome, bool) {
	if len(payload) > 300 {
		return WebAuthnOutcome{}, false
	}
	kind, origin, _ := strings.Cut(payload, ":")
	o := WebAuthnOutcome{Outcome: kind}
	switch kind {
	case "installed":
	case "entered":
		var op string
		op, origin, _ = strings.Cut(origin, ":")
		if op != "get" && op != "create" {
			return WebAuthnOutcome{}, false
		}
		o.Type = "webauthn." + op
	default:
		return WebAuthnOutcome{}, false
	}
	// Exact equality applies the marker's shape check to the browser record without accepting a page-supplied origin.
	if caller != nil && caller.isDefault && caller.origin == origin {
		o.Origin = caller.origin
	}
	if origin == "null" {
		return o, true
	}
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || origin != u.Scheme+"://"+u.Host {
		return WebAuthnOutcome{}, false
	}
	host := u.Hostname()
	if !webAuthnDomain(strings.TrimSuffix(host, ".")) && net.ParseIP(host) == nil {
		return WebAuthnOutcome{}, false
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || strconv.FormatUint(n, 10) != port {
			return WebAuthnOutcome{}, false
		}
		host += ":" + port
	}
	return o, host == u.Host
}

// webAuthnOrigin parses the root frame's securityOrigin as the browser
// reports it: an https tuple origin with a domain host, returned as its
// serialization and host; the cause names the refusal.
func webAuthnOrigin(securityOrigin string) (origin, host, cause string) {
	if securityOrigin == "" {
		return "", "", "origin_missing"
	}
	if securityOrigin == "null" {
		return "", "", "origin_opaque"
	}
	u, err := url.Parse(securityOrigin)
	if err != nil || u.Opaque != "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", "", "origin_malformed"
	}
	if u.Scheme != "https" {
		return "", "", "origin_not_https"
	}
	host = u.Hostname()
	if !webAuthnDomain(host) {
		return "", "", "origin_host"
	}
	return "https://" + u.Host, host, ""
}

// webAuthnClientData is the clientDataJSON of WebAuthn Level 3 §5.8.1.1's
// serialization: type, challenge in unpadded base64url, the browser's origin
// and crossOrigin false, in that order; no page field enters it.
func webAuthnClientData(ceremony string, challenge []byte, origin string) []byte {
	var b bytes.Buffer
	b.WriteString(`{"type":`)
	webAuthnString(&b, ceremony)
	b.WriteString(`,"challenge":`)
	webAuthnString(&b, base64.RawURLEncoding.EncodeToString(challenge))
	b.WriteString(`,"origin":`)
	webAuthnString(&b, origin)
	b.WriteString(`,"crossOrigin":false}`)
	return b.Bytes()
}

// webAuthnString writes s as a JSON string without HTML escaping, as CCDToString does.
func webAuthnString(b *bytes.Buffer, s string) {
	enc := json.NewEncoder(b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	b.Truncate(b.Len() - 1) // Encode's trailing newline
}
