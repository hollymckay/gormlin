// Package securejar persists the secure browser profile's cookies in a
// sealed file (internal/sealedfile, name "cookies"). Only persistent,
// unexpired cookies are kept. Logs carry counts and durations, never names,
// values or domains.
package securejar

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/jeffpierce/gormlin/internal/sealedfile"
)

// MaxCookies is the most cookies Save will persist.
const MaxCookies = 10000

const bodyVersion = 1

// Cookie is one persisted cookie.
type Cookie struct {
	Name     string    `json:"name"`
	Value    string    `json:"value"`
	Domain   string    `json:"domain"`
	Path     string    `json:"path"`
	Secure   bool      `json:"secure"`
	HTTPOnly bool      `json:"http_only"`
	SameSite int       `json:"same_site"`
	Priority int       `json:"priority"`
	Creation time.Time `json:"creation"`
	Expires  time.Time `json:"expires"`
}

type body struct {
	V       int      `json:"v"`
	Cookies []Cookie `json:"cookies"`
}

// Present reports whether a jar, or its key, is on disk under dataRoot. It opens nothing and creates no key, so a
// sign-out can tell "nothing to clear" from a jar it must open to clear.
func Present(dataRoot string) (bool, error) {
	return sealedfile.Present(dataRoot, "cookies")
}

// Discard removes the sealed jar without opening it, for a sign-out when no jar is open: it needs neither the key
// nor the OS secret store, and it writes the intent to disk first, so a removal that fails is finished (or the jar
// refused) at every later open, across restarts.
func Discard(dataRoot string) error {
	return sealedfile.Discard(dataRoot, "cookies")
}

// Jar is the sealed cookie store.
type Jar struct {
	file *sealedfile.File
	log  *slog.Logger
}

// Open opens the jar under dataRoot. It fails when the OS secret store is
// unavailable.
func Open(dataRoot string) (*Jar, error) {
	log := slog.Default().With("module", "securejar")
	f, err := sealedfile.Open(dataRoot, "cookies")
	if err != nil {
		log.Warn("secure jar not opened", "effect", "secure browsing runs without a persistent cookie jar; sign-ins are not remembered across restarts", "cause", err.Error())
		return nil, err
	}
	log.Debug("secure jar opened")
	return &Jar{file: f, log: log}, nil
}

// With is the jar over an already opened sealed file.
func With(file *sealedfile.File) *Jar {
	return &Jar{file: file, log: slog.Default().With("module", "securejar")}
}

// Load returns the persisted cookies that have not expired at now; empty when
// no file exists.
func (j *Jar) Load(now time.Time) ([]Cookie, error) {
	start := time.Now()
	raw, err := j.file.Read()
	if errors.Is(err, os.ErrNotExist) {
		j.log.Debug("secure jar load: no file", "loaded", 0, "duration", time.Since(start))
		return nil, nil
	}
	if err != nil {
		j.log.Error("secure jar load failed", "effect", "the secure browsing cookie jar is not loaded; saved cookies are not restored", "cause", err.Error(), "duration", time.Since(start))
		return nil, err
	}
	var b body
	if err := json.Unmarshal(raw, &b); err != nil {
		j.log.Warn("secure jar load failed", "effect", "the secure browsing cookie jar is not loaded; saved cookies are not restored", "cause", "body is not valid JSON", "bytes", len(raw))
		return nil, fmt.Errorf("securejar: body is not valid: %w", err)
	}
	if b.V != bodyVersion {
		j.log.Warn("secure jar load failed", "effect", "the secure browsing cookie jar is not loaded; saved cookies are not restored", "cause", "unknown body version", "version", b.V)
		return nil, fmt.Errorf("securejar: unknown body version %d", b.V)
	}
	out := make([]Cookie, 0, len(b.Cookies))
	for _, c := range b.Cookies {
		if !c.Expires.After(now) {
			continue
		}
		out = append(out, c)
	}
	j.log.Debug("secure jar loaded", "loaded", len(out), "dropped_expired", len(b.Cookies)-len(out),
		"bytes", len(raw), "duration", time.Since(start))
	return out, nil
}

// Save persists the cookies that are persistent and unexpired at now. Nothing
// is written when the bound is exceeded or encoding fails.
func (j *Jar) Save(cookies []Cookie, now time.Time) error {
	start := time.Now()
	if len(cookies) > MaxCookies {
		err := fmt.Errorf("securejar: %d cookies exceeds the %d cookie bound", len(cookies), MaxCookies)
		j.log.Warn("secure jar save refused", "cause", err.Error())
		return err
	}
	keep := make([]Cookie, 0, len(cookies))
	session, expired := 0, 0
	for _, c := range cookies {
		switch {
		case c.Expires.IsZero():
			session++
		case !c.Expires.After(now):
			expired++
		default:
			keep = append(keep, c)
		}
	}
	raw, err := json.Marshal(body{V: bodyVersion, Cookies: keep})
	if err != nil {
		j.log.Warn("secure jar save failed", "cause", "encode: "+err.Error())
		return fmt.Errorf("securejar: encode: %w", err)
	}
	if err := j.file.Write(raw); err != nil {
		j.log.Warn("secure jar save failed", "cause", err.Error(), "bytes", len(raw))
		return err
	}
	j.log.Debug("secure jar saved", "saved", len(keep), "dropped_session", session,
		"dropped_expired", expired, "bytes", len(raw), "duration", time.Since(start))
	return nil
}

// Clear removes the jar: its sealed file, its key file and its secret-store key, so nothing it held can be read
// again. It is for a sign-out. The Jar may not be used after Clear, even when Clear fails; Open the jar again for
// the next session, which seals under a new key.
func (j *Jar) Clear() error {
	start := time.Now()
	if err := j.file.Remove(); err != nil {
		// The caller's sign-out receipt reports this failure, once, at its own level.
		j.log.Debug("secure jar clear failed", "cause", err.Error(), "duration", time.Since(start))
		return err
	}
	j.log.Debug("secure jar cleared", "duration", time.Since(start))
	return nil
}
