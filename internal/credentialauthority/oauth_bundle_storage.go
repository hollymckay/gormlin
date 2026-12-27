package credentialauthority

import (
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/secretstore"
)

const oauthBundleSection = "oauth_sessions"
const oauthRetryDelay = time.Second
const oauthMaxRetryDelay = 30 * time.Second

var oauthSectionMu sync.Mutex

// oauthNotSavedSentence is on the page while a renewed Claude sign-in cannot
// be written; the next write that works withdraws it.
const oauthNotSavedSentence = "Free disk space or make Gormlin's data folder writable. A renewed Claude sign-in could not be saved, so you may have to sign in again after a restart."

type oauthRow struct {
	Coordinate OAuthCoordinate `json:"coordinate"`
	Sequence   uint64          `json:"sequence"`
	Blob       []byte          `json:"blob"`
}
type oauthRows struct {
	Rows []oauthRow `json:"rows"`
}

func (s *OAuthBundleStore) readOAuthRows() (oauthRows, error) {
	var doc *oauthRows
	if s.homes == nil || s.homes.Settings == nil {
		return oauthRows{}, errors.New("OAuth settings home unavailable")
	}
	var override map[string]json.RawMessage
	if found, err := s.homes.Settings.ReadOverride(oauthBundleSection, &override); err != nil {
		return oauthRows{}, err
	} else if found && len(override) > 0 {
		return oauthRows{}, errors.New("OAuth session settings are overridden")
	}
	found, err := s.homes.Settings.ReadStored(oauthBundleSection, &doc)
	if err != nil {
		return oauthRows{}, err
	}
	if !found {
		return oauthRows{}, nil
	}
	if doc == nil {
		return oauthRows{}, errors.New("OAuth session section is null")
	}
	return *doc, nil
}

func openOAuthRow(row oauthRow) (OAuthBundle, error) {
	payload, _, err := secretstore.Unprotect(string(row.Blob))
	if err != nil {
		return OAuthBundle{}, errors.New("retained OAuth session unreadable")
	}
	defer clear(payload)
	type wire OAuthBundle
	var b wire
	if json.Unmarshal(payload, &b) != nil || b.Coordinate != row.Coordinate || b.Sequence != row.Sequence || !b.Coordinate.valid() || len(b.Document) == 0 {
		clear(b.Document)
		return OAuthBundle{}, errors.New("retained OAuth session coordinates invalid")
	}
	return OAuthBundle(b), nil
}

// Publication is one settings rename. Protection creates a new immutable item;
// no older reference is deleted. Failed/uncertain writes retain the candidate
// for identical retry rather than erasing a possibly published secret.
func (s *OAuthBundleStore) publishOAuth(p *oauthPending) error {
	oauthSectionMu.Lock()
	defer oauthSectionMu.Unlock()
	doc, err := s.readOAuthRows()
	if err != nil {
		return err
	}
	// Capture original slice headers before replacing a row; never wipe the
	// pending candidate needed after a failed or uncertain publication.
	original := append([]oauthRow(nil), doc.Rows...)
	defer clearOAuthRows(oauthRows{Rows: original})
	if len(p.blob) == 0 {
		for _, row := range doc.Rows {
			if row.Sequence >= p.bundle.Sequence {
				p.bundle.Sequence = row.Sequence + 1
			}
		}
		if p.bundle.Sequence > s.sequence {
			s.sequence = p.bundle.Sequence
		}
		payload, encodeErr := encodeOAuthBundle(p.bundle)
		if encodeErr != nil {
			return errors.New("OAuth session encoding failed")
		}
		protect := s.protect
		if protect == nil {
			protect = secretstore.ProtectVersion
		}
		wire, protectErr := protect("oauth/"+p.bundle.Coordinate.SourceID, payload)
		p.protectionErr = protectErr
		if protectErr != nil {
			p.blob = append([]byte(nil), payload...)
		} else {
			p.blob = []byte(wire)
		}
		clear(payload)
	}
	row := oauthRow{Coordinate: p.bundle.Coordinate, Sequence: p.bundle.Sequence, Blob: p.blob}
	replaced := false
	for i, prior := range doc.Rows {
		if prior.Coordinate == row.Coordinate {
			doc.Rows[i] = row
			replaced = true
			break
		}
	}
	if !replaced {
		doc.Rows = append(doc.Rows, row)
	}
	if err = s.homes.Settings.Write(oauthBundleSection, doc); err != nil {
		return err
	}
	subject := "Claude OAuth session " + row.Coordinate.SourceID
	if p.protectionErr != nil {
		secretstore.NoteUnprotected(subject, p.protectionErr)
	} else {
		secretstore.ClearNotice(subject)
	}
	// Writing works: the warning that a renewed sign-in could not be saved is over.
	diag.Withdraw(s.log, oauthNotSavedSentence)
	if p.failed {
		s.log.Info("Claude refreshed session retention recovered", "module", "credential", "source_id", row.Coordinate.SourceID, "account_id", row.Coordinate.AccountID, "retention", "durable", "external_store_written", false)
	}
	return nil
}

func clearOAuthRows(doc oauthRows) {
	for _, row := range doc.Rows {
		clear(row.Blob)
	}
}

func (s *OAuthBundleStore) oauthWriteFailure(p *oauthPending) {
	args := []any{"module", "credential", "source_id", p.bundle.Coordinate.SourceID, "account_id", p.bundle.Coordinate.AccountID, "cause", "oauth_retention_write_failed", "retention", "memory_only", "effect", "the refreshed Claude session remains usable in this process but may be lost on restart until settings can be written"}
	if p.failed {
		s.log.Debug("Claude refreshed session retention retry", args...)
	} else {
		s.log.Warn("Claude refreshed session could not be saved", append(args, diag.PersonCan, oauthNotSavedSentence)...)
		p.failed = true
	}
}

func waitOAuthRetry(stop <-chan struct{}, delay time.Duration) bool {
	t := time.NewTimer(delay)
	defer t.Stop()
	select {
	case <-stop:
		return false
	case <-t.C:
		return true
	}
}
