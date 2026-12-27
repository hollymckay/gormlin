package main

// browser_mcp_totp_store_account.go covers authenticator account selection.

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode"
)

// lookup is the one account handle names; none or several is a refusal.
func (s *browserMCPTOTPStore) lookup(handle browserMCPTOTPHandle) (browserMCPTOTPAccount, error) {
	s.claim.totpMu.Lock()
	defer s.claim.totpMu.Unlock()
	if !s.claim.admitTOTP() {
		return browserMCPTOTPAccount{}, fmt.Errorf("browser MCP: profile %q is closing; no account was used", s.claim.name)
	}
	defer s.claim.endTOTP()
	record, err := s.load()
	if err != nil {
		s.claim.log.Warn("browser MCP TOTP record cannot be read", "module", "browser", "receipt", true, "effect", "no account was used")
		return browserMCPTOTPAccount{}, err
	}
	var found []browserMCPTOTPAccount
	var handles []string
	for _, account := range record.Accounts {
		handles = append(handles, fmt.Sprintf("issuer %q label %q", account.Issuer, account.Label))
		if account.Label == handle.Label && (handle.Issuer == "" || account.Issuer == handle.Issuer) {
			found = append(found, account)
		}
	}
	switch len(found) {
	case 0:
		if len(handles) == 0 {
			handles = []string{"none"}
		}
		return browserMCPTOTPAccount{}, fmt.Errorf("browser MCP: profile %q has no TOTP account with issuer %q and label %q; its accounts: %s", s.claim.name, handle.Issuer, handle.Label, strings.Join(handles, ", "))
	case 1:
		return found[0], nil
	}
	return browserMCPTOTPAccount{}, fmt.Errorf("browser MCP: %d TOTP accounts of profile %q have label %q; name the issuer too", len(found), s.claim.name, handle.Label)
}

// fillOrigin refuses a fill on a page whose origin is not the account's enrolled one, naming the enrolled origin.
func (a browserMCPTOTPAccount) fillOrigin(pageURL string) error {
	page, err := url.Parse(pageURL)
	if err == nil && page.Scheme+"://"+page.Host == a.Origin && page.User == nil {
		return nil
	}
	return fmt.Errorf("browser MCP: the TOTP account %q/%q is enrolled for %s only; navigate to %s and fill there", a.Issuer, a.Label, a.Origin, a.Origin)
}

// browserMCPTOTPOrigin admits an https origin with a host and nothing else (no path, query, fragment or user).
func browserMCPTOTPOrigin(origin string) error {
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" ||
		parsed.Scheme+"://"+parsed.Host != origin {
		return errors.New("browser MCP: a TOTP account is enrolled from an https page only")
	}
	return nil
}

// browserMCPTOTPAge is how long ago since was; a clock set forward makes it too great, which only misleads the text.
func browserMCPTOTPAge(since int64, now time.Time) string {
	age := now.Unix() - since
	switch {
	case since <= 0 || age < 0:
		return "at an unknown time"
	case age < 3600:
		return "less than an hour ago"
	case age < 48*3600:
		return fmt.Sprintf("%d hours ago", age/3600)
	}
	return fmt.Sprintf("%d days ago", age/(24*3600))
}

// browserMCPTOTPFold is s as a key is compared: upper case without spaces, "-" and "=".
func browserMCPTOTPFold(s string) string {
	return strings.ToUpper(strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || r == '-' || r == '=' {
			return -1
		}
		return r
	}, s))
}

// browserMCPTOTPAddress is the address gormlin itself stores: the issuer is the host name, and of page only secret, algorithm, digits and period are taken.
func browserMCPTOTPAddress(host, label string, page url.Values) string {
	query := url.Values{"issuer": {host}}
	for _, name := range []string{"secret", "algorithm", "digits", "period"} {
		if v := page.Get(name); v != "" {
			query.Set(name, v)
		}
	}
	return "otpauth://totp/" + url.PathEscape(host+":"+label) + "?" + query.Encode()
}

// browserMCPTOTPName is the handle add would store for label on origin, read with an invented key before any click.
func browserMCPTOTPName(origin, label string) (browserMCPTOTPHandle, error) {
	refused := errors.New("this label or the site's host name cannot be saved; nothing was clicked")
	page, err := url.Parse(origin)
	if err != nil || browserMCPTOTPOrigin(origin) != nil {
		return browserMCPTOTPHandle{}, refused
	}
	parsed, err := parseBrowserMCPOTPAuth(browserMCPTOTPAddress(page.Hostname(), label, url.Values{"secret": {strings.Repeat("A", 32)}}))
	if err != nil {
		return browserMCPTOTPHandle{}, refused
	}
	return browserMCPTOTPHandle{Issuer: parsed.issuer, Label: parsed.label}, nil
}
