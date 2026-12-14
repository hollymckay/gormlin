package seam

import (
	"context"
	"time"
)

const (
	CodeConfigStale       Code = "ERR-CONFIG-STALE"
	CodeConfigInvalid     Code = "ERR-CONFIG-INVALID"
	CodeConfigConflict    Code = "ERR-CONFIG-COMMAND-CONFLICT"
	CodeRequestLimit      Code = "ERR-REQUEST-LIMIT"
	CodePolicyUnavailable Code = "ERR-POLICY-UNAVAILABLE"
)

type RequestLimitScope struct {
	AccountID       string `json:"account_id"`
	RouteInstanceID string `json:"route_instance_id"`
	// ModelBindingID is retained for historical binding-scoped rules. New
	// route/model rules leave it empty and name VendorModelID plus mode.
	ModelBindingID string        `json:"model_binding_id,omitempty"`
	VendorModelID  string        `json:"vendor_model_id,omitempty"`
	ExecutionMode  ExecutionMode `json:"execution_mode,omitempty"`
	BillingLaneID  string        `json:"billing_lane_id"`
	IntendedClass  string        `json:"intended_class"`
}

type RequestLimitRule struct {
	PolicyID     string            `json:"policy_id"`
	Scope        RequestLimitScope `json:"scope"`
	Enabled      bool              `json:"enabled"`
	RequestLimit int64             `json:"request_limit"`
	WindowStart  time.Time         `json:"window_start"`
	WindowEnd    time.Time         `json:"window_end"`
	// Period makes the count start again each day, week or month inside the
	// window (CeilingPeriodAt); empty is one count over the whole window.
	Period         string `json:"period,omitempty"`
	InactiveReason string `json:"inactive_reason,omitempty"`
}

type RequestLimitBinding struct {
	Scope         RequestLimitScope `json:"scope"`
	Label         string            `json:"label"`
	AccountLabel  string            `json:"account_label"`
	Model         string            `json:"model"`
	ExecutionMode ExecutionMode     `json:"execution_mode"`
}

// GeneralSettings exposes General settings that have live host consumers.
type GeneralSettings struct {
	DefaultPermissionTier            PermissionTier            `json:"default_permission_tier"`
	ConversationPermissionTiers      map[string]PermissionTier `json:"conversation_permission_tiers,omitempty"`
	StandingAgentPermissionTiers     map[string]PermissionTier `json:"standing_agent_permission_tiers,omitempty"`
	AgentsCanReadPrivateTabs         bool                      `json:"agents_can_read_private_tabs"`
	BlockPopupsInPrivateTabs         bool                      `json:"block_popups_in_private_tabs"`
	ShowThinkingByDefault            bool                      `json:"show_thinking_by_default"`
	BrowserSidebarCollapsedByDefault bool                      `json:"browser_sidebar_collapsed_by_default"`
	BrowserSearchURLPrefix           string                    `json:"browser_search_url_prefix"`
	BrowserSidebarWidth              int                       `json:"browser_sidebar_width"`
	WorkspaceRoot                    string                    `json:"workspace_root"`
	BrowserHomepage                  string                    `json:"browser_homepage"`
	// BrowserDownloadDirectory is the Admin download folder; empty means the
	// system Downloads folder, which BrowserDownloadDefaultDirectory names
	// (empty when it cannot be found).
	BrowserDownloadDirectory        string               `json:"browser_download_directory"`
	BrowserDownloadDefaultDirectory string               `json:"browser_download_default_directory"`
	LoggingLevel                    string               `json:"logging_level"`
	LoggingFormat                   string               `json:"logging_format"`
	LoggingFilePath                 string               `json:"logging_file_path"`
	LoggingRetentionBudgetBytes     int64                `json:"logging_retention_budget_bytes"`
	LoggingRetentionDays            int                  `json:"logging_retention_days"`
	DAGReplayTotalBytes             int64                `json:"dag_replay_total_bytes"`
	DAGReplayMaxRecords             int                  `json:"dag_replay_max_records"`
	DAGReplayPerRunBytes            int64                `json:"dag_replay_per_run_bytes"`
	ComposerHistoryEntries          int                  `json:"composer_history_entries"`
	SessionMode                     string               `json:"session_mode"`
	Onboarding                      OnboardingPreference `json:"onboarding"`
	// PersonName is what the person asked their agents to call them; empty is not set.
	// It is personal data: diagnostics carry only whether it is set and its length.
	PersonName                   string                  `json:"person_name"`
	PageAccessibilityPolicy      PageAccessibilityPolicy `json:"page_accessibility_policy"`
	MaxTokens                    int64                   `json:"max_tokens"`
	SessionBudgetTokens          int64                   `json:"session_budget_tokens"`
	ThinkingLevel                string                  `json:"thinking_level"`
	Temperature                  float64                 `json:"temperature"`
	EditorExecutable             string                  `json:"editor_executable"`
	EditorArguments              []string                `json:"editor_arguments"`
	MemoryDatabaseDirectory      string                  `json:"memory_database_directory"`
	MemoryDefaultDatabase        string                  `json:"memory_default_database"`
	MemoryEmbeddingOllamaURL     string                  `json:"memory_embedding_ollama_url"`
	MemoryEmbeddingModel         string                  `json:"memory_embedding_model"`
	MemoryEmbeddingKeepAlive     string                  `json:"memory_embedding_keep_alive"`
	MemoryEmbeddingAccountID     string                  `json:"memory_embedding_account_id"`
	MemoryEmbeddingContextTokens int                     `json:"memory_embedding_context_tokens"`
	MemoryEmbeddingTimeout       int                     `json:"memory_embedding_timeout"`
	// RoutingDecisionKeepAlive is the Ollama keep_alive Auto sends with each
	// router decision ("30m": unload after 30 idle minutes, "-1m": keep
	// loaded, "0": unload after every decision).
	RoutingDecisionKeepAlive string `json:"routing_decision_keep_alive"`
	// WebSearchBraveKeyConfigured reports that a Brave key is stored; the key itself is never in the view.
	WebSearchBraveKeyConfigured bool                      `json:"web_search_brave_key_configured"`
	ContextCompaction           ContextCompactionSettings `json:"context_compaction"`
	// FullInputWindowAccounts is projected read-only from the provider graph:
	// the accounts whose operator opted into a model's full documented input
	// window past its long-context price tier (Admin > Providers). It rides
	// here so admission reads it atomically with the revision; GeneralPatch
	// never edits it (account_full_input_window patch does).
	FullInputWindowAccounts []OpaqueID `json:"full_input_window_accounts,omitempty"`
	// ImageGenerationAccounts is the same read-only projection for the hosted
	// image generation opt-in (account_image_generation.go).
	ImageGenerationAccounts []OpaqueID `json:"image_generation_accounts,omitempty"`
	// AboutDatabase is projected read-only from the Palace profiles: the database
	// the setup profile routes the about role to (SetupAboutDatabase), or empty.
	AboutDatabase string `json:"about_database,omitempty"`
}

type GeneralPatch struct {
	DefaultPermissionTier            *PermissionTier `json:"default_permission_tier,omitempty"`
	AgentsCanReadPrivateTabs         *bool           `json:"agents_can_read_private_tabs,omitempty"`
	BlockPopupsInPrivateTabs         *bool           `json:"block_popups_in_private_tabs,omitempty"`
	ShowThinkingByDefault            *bool           `json:"show_thinking_by_default,omitempty"`
	BrowserSidebarCollapsedByDefault *bool           `json:"browser_sidebar_collapsed_by_default,omitempty"`
	BrowserSearchURLPrefix           *string         `json:"browser_search_url_prefix,omitempty"`
	BrowserSidebarWidth              *int            `json:"browser_sidebar_width,omitempty"`
	WorkspaceRoot                    *string         `json:"workspace_root,omitempty"`
	BrowserHomepage                  *string         `json:"browser_homepage,omitempty"`
	// BrowserDownloadDirectory: an existing, writable absolute folder, or "" for
	// the system Downloads folder.
	BrowserDownloadDirectory    *string               `json:"browser_download_directory,omitempty"`
	LoggingLevel                *string               `json:"logging_level,omitempty"`
	LoggingFormat               *string               `json:"logging_format,omitempty"`
	LoggingFilePath             *string               `json:"logging_file_path,omitempty"`
	LoggingRetentionBudgetBytes *int64                `json:"logging_retention_budget_bytes,omitempty"`
	LoggingRetentionDays        *int                  `json:"logging_retention_days,omitempty"` // 1 to 3650; shortening it removes older logs
	DAGReplayTotalBytes         *int64                `json:"dag_replay_total_bytes,omitempty"`
	DAGReplayMaxRecords         *int                  `json:"dag_replay_max_records,omitempty"`
	DAGReplayPerRunBytes        *int64                `json:"dag_replay_per_run_bytes,omitempty"`
	ComposerHistoryEntries      *int                  `json:"composer_history_entries,omitempty"` // 1 to 65536 sent messages kept for Up/Down recall
	SessionMode                 *string               `json:"session_mode,omitempty"`
	Onboarding                  *OnboardingPreference `json:"onboarding,omitempty"`
	// PersonName sets what the agents call the person; an empty string clears it.
	PersonName                   *string                  `json:"person_name,omitempty"`
	PageAccessibilityPolicy      *PageAccessibilityPolicy `json:"page_accessibility_policy,omitempty"`
	MaxTokens                    *int64                   `json:"max_tokens,omitempty"`
	SessionBudgetTokens          *int64                   `json:"session_budget_tokens,omitempty"`
	ThinkingLevel                *string                  `json:"thinking_level,omitempty"`
	Temperature                  *float64                 `json:"temperature,omitempty"`
	EditorExecutable             *string                  `json:"editor_executable,omitempty"`
	EditorArguments              *[]string                `json:"editor_arguments,omitempty"`
	MemoryDatabaseDirectory      *string                  `json:"memory_database_directory,omitempty"`
	MemoryDefaultDatabase        *string                  `json:"memory_default_database,omitempty"`
	MemoryEmbeddingOllamaURL     *string                  `json:"memory_embedding_ollama_url,omitempty"`
	MemoryEmbeddingModel         *string                  `json:"memory_embedding_model,omitempty"`
	MemoryEmbeddingKeepAlive     *string                  `json:"memory_embedding_keep_alive,omitempty"`
	MemoryEmbeddingAccountID     *string                  `json:"memory_embedding_account_id,omitempty"`
	MemoryEmbeddingContextTokens *int                     `json:"memory_embedding_context_tokens,omitempty"`
	MemoryEmbeddingTimeout       *int                     `json:"memory_embedding_timeout,omitempty"`
	RoutingDecisionKeepAlive     *string                  `json:"routing_decision_keep_alive,omitempty"`
	// WebSearchBraveKey is write-only; an empty string clears the stored key.
	WebSearchBraveKey *string                    `json:"web_search_brave_key,omitempty"`
	ContextCompaction *ContextCompactionSettings `json:"context_compaction,omitempty"`
}

// ConfigView exposes only the implemented, non-secret control surface.
type ConfigView struct {
	ExecRuntimes          map[string]string         `json:"exec_runtimes"`
	ExecRuntimeState      *ExecRuntimeSnapshot      `json:"exec_runtime_state,omitempty"`
	Composer              ComposerSettings          `json:"composer"`
	ModelPicker           ModelPickerPrefs          `json:"model_picker"`
	Revision              uint64                    `json:"revision"`
	Rules                 []RequestLimitRule        `json:"rules"`
	TimeRules             []TimeLimitRule           `json:"time_rules"`
	MoneyRules            []MoneyLimitRule          `json:"money_rules"`
	Accounts              []ConfigAccount           `json:"accounts"`
	DebugModules          []string                  `json:"debug_modules"`
	SkillsDirectories     []string                  `json:"skills_directories"`
	PalaceToolFaces       []FaceConfig              `json:"palace_tool_faces"`
	PalaceProfiles        []PalaceProfile           `json:"palace_profiles"`
	PalaceProfileStatus   PalaceProfileStatus       `json:"palace_profile_status"`
	MCPServers            []MCPServerView           `json:"mcp_servers"`
	BillingSources        []BillingSourceConfig     `json:"billing_sources"`
	ReviewCoAuthorLines   []string                  `json:"review_co_author_lines"`
	ComputerUseHolders    []string                  `json:"computer_use_holders"`
	PagePermissions       []PagePermissionRule      `json:"page_permissions"`
	DebugModuleRegistry   []string                  `json:"debug_module_registry"`
	StandingAgents        []StandingAgentDefinition `json:"standing_agents"`
	StandingAgentRefusals []StandingAgentRefusal    `json:"standing_agent_refusals,omitempty"`
	// CredentialStore names the platform store protecting provider keys and MCP
	// secrets; CredentialNotices lists the secrets it could not protect, each
	// with its cause (Admin shows them; they are never a hold).
	CredentialStore   string          `json:"credential_store,omitempty"`
	CredentialNotices []string        `json:"credential_notices,omitempty"`
	General           GeneralSettings `json:"general"`
	// Security is the operator's permission rules, per-agent sandboxes and
	// per-agent egress (security_config.go). An empty table is omitted on the
	// wire and read as empty.
	Security SecurityConfig `json:"security"`
	// ComposerPermissionTier is the gormlin.config.read.v1 projection resolved for its conversation_id.
	ComposerPermissionTier *ResolvedPermissionTier `json:"composer_permission_tier,omitempty"`
	// StandingAgentFullAuthority is the operator's saved set of extra grants.
	StandingAgentFullAuthority map[OpaqueID]bool `json:"standing_agent_full_authority,omitempty"`
}

type ConfigPatch struct {
	StandingAgentFullAuthority *StandingAgentFullAuthorityEdit `json:"standing_agent_full_authority,omitempty"`
	// ExecRuntimes replaces the desired named interpreter overrides. An empty
	// map clears overrides; nil leaves them unchanged. Unavailable paths remain
	// saved and observed-unresolved, without changing a different runtime.
	ExecRuntimes *map[string]string `json:"exec_runtimes,omitempty"`
	Composer     *ComposerSettings  `json:"composer,omitempty"`
	// ModelPicker replaces the operator pins and recents whole (model_picker_prefs.go).
	ModelPicker       *ModelPickerPrefs `json:"model_picker,omitempty"`
	RequestLimit      *RequestLimitRule `json:"request_limit,omitempty"`
	TimeLimit         *TimeLimitRule    `json:"time_limit,omitempty"`
	MoneyLimit        *MoneyLimitRule   `json:"money_limit,omitempty"`
	DebugModules      *[]string         `json:"debug_modules,omitempty"`
	SkillsDirectories *[]string         `json:"skills_directories,omitempty"`
	General           *GeneralPatch     `json:"general,omitempty"`
	// PalaceToolFace is the whole `palace.tool_face` selection, edited as one
	// value rather than field by field: Enabled, Listen, Families and
	// HookEnabled are applied together by internal/toolface's Rebind, which
	// stops the old listener and binds the new one in one step, so a per-field
	// patch would mean one rebind per field and an intermediate face nobody
	// asked for. It is a sibling of General rather than a member of it because
	// the General panel is the settings surface and a face is an integration.
	PalaceToolFace *FaceConfig `json:"palace_tool_face,omitempty"`
	// PalaceToolFaces is the whole `palace_tool_faces` list: one swap, each face's Access and Families
	// deep-copied, validated as one list. It replaces the single-face field above,
	// which the configuration authority now refuses by name.
	PalaceToolFaces *[]FaceConfig `json:"palace_tool_faces,omitempty"`
	// PalaceSimilarity is the whole `palace.similarity` knob set,
	// edited as one value for the same reason PalaceToolFace is: the similarity
	// projection reads all four at rebuild start and a live edit is a discard
	// and rebuild through BuiltUnder.ConfigRevision, so a per-knob patch would
	// mean one whole-corpus rebuild per knob and an intermediate policy nobody
	// asked for.
	PalaceSimilarity *PalaceSimilarityPolicy `json:"palace_similarity,omitempty"`
	// PalaceProfiles is the whole `palace.profiles` list.
	// The list is the value: a profile is identified by
	// its name and order is observable, so there is no per-profile patch.
	PalaceProfiles *[]PalaceProfile `json:"palace_profiles,omitempty"`
	// MCPServer adds, edits or removes one saved MCP server by name, against
	// the live list (config_items.go). There is no whole-list MCP patch: a
	// whole list sent from a stale read erased servers added meanwhile.
	MCPServer *MCPServerItemPatch `json:"mcp_server,omitempty"`
	// BillingSources replaces the ordered non-secret source list; nil leaves it unchanged.
	BillingSources *[]BillingSourceConfig `json:"billing_sources,omitempty"`
	// ReviewCoAuthorLines replaces the ordered review-landing trailer list; nil leaves it unchanged.
	ReviewCoAuthorLines *[]string `json:"review_co_author_lines,omitempty"`
	// ComputerUseHolders replaces the standing agents allowed to hold
	// computer_use; nil leaves it unchanged and an empty list means none may.
	ComputerUseHolders *[]string `json:"computer_use_holders,omitempty"`
	// AccountShortname edits one account's explicit shortname. It is one account
	// at a time because the refusal is per name: an operator renaming one account
	// must not lose the edit because a different account collided.
	AccountShortname *AccountShortnameEdit `json:"account_shortname,omitempty"`
	// AccountFullInputWindow turns one account's full-input-window opt-in on
	// or off (account_window_policy.go).
	AccountFullInputWindow *AccountFullInputWindowEdit `json:"account_full_input_window,omitempty"`
	// AccountImageGeneration turns one account's hosted image generation
	// opt-in on or off (account_image_generation.go).
	AccountImageGeneration *AccountImageGenerationEdit `json:"account_image_generation,omitempty"`
	AccountPlanCredit      *AccountPlanCreditEdit      `json:"account_plan_credit,omitempty"`
	// ConversationPermissionTier changes one conversation's selection or
	// clears it when Tier is omitted.
	ConversationPermissionTier  *ConversationPermissionTierEdit  `json:"conversation_permission_tier,omitempty"`
	StandingAgentPermissionTier *StandingAgentPermissionTierEdit `json:"standing_agent_permission_tier,omitempty"`
	// PagePermission sets or clears one stored web-page permission decision.
	PagePermission *PagePermissionEdit `json:"page_permission,omitempty"`
	// Security replaces the whole security section: rules, sandboxes and egress
	// are edited as one validated value, so a patch cannot leave an agent with a
	// container sandbox and no image. Nil leaves it unchanged.
	Security *SecurityConfig `json:"security,omitempty"`
	// Storage replaces the whole retention threshold set (storage.go). Nil leaves it unchanged.
	Storage *StorageSettings `json:"storage,omitempty"`
}

// ConfigApplyCommand applies Patch to the live settings revision, whatever
// revision the caller last read: there is no expected revision to match.
type ConfigApplyCommand struct {
	CommandID OpaqueID    `json:"command_id"`
	Patch     ConfigPatch `json:"patch"`
	// Source and endpoint are stamped by the trusted entry point.
	Source    string           `json:"-"`
	Endpoint  *SurfaceEndpoint `json:"-"`
	FileInput *ConfigFileInput `json:"-"`
}

// ConfigApplyReceipt: ObservedRevision is the live revision the patch was
// applied to and ResultingRevision the one it made (equal when nothing
// changed, nil when rejected). Item names the item a per-item patch changed.
type ConfigApplyReceipt struct {
	CommandID         OpaqueID          `json:"command_id"`
	ObservedRevision  uint64            `json:"observed_revision"`
	ResultingRevision *uint64           `json:"resulting_revision"`
	Item              *ConfigItemChange `json:"item,omitempty"`
	Outcome           string            `json:"outcome"`
	ErrorCode         Code              `json:"error_code,omitempty"`
	Message           string            `json:"message"`
	ConsumerErrors    []string          `json:"consumer_errors"`
}

type ConfigControl interface {
	ReadConfig(context.Context) (ConfigView, error)
	ApplyConfig(context.Context, ConfigApplyCommand) (ConfigApplyReceipt, error)
}
