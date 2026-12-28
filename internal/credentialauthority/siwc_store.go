package credentialauthority

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/secretstore"
	"github.com/jeffpierce/gormlin/internal/siwc"
)

const siwcSection = "siwc_sessions"
const siwcMaxRows = 64
const siwcMaxSessionBytes = 64 << 10

type siwcRow struct {
	SourceID string `json:"source_id"`
	Blob     string `json:"blob"`
}
type siwcDocument struct {
	HostID string    `json:"host_id"`
	Rows   []siwcRow `json:"rows"`
}

// SIWCStore owns the installation ID and protected sessions in one settings section.
type SIWCStore struct{ homes *homes.Homes }

// One process-wide lock covers all store instances and sources sharing settings.json.
// It also serializes refresh so a rotating token is never used twice in this process.
// It is never held while a person signs in, so accounts in use keep working meanwhile.
var siwcMu sync.Mutex

// At most one sign-in waits for a person: a newer one ends the one before it, so an
// abandoned browser page never holds a later attempt.
var siwcWaiting struct {
	sync.Mutex
	end context.CancelCauseFunc
}

// ErrSIWCSuperseded ends a waiting sign-in when a newer one starts.
var ErrSIWCSuperseded = errors.New("a newer SIWC sign-in started")

// ErrSIWCSave means the person signed in and the session could not be stored.
var ErrSIWCSave = errors.New("SIWC session could not be saved")

// ErrSIWCStore means the saved sign-ins could not be read, before any page opened.
var ErrSIWCStore = errors.New("SIWC store could not be read")

// ErrSIWCPlanAccess means the person signed in without granting use of their plan.
var ErrSIWCPlanAccess = errors.New("SIWC sign-in did not grant plan access")

func siwcWait(ctx context.Context) (context.Context, func()) {
	ctx, end := context.WithCancelCause(ctx)
	siwcWaiting.Lock()
	defer siwcWaiting.Unlock()
	if siwcWaiting.end != nil {
		siwcWaiting.end(ErrSIWCSuperseded)
	}
	siwcWaiting.end = end
	return ctx, func() { end(context.Canceled) }
}

func NewSIWCStore(h *homes.Homes) *SIWCStore { return &SIWCStore{homes: h} }

func (s *SIWCStore) acquire(ctx context.Context) (func(), error) {
	if s == nil || s.homes == nil || s.homes.Files == nil {
		return nil, errors.New("SIWC files home unavailable")
	}
	return siwcStoreLock(ctx, s.homes.Files.Root())
}

func (s *SIWCStore) read() (siwcDocument, error) {
	if s == nil || s.homes == nil || s.homes.Settings == nil {
		return siwcDocument{}, errors.New("SIWC settings home unavailable")
	}
	var override json.RawMessage
	found, err := s.homes.Settings.ReadOverride(siwcSection, &override)
	if err != nil {
		return siwcDocument{}, fmt.Errorf("read SIWC override: %w", err)
	}
	if found {
		return siwcDocument{}, errors.New("SIWC sessions cannot be overridden")
	}
	var doc siwcDocument
	found, err = s.homes.Settings.ReadStored(siwcSection, &doc)
	if err != nil {
		return siwcDocument{}, fmt.Errorf("read SIWC sessions: %w", err)
	}
	if !found {
		return siwcDocument{}, nil
	}
	if len(doc.Rows) > siwcMaxRows {
		return siwcDocument{}, errors.New("SIWC session row limit exceeded")
	}
	return doc, nil
}

func (s *SIWCStore) hostID(doc *siwcDocument) error {
	if doc.HostID != "" {
		// Repair only the rejected pre-registration format. Never rotate an
		// identifier associated with an existing registration.
		if len(doc.HostID) != 64 || len(doc.Rows) != 0 {
			return nil
		}
		if _, err := hex.DecodeString(doc.HostID); err != nil {
			return nil
		}
	}
	id, err := uuid.NewRandom()
	if err != nil {
		return fmt.Errorf("create SIWC host ID: %w", err)
	}
	doc.HostID = id.URN()
	return s.homes.Settings.Write(siwcSection, *doc)
}

var errSIWCMissing = errors.New("SIWC session missing")

func (s *SIWCStore) load(doc siwcDocument, sourceID string) (siwc.Session, error) {
	for _, row := range doc.Rows {
		if row.SourceID != sourceID {
			continue
		}
		if len(row.Blob) > siwcMaxSessionBytes*2 {
			return siwc.Session{}, errors.New("SIWC protected session exceeds limit")
		}
		raw, protected, err := secretstore.Unprotect(row.Blob)
		if err != nil || !protected {
			clear(raw)
			return siwc.Session{}, errors.New("SIWC protected session unreadable")
		}
		var session siwc.Session
		err = json.Unmarshal(raw, &session)
		clear(raw)
		if err != nil || session.ClientID == "" || session.Subject == "" || session.RefreshToken == "" {
			return siwc.Session{}, errors.New("SIWC session invalid")
		}
		return session, nil
	}
	return siwc.Session{}, errSIWCMissing
}

func (s *SIWCStore) save(doc siwcDocument, sourceID string, session siwc.Session) error {
	if session.ClientID == "" || session.Subject == "" || session.RefreshToken == "" || session.AccessToken == "" {
		return errors.New("SIWC session incomplete")
	}
	raw, err := json.Marshal(session)
	if err != nil {
		return fmt.Errorf("encode SIWC session: %w", err)
	}
	if len(raw) > siwcMaxSessionBytes {
		clear(raw)
		return errors.New("SIWC session exceeds limit")
	}
	blob, err := secretstore.ProtectVersion("siwc/"+sourceID, raw)
	clear(raw)
	if err != nil {
		return fmt.Errorf("protect SIWC session: %w", err)
	}
	for i := range doc.Rows {
		if doc.Rows[i].SourceID == sourceID {
			replaced := doc.Rows[i].Blob
			doc.Rows[i].Blob = blob
			if err := s.homes.Settings.Write(siwcSection, doc); err != nil {
				return err
			}
			// The new session is saved; a keychain item left behind is logged by the store.
			_ = secretstore.Delete(replaced)
			return nil
		}
	}
	if len(doc.Rows) >= siwcMaxRows {
		return errors.New("SIWC session row limit exceeded")
	}
	doc.Rows = append(doc.Rows, siwcRow{SourceID: sourceID, Blob: blob})
	return s.homes.Settings.Write(siwcSection, doc)
}

// SignIn persists a verified registration before making it available to observers.
func (s *SIWCStore) SignIn(ctx context.Context, sourceID string, open func(string) error) error {
	if ctx == nil || ctx.Err() != nil || sourceID == "" || len(sourceID) > 256 || open == nil {
		return errors.New("SIWC sign-in requires a live context, source ID and browser opener")
	}
	hostID, prior, err := s.registration(ctx, sourceID)
	if err != nil {
		return errors.Join(ErrSIWCStore, err)
	}
	waiting, done := siwcWait(ctx)
	defer done()
	session, err := siwcSignIn(waiting, hostID, prior, open)
	if err != nil {
		return err
	}
	// Checked before anything is saved, so a sign-in without plan access never replaces one that works.
	if !session.CanUseDirect() {
		return ErrSIWCPlanAccess
	}
	if err := s.saveSignIn(waiting, sourceID, prior, session); err != nil {
		return errors.Join(ErrSIWCSave, err)
	}
	return nil
}

// siwcSignIn is the network half of SignIn; tests replace the person and OpenAI.
var siwcSignIn = siwc.SignIn

// registration reads what a sign-in starts from, creating the host ID on first use.
func (s *SIWCStore) registration(ctx context.Context, sourceID string) (string, *siwc.Session, error) {
	siwcMu.Lock()
	defer siwcMu.Unlock()
	unlock, err := s.acquire(ctx)
	if err != nil {
		return "", nil, err
	}
	defer unlock()
	doc, err := s.read()
	if err != nil {
		return "", nil, err
	}
	if err = s.hostID(&doc); err != nil {
		return "", nil, err
	}
	prior, err := s.load(doc, sourceID)
	if err == nil {
		return doc.HostID, &prior, nil
	}
	if errors.Is(err, errSIWCMissing) {
		return doc.HostID, nil, nil
	}
	return "", nil, err
}

// saveSignIn stores a finished sign-in in the document as it is now, which other
// sources may have changed while the person signed in. An attempt a newer one ended is
// refused under the lock, so it never replaces what the newer one saved.
func (s *SIWCStore) saveSignIn(ctx context.Context, sourceID string, prior *siwc.Session, session siwc.Session) error {
	siwcMu.Lock()
	defer siwcMu.Unlock()
	unlock, err := s.acquire(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		return err
	}
	defer unlock()
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	doc, err := s.read()
	if err != nil {
		return err
	}
	// Compared with what is saved now, not with what was saved when the page opened.
	current, err := s.load(doc, sourceID)
	if prior != nil && errors.Is(err, errSIWCMissing) {
		return errors.New("SIWC source was removed during sign-in")
	}
	if err != nil && !errors.Is(err, errSIWCMissing) {
		return err // what is saved cannot be compared, so it is not replaced
	}
	if err == nil && current.Subject != session.Subject {
		return fmt.Errorf("%w: another ChatGPT account is saved for this source", siwc.ErrIdentity)
	}
	return s.save(doc, sourceID, session)
}

// Load returns one source's current protected session; callers do not retain it.
func (s *SIWCStore) Load(ctx context.Context, sourceID string) (siwc.Session, error) {
	if ctx == nil || ctx.Err() != nil || sourceID == "" {
		return siwc.Session{}, errors.New("SIWC session read unavailable")
	}
	siwcMu.Lock()
	defer siwcMu.Unlock()
	unlock, err := s.acquire(ctx)
	if err != nil {
		return siwc.Session{}, err
	}
	defer unlock()
	doc, err := s.read()
	if err != nil {
		return siwc.Session{}, err
	}
	return s.load(doc, sourceID)
}

// Refresh reloads under the source lock and atomically persists a rotating token.
// A refresh failure preserves the last durable session.
func (s *SIWCStore) Refresh(ctx context.Context, sourceID string) (siwc.Session, error) {
	if ctx == nil || ctx.Err() != nil || sourceID == "" {
		return siwc.Session{}, errors.New("SIWC refresh unavailable")
	}
	siwcMu.Lock()
	defer siwcMu.Unlock()
	unlock, err := s.acquire(ctx)
	if err != nil {
		return siwc.Session{}, err
	}
	defer unlock()
	doc, err := s.read()
	if err != nil {
		return siwc.Session{}, err
	}
	prior, err := s.load(doc, sourceID)
	if err != nil {
		return siwc.Session{}, err
	}
	if time.Until(prior.ExpiresAt) > time.Minute {
		return prior, nil
	}
	next, err := siwc.Refresh(ctx, prior)
	if err != nil {
		return siwc.Session{}, err
	}
	if next.Subject != prior.Subject || next.ClientID != prior.ClientID {
		return siwc.Session{}, errors.New("SIWC refresh identity changed")
	}
	if err = s.save(doc, sourceID, next); err != nil {
		return siwc.Session{}, err
	}
	return next, nil
}

// Remove signs out one source without affecting another registration.
func (s *SIWCStore) Remove(ctx context.Context, sourceID string) error {
	if ctx == nil || ctx.Err() != nil || sourceID == "" {
		return errors.New("SIWC removal unavailable")
	}
	siwcMu.Lock()
	defer siwcMu.Unlock()
	unlock, err := s.acquire(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	doc, err := s.read()
	if err != nil {
		return err
	}
	for i, row := range doc.Rows {
		if row.SourceID == sourceID {
			doc.Rows = append(doc.Rows[:i], doc.Rows[i+1:]...)
			if err = s.homes.Settings.Write(siwcSection, doc); err != nil {
				return err
			}
			return secretstore.Delete(row.Blob)
		}
	}
	return nil
}
