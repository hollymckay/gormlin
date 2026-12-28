package sso

import (
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// CauseSessionExpired is the session's cause once its ID token has expired.
const CauseSessionExpired = "session_expired"

// Raw reads the section without validating it, so Admin can show an invalid
// hand edit next to its cause.
func (s *Store) Raw() Settings {
	v := s.snapshot.Load()
	var raw Settings
	if v != nil {
		raw = cloneSettings(v.raw)
	}
	if raw.Reach == nil {
		raw.Reach = []ReachRule{}
	}
	for i := range raw.Reach {
		if raw.Reach[i].Origins == nil {
			raw.Reach[i].Origins = []string{}
		}
	}
	return raw
}

// View is the Admin reply: settings, what to register, and the session.
func (a *Authority) View(commandID seam.OpaqueID) Reply {
	reply := Reply{SchemaVersion: SchemaSecureBrowsing, CommandID: commandID, Registration: registration(),
		Session: SessionView{Roles: []string{}, ReachOrigins: []string{}}}
	snapshot := a.cfg.Store.currentSnapshot()
	policy, err := snapshot.policy, snapshot.err
	if err != nil {
		reply.Settings, reply.ConfigError = cloneSettings(snapshot.raw), err.Error()
	} else {
		reply.Settings = policy.Settings()
	}
	if a.cfg.Vault == nil {
		reply.Session.PersistError = "The refresh token cannot be sealed on this machine (" + errorText(a.cfg.VaultError) + "), so the sign-in lasts only while Gormlin runs."
	}
	view := &reply.Session
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.persistErr != "" {
		view.PersistError = a.persistErr
	}
	view.Cause = a.cause
	if s := a.session; s != nil && err == nil && s.issuer == policy.issuer && s.clientID == policy.clientID {
		view.Name, view.PreferredUsername = s.claims.Name, s.claims.PreferredUsername
		view.Roles = append(view.Roles, s.claims.Roles...)
		view.ExpiresAt = s.claims.Expiry.UTC().Format(time.RFC3339)
		for _, o := range policy.Origins(s.claims.Roles) {
			view.ReachOrigins = append(view.ReachOrigins, o.String())
		}
		view.State = StateSignedIn
		if !a.now().Before(s.claims.Expiry) {
			view.State, view.Cause = StateSignedOut, CauseSessionExpired
		}
	}
	switch {
	case err != nil:
		view.State = StateConfigInvalid
	case !policy.Configured():
		view.State = StateNotConfigured
	case a.pending != nil:
		view.State = StateSigningIn
	case view.State == StateSignedIn:
	case a.restoring:
		view.State = StateRestoring
	default:
		view.State = StateSignedOut
	}
	return reply
}

func cloneSettings(raw Settings) Settings {
	raw.Reach = append([]ReachRule(nil), raw.Reach...)
	for i := range raw.Reach {
		raw.Reach[i].Origins = append([]string(nil), raw.Reach[i].Origins...)
	}
	return raw
}
