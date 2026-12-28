package sso

import "github.com/jeffpierce/gormlin/internal/seam"

// SchemaSecureBrowsing is the Admin surface: one schema for the read query,
// the save, sign-in, cancel and sign-out commands, and their replies.
const SchemaSecureBrowsing = "gormlin.sso.secure_browsing.v1"

// Action names what a request does. "read" is a query; the rest are commands.
type Action string

const (
	ActionRead         Action = "read"
	ActionSave         Action = "save"
	ActionSignIn       Action = "sign_in"
	ActionCancelSignIn Action = "cancel_sign_in"
	ActionSignOut      Action = "sign_out"
)

// Request is what the page sends. Settings is used by save.
type Request struct {
	Action    Action        `json:"action"`
	CommandID seam.OpaqueID `json:"command_id,omitempty"`
	Settings  *Settings     `json:"settings,omitempty"`
}

// Reply is the full Admin view after any action.
type Reply struct {
	SchemaVersion string        `json:"schema_version"`
	CommandID     seam.OpaqueID `json:"command_id"`
	// Settings is the saved section; when it is invalid, the raw section and
	// ConfigError naming the cause, so Admin can show and fix it.
	Settings     Settings     `json:"settings"`
	ConfigError  string       `json:"config_error,omitempty"`
	Registration Registration `json:"registration"`
	Session      SessionView  `json:"session"`
}

// Registration is what the identity provider's app registration must list.
type Registration struct {
	Platform    string `json:"platform"`
	RedirectURI string `json:"redirect_uri"`
	ManifestKey string `json:"manifest_key"`
	Scopes      string `json:"scopes"`
}

// SessionState is the identity authority's state.
type SessionState string

const (
	StateNotConfigured SessionState = "not_configured"
	StateConfigInvalid SessionState = "config_invalid"
	StateSignedOut     SessionState = "signed_out"
	StateRestoring     SessionState = "restoring"
	StateSigningIn     SessionState = "signing_in"
	StateSignedIn      SessionState = "signed_in"
)

// SessionView is the signed-in identity for display. Name and
// PreferredUsername are shown in Admin only; they are never logged.
type SessionView struct {
	State             SessionState `json:"state"`
	Name              string       `json:"name,omitempty"`
	PreferredUsername string       `json:"preferred_username,omitempty"`
	Roles             []string     `json:"roles"`
	// ReachOrigins is the union of the reach origins for Roles.
	ReachOrigins []string `json:"reach_origins"`
	// ExpiresAt is the ID token's expiry (RFC 3339); it is refreshed before then.
	ExpiresAt string `json:"expires_at,omitempty"`
	// Cause is why the last sign-in, refresh or session ended, when it failed.
	Cause string `json:"cause,omitempty"`
	// PersistError is set when the refresh token cannot be sealed on disk, so
	// the session lasts only while Gormlin runs.
	PersistError string `json:"persist_error,omitempty"`
}

// registration is fixed by this package's redirect listener.
func registration() Registration {
	return Registration{Platform: "Mobile and desktop applications", RedirectURI: RegisteredRedirectURI,
		ManifestKey: "publicClient.redirectUris", Scopes: Scopes}
}
