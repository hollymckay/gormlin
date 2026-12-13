package webfetch

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
)

// target is a validated fetch request: an absolute http(s) URL with a host
// and no embedded credentials.
type target struct {
	URL  string
	Host string
}

// request is one validated call: a fresh fetch (url, optional selector,
// from_end and language) or a page of an existing snapshot (cursor).
// Limit 0 = default; Language "" = the browser's default Accept-Language.
type request struct {
	target
	Cursor   string
	Selector string
	Language string
	FromEnd  bool
	Limit    int
}

// parseRequest validates the arguments. A cursor call takes only cursor and
// limit: url, selector, from_end and language chose the snapshot and are
// refused there, so a call can never look like a fresh fetch while being
// served stale text.
func parseRequest(raw json.RawMessage) (request, *failure) {
	var p struct {
		URL      *string `json:"url"`
		Cursor   *string `json:"cursor"`
		Selector *string `json:"selector"`
		Language *string `json:"language"`
		FromEnd  *bool   `json:"from_end"`
		Limit    *int    `json:"limit"`
	}
	if len(raw) > maxURLBytes+maxCursorBytes+maxSelectorLen+maxLanguageLen+512 {
		return request{}, argFail(actionName + " arguments are too large")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return request{}, argFail(actionName + ` takes {"url": "<http or https URL>"} with optional selector, from_end, language and limit, or {"cursor": "<next_cursor or prev_cursor>"} with optional limit`)
	}
	if dec.Decode(new(any)) != io.EOF {
		return request{}, argFail(actionName + " arguments contain trailing data")
	}
	var r request
	if p.Limit != nil {
		if *p.Limit < pageMinChars || *p.Limit > pageMaxChars {
			return request{}, argFail("limit must be %d to %d characters", pageMinChars, pageMaxChars)
		}
		r.Limit = *p.Limit
	}
	if p.Language != nil {
		lang := strings.TrimSpace(*p.Language)
		if lang == "" || len(lang) > maxLanguageLen || !validLanguage(lang) {
			return request{}, argFail("language must be 1 to %d characters of letters, digits, '-', ',', ';', '=', '.' and spaces (an Accept-Language value such as ja-JP,ja;q=0.9)", maxLanguageLen)
		}
		r.Language = lang
	}
	if p.Cursor != nil {
		if p.URL != nil || p.Selector != nil || p.FromEnd != nil || p.Language != nil {
			return request{}, argFail("cursor pages come from the snapshot the cursor names: pass cursor (and optionally limit) without url, selector, from_end or language, or drop cursor to fetch the page again")
		}
		r.Cursor = strings.TrimSpace(*p.Cursor)
		if r.Cursor == "" || len(r.Cursor) > maxCursorBytes {
			return request{}, argFail("cursor must be 1 to %d bytes", maxCursorBytes)
		}
		return r, nil
	}
	if p.URL == nil {
		return request{}, argFail("url is required unless cursor is given")
	}
	if p.Selector != nil {
		r.Selector = *p.Selector
		if strings.TrimSpace(r.Selector) == "" || len(r.Selector) > maxSelectorLen {
			return request{}, argFail("selector must be a non-blank CSS selector of at most %d bytes", maxSelectorLen)
		}
	}
	r.FromEnd = p.FromEnd != nil && *p.FromEnd
	t, err := parseURL(*p.URL)
	if err != nil {
		return request{}, &failure{code: codeURL, message: err.Error()}
	}
	r.target = t
	return r, nil
}

// codeArgs refuses arguments that do not form a fetch or a cursor page;
// codeURL refuses the url itself.
const (
	codeArgs = "ERR-WEB-FETCH-ARGS"
	codeURL  = "ERR-WEB-FETCH-URL"
)

func argFail(format string, a ...any) *failure {
	return &failure{code: codeArgs, message: fmt.Sprintf(format, a...)}
}

// validLanguage accepts an Accept-Language value: letters, digits and the
// separators a language range uses ('-', ',', ';', '=', '.'), plus spaces
// between ranges. Anything else (a header break, a wildcard, a quote) is
// refused rather than pasted into the request header.
func validLanguage(value string) bool {
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '-', r == ',', r == ';', r == '=', r == '.', r == ' ':
		default:
			return false
		}
	}
	return true
}

// languageForLog caps the value copied into logs and the result receipt; the
// request keeps the full value.
func languageForLog(value string) string {
	if len(value) > maxLoggedLang {
		return value[:maxLoggedLang]
	}
	return value
}

func parseURL(raw string) (target, error) {
	text := strings.TrimSpace(raw)
	if text == "" || len(text) > maxURLBytes {
		return target{}, fmt.Errorf("url must be 1 to %d bytes", maxURLBytes)
	}
	u, err := url.Parse(text)
	if err != nil {
		// url.Error embeds the whole raw URL; carry only its reason.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return target{}, fmt.Errorf("url is not valid: %v", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return target{}, fmt.Errorf("bad scheme %q: only http and https can be fetched", u.Scheme)
	}
	if u.Hostname() == "" {
		return target{}, errors.New("url has no host")
	}
	if u.User != nil {
		return target{}, errors.New("url must not contain credentials")
	}
	u.Scheme = scheme
	return target{URL: u.String(), Host: u.Hostname()}, nil
}
