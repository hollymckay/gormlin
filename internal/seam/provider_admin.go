package seam

import (
	"context"
	"time"
)

// ProviderAdminReader is the read-only provider topology boundary used by the
// diagnostic bridge. Implementations may observe durable configuration and
// runtime values, but never perform provider, credential-source, or process
// work while answering this query.
type ProviderAdminReader interface {
	ReadProviderTopology(context.Context) (ProviderTopology, error)
}

// ProviderPlanCreditReader reads only configured Ollama plan coordinates; it
// performs no runtime or credential observation.
type ProviderPlanCreditReader interface {
	ReadProviderPlanCreditAccounts(context.Context) ([]ProviderTopologyAccount, error)
}

const ProviderTopologySchema = "gormlin.provider.topology.read.v2"

// ProviderTopologyState is the runtime's state as the topology read observed it.
type ProviderTopologyState string

const (
	TopologyStateConfigured       ProviderTopologyState = "configured"
	TopologyStateActive           ProviderTopologyState = "active"
	TopologyStateHeld             ProviderTopologyState = "held"
	TopologyStateClosed           ProviderTopologyState = "closed"
	TopologyStateUnavailable      ProviderTopologyState = "unavailable"
	TopologyStateRevisionMismatch ProviderTopologyState = "revision_mismatch"
)

// ProviderBindingStatus is one model binding's activation state.
type ProviderBindingStatus string

const (
	TopologyBindingConfigured ProviderBindingStatus = "configured"
	TopologyBindingActivated  ProviderBindingStatus = "activated"
	TopologyBindingHeld       ProviderBindingStatus = "held"
)

// ProviderRouteAvailability is a route's published availability.
type ProviderRouteAvailability string

const (
	RouteAvailabilityActive      ProviderRouteAvailability = "active"
	RouteAvailabilityUnavailable ProviderRouteAvailability = "unavailable"
	RouteAvailabilityDisabled    ProviderRouteAvailability = "disabled"
	RouteAvailabilityPending     ProviderRouteAvailability = "pending"
)

// ProviderCredentialSourceClass says where a credential is read from, never the
// credential itself.
type ProviderCredentialSourceClass string

const (
	CredentialSourceClassEnvironment   ProviderCredentialSourceClass = "environment"
	CredentialSourceClassPastedKey     ProviderCredentialSourceClass = "pasted_key"
	CredentialSourceClassSignInFile    ProviderCredentialSourceClass = "sign_in_file"
	CredentialSourceClassLocalEndpoint ProviderCredentialSourceClass = "local_endpoint"
)

// ProviderSignInState is a Codex sign-in's observed state.
type ProviderSignInState string

const (
	SignInStateChatGPT     ProviderSignInState = "chatgpt"
	SignInStateNotSignedIn ProviderSignInState = "not_signed_in"
	SignInStateNotChatGPT  ProviderSignInState = "not_chatgpt"
	SignInStateUnreadable  ProviderSignInState = "unreadable"
)

// ProviderSignInNoticeCause is the closed cause of a payer problem with a sign-in.
type ProviderSignInNoticeCause string

const (
	SignInNoticeNotSignedIn  ProviderSignInNoticeCause = "not_signed_in"
	SignInNoticeNotChatGPT   ProviderSignInNoticeCause = "not_chatgpt"
	SignInNoticeUnreadable   ProviderSignInNoticeCause = "unreadable"
	SignInNoticeSharedSignIn ProviderSignInNoticeCause = "shared_sign_in"
	SignInNoticeSharedLogin  ProviderSignInNoticeCause = "shared_login"
	SignInNoticeLoginChanged ProviderSignInNoticeCause = "login_changed"
)

// ProviderTopology is an explicit, sanitized projection. It intentionally
// does not embed providerconfig.Desired or providerruntime.BindingSnapshot:
// both contain fields whose future additions must not silently cross the
// bridge.
type ProviderTopology struct {
	SchemaVersion   string                           `json:"schema_version"`
	ConfigRevision  uint64                           `json:"config_revision"`
	RuntimeRevision uint64                           `json:"runtime_revision"`
	RuntimeState    ProviderTopologyState            `json:"runtime_state"`
	Vendors         []ProviderTopologyVendor         `json:"vendors"`
	Accounts        []ProviderTopologyAccount        `json:"accounts"`
	BillingLanes    []ProviderTopologyBillingLane    `json:"billing_lanes"`
	Credentials     []ProviderTopologyCredential     `json:"credentials"`
	Routes          []ProviderTopologyRoute          `json:"routes"`
	Bindings        []ProviderTopologyBinding        `json:"bindings"`
	RuntimeBindings []ProviderTopologyRuntimeBinding `json:"runtime_bindings"`
	Resources       []ProviderTopologyResource       `json:"resources"`
	Holds           []ProviderTopologyHold           `json:"holds"`
}

type ProviderTopologyVendor struct {
	ID      string `json:"vendor_id"`
	Label   string `json:"label"`
	Enabled bool   `json:"enabled"`
}

type ProviderTopologyAccount struct {
	ID       string `json:"account_id"`
	VendorID string `json:"vendor_id"`
	Label    string `json:"label"`
	Purpose  string `json:"purpose"`
	Enabled  bool   `json:"enabled"`
	// ImageGeneration is the account's hosted image generation opt-in
	// (account_image_generation.go), so the composer can say it is off.
	ImageGeneration        bool                  `json:"image_generation,omitempty"`
	PlanCreditPlan         PlanCreditPlan        `json:"plan_credit_plan,omitempty"`
	PlanCreditBillingDay   *int                  `json:"plan_credit_billing_day,omitempty"`
	PlanCreditCustomAmount string                `json:"plan_credit_custom_amount,omitempty"`
	PlanCredit             *PlanCreditProjection `json:"plan_credit,omitempty"`
}

type ProviderTopologyBillingLane struct {
	ID            string `json:"billing_lane_id"`
	Label         string `json:"label"`
	IntendedClass string `json:"intended_class"`
}

type ProviderTopologyCredential struct {
	ID        string `json:"credential_reference_id"`
	AccountID string `json:"account_id"`
	SourceID  string `json:"source_id"`
	Enabled   bool   `json:"enabled"`
	// SourceClass says where the credential is read from, without the
	// credential: environment | pasted_key | sign_in_file | local_endpoint.
	// Empty when the stored account could not be read.
	SourceClass ProviderCredentialSourceClass `json:"source_class,omitempty"`
	// SourceKind is the registered source kind id (no material).
	SourceKind string `json:"source_kind,omitempty"`
	// EnvironmentName is the variable NAME an environment source reads.
	EnvironmentName string `json:"environment_name,omitempty"`
	// SignInLocation is the directory holding a sign-in file source (a Codex
	// home or the Claude Code config directory). A path, never its contents.
	SignInLocation string `json:"sign_in_location,omitempty"`
	// SignInState is a Codex sign-in's observed state: chatgpt |
	// not_signed_in | not_chatgpt | unreadable. Empty for other sources.
	SignInState ProviderSignInState `json:"sign_in_state,omitempty"`
	// SignInEmail is the email a ChatGPT sign-in's account last named. A label
	// for the person, never an identity.
	SignInEmail string `json:"sign_in_email,omitempty"`
	// SignInLogin is a short non-reversible fingerprint of the ChatGPT login
	// the sign-in last held (never the account identifier), and since when.
	SignInLogin      string     `json:"sign_in_login,omitempty"`
	SignInLoginSince *time.Time `json:"sign_in_login_since,omitempty"`
	// SignInPreviousLogin is the login it held before its last change.
	SignInPreviousLogin string     `json:"sign_in_previous_login,omitempty"`
	SignInLoginChanged  *time.Time `json:"sign_in_login_changed_at,omitempty"`
	// SignInNotice is one sentence naming a payer problem with this account's
	// sign-in; SignInNoticeCause is its closed cause: not_signed_in |
	// not_chatgpt | unreadable | shared_sign_in | shared_login | login_changed.
	SignInNotice      string                    `json:"sign_in_notice,omitempty"`
	SignInNoticeCause ProviderSignInNoticeCause `json:"sign_in_notice_cause,omitempty"`
	// AccessExpiresAt is when a sign-in file's current access token stops
	// being accepted; ExpiryCause says why it could not be read. Neither is set
	// for environment or pasted keys, which do not expire.
	AccessExpiresAt *time.Time `json:"access_expires_at,omitempty"`
	ExpiryCause     string     `json:"expiry_cause,omitempty"`
}

type ProviderTopologyRoute struct {
	ID                 string                    `json:"route_instance_id"`
	AccountID          string                    `json:"account_id"`
	TypeID             string                    `json:"route_type_id"`
	CredentialID       string                    `json:"credential_reference_id"`
	BillingLaneID      string                    `json:"billing_lane_id,omitempty"`
	Modes              []ExecutionMode           `json:"execution_modes"`
	Label              string                    `json:"label"`
	Enabled            bool                      `json:"enabled"`
	Generation         int                       `json:"generation"`
	Availability       ProviderRouteAvailability `json:"availability"`
	UnavailableCause   string                    `json:"unavailable_cause,omitempty"`
	UnavailableMessage string                    `json:"unavailable_message,omitempty"`
	UnavailableAt      string                    `json:"unavailable_at,omitempty"`
	Readiness          ProviderReadiness         `json:"readiness"`
	Evidence           ProviderReadinessEvidence `json:"evidence"`
	Cause              string                    `json:"cause,omitempty"`
	// Compat is set only on an OpenAI-compatible route: the non-secret facts
	// Admin shows for it. It never carries a key.
	Compat *CompatRouteView `json:"compat,omitempty"`
}

// CompatModelPriceView is one typed per-model price, decimal USD per million tokens.
type CompatModelPriceView struct {
	Model            string `json:"model"`
	InputPerMillion  string `json:"input_per_million"`
	OutputPerMillion string `json:"output_per_million"`
}

// CompatRouteView is the non-secret registration of one OpenAI-compatible route.
// OnThisComputer and ReadsPriceList are the host's own answers to what decides
// the price choices Admin offers for it; the operator prices are set when the
// price source is operator.
type CompatRouteView struct {
	DisplayName              string            `json:"display_name"`
	HostKind                 CompatHostKind    `json:"host_kind"`
	BaseURL                  string            `json:"base_url"`
	PriceSource              CompatPriceSource `json:"price_source"`
	OperatorInputPerMillion  string            `json:"operator_input_per_million,omitempty"`
	OperatorOutputPerMillion string            `json:"operator_output_per_million,omitempty"`
	// ModelPrices is the typed per-model table, sorted by model. A model's
	// row prices it ahead of the account-wide pair above; a model with
	// neither is unpriced.
	ModelPrices    []CompatModelPriceView `json:"model_prices"`
	OnThisComputer bool                   `json:"on_this_computer"`
	ReadsPriceList bool                   `json:"reads_price_list"`
	// PublishedPrices is whether Gormlin tracks this host's published price
	// page (Fireworks): only then is the published price source offered.
	PublishedPrices bool                `json:"published_prices"`
	Dialect         []CompatDialectView `json:"dialect"`
}

type ProviderTopologyBinding struct {
	ID                    string                `json:"model_binding_id"`
	RouteID               string                `json:"route_instance_id"`
	AccountID             string                `json:"account_id"`
	RouteTypeID           string                `json:"route_type_id"`
	RouteGeneration       int                   `json:"route_generation"`
	VendorModelID         string                `json:"vendor_model_id"`
	Mode                  ExecutionMode         `json:"execution_mode"`
	BillingLaneID         string                `json:"billing_lane_id"`
	Label                 string                `json:"label"`
	Enabled               bool                  `json:"enabled"`
	Status                ProviderBindingStatus `json:"status"`
	HoldCause             string                `json:"hold_cause,omitempty"`
	CredentialReferenceID string                `json:"credential_reference_id,omitempty"`
	CredentialGeneration  int64                 `json:"credential_generation,omitempty"`
	ResolverRevision      int64                 `json:"resolver_revision,omitempty"`
	SourceRevision        int64                 `json:"source_revision,omitempty"`
	ReferenceRevision     int64                 `json:"reference_revision,omitempty"`
	GrantRevision         int64                 `json:"grant_revision,omitempty"`
	PinID                 string                `json:"pin_id,omitempty"`
	PinRevision           int64                 `json:"pin_revision,omitempty"`
	SubjectNamespace      string                `json:"subject_namespace,omitempty"`
}

type ProviderTopologyRuntimeBinding struct {
	ModelBindingID        string               `json:"model_binding_id"`
	AccountID             string               `json:"account_id"`
	RouteID               string               `json:"route_instance_id"`
	RouteTypeID           string               `json:"route_type_id"`
	RouteGeneration       int                  `json:"route_generation"`
	VendorModelID         string               `json:"vendor_model_id"`
	Mode                  ExecutionMode        `json:"execution_mode"`
	VendorID              string               `json:"vendor_id"`
	AccountLabel          string               `json:"account_label"`
	BillingLaneID         string               `json:"billing_lane_id"`
	IntendedClass         string               `json:"intended_class"`
	ConfiguredAuthSource  string               `json:"configured_auth_source"`
	CredentialReferenceID string               `json:"credential_reference_id"`
	CredentialGeneration  int64                `json:"credential_generation"`
	PinID                 string               `json:"pin_id"`
	PinRevision           int64                `json:"pin_revision"`
	ExpectedAuthClass     AuthClass            `json:"expected_auth_class"`
	NativeHome            NativeHomeProjection `json:"native_home"`
	CredentialExpiresAt   *time.Time           `json:"credential_expires_at,omitempty"`
}

// NativeHomeProjection is deliberately smaller than the affinity's internal
// identity and contains no path, process, token, or provider subject.
type NativeHomeProjection struct {
	LayoutVersion uint32 `json:"layout_version"`
	HomeID        string `json:"home_id"`
	AccountID     string `json:"account_id"`
	Namespace     string `json:"namespace"`
	PinID         string `json:"pin_id"`
	PinRevision   int64  `json:"pin_revision"`
}

type ProviderTopologyResource struct {
	RouteID              string `json:"route_instance_id"`
	Generation           int    `json:"generation"`
	CredentialGeneration int64  `json:"credential_generation,omitempty"`
	Status               string `json:"status"`
	Active               bool   `json:"active"`
	CandidatePins        int    `json:"candidate_pins"`
	LeaseCount           int    `json:"lease_count"`
	RetirementFailed     bool   `json:"retirement_failed"`
}

type ProviderTopologyHold struct {
	TargetID string `json:"target_id"`
	Cause    string `json:"cause"`
}
