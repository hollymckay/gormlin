package seam

import "context"

// ProviderAccountUpdateSchema is the one Admin command that changes an
// already-enrolled provider account as a whole: switch it off and on, remove
// it, or put a different key on it. Enrollment (route-enroll.v2, onboarding
// api-key) still owns creating accounts; this never creates one.
const ProviderAccountUpdateSchema = "gormlin.provider.account.update.v1"

// ProviderAccountAction is the closed action vocabulary of the account update.
type ProviderAccountAction string

const (
	// ProviderAccountDisable keeps the account, its routes, models and payer
	// lane, and stops publishing its routes. Nothing bills it while disabled.
	ProviderAccountDisable ProviderAccountAction = "disable"
	// ProviderAccountEnable publishes a disabled account's routes again.
	ProviderAccountEnable ProviderAccountAction = "enable"
	// ProviderAccountRemove deletes the account, its routes, models, credential
	// references and unused payer lanes from the provider graph, and erases any
	// key material Gormlin stored for it.
	ProviderAccountRemove ProviderAccountAction = "remove"
	// ProviderAccountReplaceKey puts a different API key on the account's
	// existing source (or replaces an already-pasted token). The account,
	// payer lane, routes and models keep their identities.
	ProviderAccountReplaceKey ProviderAccountAction = "replace_key"
	// ProviderAccountProbe is the operator-run dialect probe of an
	// OpenAI-compatible account: it lists models, sends one tiny streamed chat
	// to Model (with one possible token-parameter retry), records qualified route
	// observations and returns the report. Each request may bill; it never runs on its own.
	ProviderAccountProbe ProviderAccountAction = "probe"
	// ProviderAccountSetPrice sets the price of an OpenAI-compatible account:
	// PriceSource, and the two typed prices exactly when it is operator. Only
	// the route's price changes. A host that is not on this computer is refused
	// a source that gives no price.
	// With Model set it edits one row of the typed table instead: operator
	// with both prices sets Model's row, unpriced removes it; Model "*" is the
	// account-wide row. A model with no row and no "*" row is unpriced.
	ProviderAccountSetPrice ProviderAccountAction = "set_price"
)

// Valid reports whether the action is in the closed vocabulary.
func (a ProviderAccountAction) Valid() bool {
	switch a {
	case ProviderAccountDisable, ProviderAccountEnable, ProviderAccountRemove, ProviderAccountReplaceKey, ProviderAccountProbe, ProviderAccountSetPrice:
		return true
	}
	return false
}

// ProviderAccountUpdate is one operator Save on one account. Secret is present
// only for replace_key; the host zeroes its copy after use and it never reaches
// a log, a receipt, a reply or a topology.
type ProviderAccountUpdate struct {
	CommandID OpaqueID              `json:"command_id"`
	AccountID string                `json:"account_id"`
	Action    ProviderAccountAction `json:"action"`
	Secret    string                `json:"secret,omitempty"`
	// Model names the exact model for the probe chat and any parameter retry,
	// or the price-table row a set_price edits ("*" for the account-wide row).
	Model string `json:"model,omitempty"`
	// PriceSource and the operator prices are set only for set_price; the
	// prices are decimal dollars per million tokens, 0 or more.
	PriceSource              CompatPriceSource `json:"price_source,omitempty"`
	OperatorInputPerMillion  string            `json:"operator_input_per_million,omitempty"`
	OperatorOutputPerMillion string            `json:"operator_output_per_million,omitempty"`
}

// ProviderAccountUpdateReply is the applied receipt plus the current topology.
// Probe replies can instead carry an observed unsaved/pending outcome; inspect
// Probe.SaveState before interpreting revision, receipt or topology as applied.
// Notices name every side effect the operator should know about, in the
// closed vocabulary below, so a surface never has to infer one.
type ProviderAccountUpdateReply struct {
	SchemaVersion     string                `json:"schema_version"`
	CommandID         OpaqueID              `json:"command_id"`
	AccountID         string                `json:"account_id"`
	Action            ProviderAccountAction `json:"action"`
	ReceiptID         OpaqueID              `json:"receipt_id"`
	ResultingRevision uint64                `json:"resulting_revision"`
	// KeyVerified is true when replace_key listed the provider's models with
	// the new key before it was saved. False with a KeyCause means the key was
	// saved without that proof (the provider could not be reached); a rejected
	// key is never saved.
	KeyVerified bool                    `json:"key_verified,omitempty"`
	KeyCause    string                  `json:"key_cause,omitempty"`
	ModelCount  int                     `json:"model_count,omitempty"`
	Notices     []ProviderAccountNotice `json:"notices"`
	// RouteNotices names each of the account's routes an Enable left switched
	// off, and why, so "Account enabled" is never the whole story.
	RouteNotices []ProviderAccountRouteNotice `json:"route_notices"`
	// SignInLocation is the Codex sign-in folder a Remove erased or, for the
	// Codex CLI's own home, deliberately kept (see the sign-in notices).
	SignInLocation string           `json:"sign_in_location,omitempty"`
	Topology       ProviderTopology `json:"topology"`
	// Probe is set only for the probe action.
	Probe *CompatProbeReport `json:"probe,omitempty"`
}

// CompatProbeReport is what the operator-run probe saw. Fields it could not
// observe are reported as unknown, never as a guess.
type CompatProbeReport struct {
	// queued/running retain the synchronous command owner, including usage I/O;
	// pending is settings reconciliation. None imply that no request took place.
	SaveState          string   `json:"save_state"`
	SaveCause          string   `json:"save_cause,omitempty"`
	SavedRevision      uint64   `json:"saved_revision,omitempty"`
	CommandID          OpaqueID `json:"command_id"`
	AccountID          string   `json:"account_id"`
	RouteID            string   `json:"route_instance_id"`
	BillingLaneID      string   `json:"billing_lane_id,omitempty"`
	ObservedRevision   uint64   `json:"observed_revision"`
	ObservedGeneration int      `json:"observed_generation"`
	ObservedAt         string   `json:"observed_at"`
	// Complete means execution did not abort; StepsSucceeded qualifies its result.
	Complete       bool                 `json:"complete"`
	StepsSucceeded bool                 `json:"steps_succeeded"`
	Host           string               `json:"host"`
	Model          string               `json:"model"`
	ModelCount     int                  `json:"model_count"`
	Steps          []CompatProbeStep    `json:"steps"`
	Attempts       []CompatProbeAttempt `json:"attempts"`
	Dialect        []CompatDialectView  `json:"dialect"`
	// Account is set when the host exposes account state (OpenRouter /key).
	Account *CompatAccountView `json:"account,omitempty"`
}

type CompatProbeStep struct {
	Name       string `json:"name"`
	OK         bool   `json:"ok"`
	Cause      string `json:"cause,omitempty"`
	DurationMS int64  `json:"duration_ms"`
}

// CompatDialectView is one dialect field after the probe: Previous is the
// state:value it held before, so a declared value the probe contradicts is
// visible to the operator.
type CompatDialectView struct {
	Name     CompatDialectName  `json:"name"`
	State    CompatDialectState `json:"state"`
	Value    string             `json:"value,omitempty"`
	Previous string             `json:"previous,omitempty"`
}

type CompatAccountView struct {
	Label          string   `json:"label,omitempty"`
	LimitRemaining *float64 `json:"limit_remaining,omitempty"`
	UsageDaily     *float64 `json:"usage_daily,omitempty"`
	UsageWeekly    *float64 `json:"usage_weekly,omitempty"`
	UsageMonthly   *float64 `json:"usage_monthly,omitempty"`
	IsFreeTier     *bool    `json:"is_free_tier,omitempty"`
	ObservedAt     string   `json:"observed_at"`
}

// ProviderAccountRouteNotice is one route an Enable could not switch back on.
// Cause is closed: route_type_not_registered | route_settings_missing.
type ProviderAccountRouteNotice struct {
	RouteInstanceID string                          `json:"route_instance_id"`
	Label           string                          `json:"label"`
	Cause           ProviderAccountRouteNoticeCause `json:"cause"`
}

// ProviderAccountNotice is the closed notice vocabulary of
// ProviderAccountUpdateReply.Notices.
type ProviderAccountNotice string

const (
	// AccountNoticeDefaultCleared: the account held the conversation default
	// model; the default was cleared rather than moved to another payer.
	AccountNoticeDefaultCleared ProviderAccountNotice = "conversation_default_cleared"
	// AccountNoticeFallbacksRemoved: fallback steps that pointed at the removed
	// account's models were removed.
	AccountNoticeFallbacksRemoved ProviderAccountNotice = "fallback_steps_removed"
	// AccountNoticeSourceConverted: the account read its key from an
	// environment variable and now reads the pasted key Gormlin stores for it.
	AccountNoticeSourceConverted ProviderAccountNotice = "source_converted_to_pasted_key"
	// AccountNoticeMaterialUnlinked: this profile no longer references the key.
	// Previously published protected versions remain for copied profiles/backups.
	AccountNoticeMaterialUnlinked ProviderAccountNotice = "stored_key_unlinked"
	// AccountNoticeMaterialErased: stored key material was erased on removal.
	AccountNoticeMaterialErased ProviderAccountNotice = "stored_key_erased"
	// AccountNoticeMaterialNotErased: the removed account's stored key reference
	// could not be removed; the host log names the source.
	AccountNoticeMaterialNotErased ProviderAccountNotice = "stored_key_not_erased"
	// AccountNoticeSignInErased: the Codex sign-in Gormlin created for the
	// removed account (its ChatGPT login) was erased (SignInLocation).
	AccountNoticeSignInErased ProviderAccountNotice = "codex_sign_in_erased"
	// AccountNoticeSignInNotErased: that sign-in folder could not be erased
	// and still holds the login (SignInLocation).
	AccountNoticeSignInNotErased ProviderAccountNotice = "codex_sign_in_not_erased"
	// AccountNoticeSignInKept: the removed account read the Codex CLI's own
	// sign-in, which Codex itself still uses, so it was left in place.
	AccountNoticeSignInKept ProviderAccountNotice = "codex_cli_sign_in_kept"
	// AccountNoticeRoutesLeftDisabled: Enable left routes off (RouteNotices).
	AccountNoticeRoutesLeftDisabled ProviderAccountNotice = "routes_left_disabled"
)

// ProviderAccountRouteNoticeCause is why an Enable left a route switched off.
type ProviderAccountRouteNoticeCause string

const (
	RouteNoticeTypeNotRegistered ProviderAccountRouteNoticeCause = "route_type_not_registered"
	RouteNoticeSettingsMissing   ProviderAccountRouteNoticeCause = "route_settings_missing"
)

// ProviderAccountAdmin owns provider account updates.
type ProviderAccountAdmin interface {
	UpdateProviderAccount(context.Context, ProviderAccountUpdate, SurfaceEndpoint) (ProviderAccountUpdateReply, error)
}
