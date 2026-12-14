package config

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"

	"github.com/jeffpierce/gormlin/contracts/catalog"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Config is the process configuration snapshot used by the clean-room
// application. Bindings are loaded from the embedded provider catalogs rather
// than duplicated as configuration constants.
type Config struct {
	BootstrapConfigPath  string
	BootstrapInputDigest string
	BootstrapFileDigest  string            `json:"BootstrapFileDigest,omitempty"`
	BootstrapFileLayer   map[string]string `json:"BootstrapFileLayer,omitempty"`
	DataRoot             string
	DebugModules         []string
	// ReviewCoAuthorLines supplies complete Co-Authored-By trailers for review landings.
	ReviewCoAuthorLines []string `json:"review_co_author_lines,omitempty"`
	// ComputerUseHolders lists the standing agents allowed to hold computer_use.
	// An explicit empty list means no agent may.
	ComputerUseHolders []string `json:"computer_use_holders"`
	// PagePermissions are the operator's stored web-page permission decisions
	// (Always allow / Block per origin and permission); see page_permissions.go.
	PagePermissions []seam.PagePermissionRule `json:"page_permissions,omitempty"`
	// Nil keeps the profile-local default; an explicit empty slice disables roots.
	SkillsDirectories []string `json:"SkillsDirectories,omitempty"`
	ShellUDF          string
	CodexHome         string
	// ClaudeCredentialsPath reimplements the user-home path resolved by the
	// earlier implementation's Anthropic auth code.
	ClaudeCredentialsPath string
	// ProviderOrigin is immutable first-seed provenance, retained after enrollment.
	ProviderOrigin string `json:"ProviderOrigin,omitempty"`
	// Providers, when present, is the normalized provider authority view.
	// Config.Bindings is then a generated compatibility projection and is not
	// an independently editable source of provider intent. Nil preserves the
	// existing legacy catalog behavior exactly.
	Providers     *ProviderState `json:"Providers,omitempty"`
	Bindings      []catalog.ModelBinding
	RequestLimits []seam.RequestLimitRule
	TimeLimits    []seam.TimeLimitRule  `json:"TimeLimits,omitempty"`
	MoneyLimits   []seam.MoneyLimitRule `json:"MoneyLimits,omitempty"`
	// StandingAgentRevisions is retired: agents are Palace entries now (project lead,
	// 2026-10-27). The field stays only so older saved revisions still load;
	// nothing enumerates agents from it. Use Authority.ListStandingAgents.
	StandingAgentRevisions map[string]uint64
	// DefaultPermissionTier is the Admin General tier for new turns; a fresh data
	// root seeds full from PathDefaults.
	DefaultPermissionTier seam.PermissionTier `json:"DefaultPermissionTier,omitempty"`
	// ConversationPermissionTiers stores explicit per-conversation choices.
	ConversationPermissionTiers  map[string]seam.PermissionTier `json:"ConversationPermissionTiers,omitempty"`
	StandingAgentPermissionTiers map[string]seam.PermissionTier `json:"StandingAgentPermissionTiers,omitempty"`
	StandingAgentFullAuthority   map[seam.OpaqueID]bool         `json:"standing_agent_full_authority,omitempty"`
	// Tools carries the tools.* operator overrides.
	Tools ToolsConfig
	// Composer is consumed live by the message bar; nil preserves the default
	// for older profiles, while explicit zero disables the local send hold.
	Composer *seam.ComposerSettings `json:"composer,omitempty"`
	// Storage holds the retention thresholds (storage_general.go); nil means the defaults.
	Storage *seam.StorageSettings `json:"Storage,omitempty"`
	// ModelPicker holds the operator pins and recents (settings home).
	ModelPicker *seam.ModelPickerPrefs `json:"model_picker,omitempty"`
	// Security is the operator's live policy for permissions, sandboxes and egress.
	Security seam.SecurityConfig `json:"Security,omitzero"`
	// BrowserHomepage is read by the Browser pane at startup and on Home.
	BrowserHomepage        string `json:"BrowserHomepage,omitempty"`
	BrowserSearchURLPrefix string `json:"BrowserSearchURLPrefix,omitempty"`
	BrowserSidebarWidth    int    `json:"BrowserSidebarWidth,omitempty"`
	// BrowserDownloadDirectory is where browser downloads are saved, read at
	// each download. Empty means the operating system's Downloads folder.
	BrowserDownloadDirectory string `json:"BrowserDownloadDirectory,omitempty"`
	// The zero value preserves agent access by default, including older snapshots.
	DisablePrivateTabAgentAccess bool `json:"DisablePrivateTabAgentAccess,omitempty"`
	BlockPopupsInPrivateTabs     bool `json:"BlockPopupsInPrivateTabs,omitempty"`
	// LoggingLevel is consumed by diag.Handler's live level filter. Format and
	// file path are live sink-generation settings consumed by the host.
	LoggingLevel                string `json:"LoggingLevel,omitempty"`
	LoggingFormat               string `json:"LoggingFormat,omitempty"`
	LoggingFilePath             string `json:"LoggingFilePath,omitempty"`
	LoggingRetentionBudgetBytes int64  `json:"LoggingRetentionBudgetBytes,omitempty"`
	LoggingRetentionDays        int    `json:"LoggingRetentionDays,omitempty"` // rotated logs older than this are removed
	DAGReplayTotalBytes         int64  `json:"DAGReplayTotalBytes,omitempty"`
	DAGReplayMaxRecords         int    `json:"DAGReplayMaxRecords,omitempty"`
	DAGReplayPerRunBytes        int64  `json:"DAGReplayPerRunBytes,omitempty"`
	ComposerHistoryEntries      int    `json:"ComposerHistoryEntries,omitempty"` // sent messages the chat box recalls with Up/Down
	// SessionMode is consumed at shell startup by conversation_surface: auto
	// resumes the exact standing-route target; manual opens a new root.
	SessionMode string `json:"SessionMode,omitempty"`
	// Onboarding is a profile preference; it never admits or blocks normal work.
	Onboarding string `json:"onboarding,omitempty"`
	// PersonName is what the person asked their agents to call them (person_name.go).
	PersonName string `json:"PersonName,omitempty"`
	// PageAccessibilityPolicy stores the paired browser accessibility default
	// chosen during setup. The browser owns applying it and per-site overrides.
	PageAccessibilityPolicy string `json:"page_accessibility_policy,omitempty"`
	// MaxTokens is read by the message authority for each newly admitted turn.
	MaxTokens int64 `json:"MaxTokens,omitempty"`
	// SessionBudgetTokens is the per-conversation token budget (input plus
	// output) that raises warnings at 80% and 100%; 0 is off.
	SessionBudgetTokens int64 `json:"SessionBudgetTokens,omitempty"`
	// ThinkingLevel is read by the message authority for each newly admitted turn.
	ThinkingLevel string `json:"ThinkingLevel,omitempty"`
	// Temperature is a shared model default. Each provider route decides
	// whether it can apply the value; no adapter silently forces it.
	Temperature float64 `json:"Temperature,omitempty"`
	// Older snapshots preserve the shipped expanded-thinking default.
	HideThinkingByDefault          bool `json:"HideThinkingByDefault,omitempty"`
	BrowserTrailCollapsedByDefault bool `json:"BrowserTrailCollapsedByDefault,omitempty"`
	// EditorExecutable and EditorArguments are an explicit executable plus argv
	// boundary. The host never parses a shell command string.
	EditorExecutable         string   `json:"EditorExecutable,omitempty"`
	EditorArguments          []string `json:"EditorArguments,omitempty"`
	MemoryDatabaseDirectory  string   `json:"MemoryDatabaseDirectory,omitempty"`
	MemoryDefaultDatabase    string   `json:"MemoryDefaultDatabase,omitempty"`
	MemoryEmbeddingOllamaURL string   `json:"MemoryEmbeddingOllamaURL,omitempty"`
	MemoryEmbeddingModel     string   `json:"MemoryEmbeddingModel,omitempty"`
	MemoryEmbeddingKeepAlive string   `json:"MemoryEmbeddingKeepAlive,omitempty"`
	// MemoryEmbeddingAccountID selects a provider account (OpenAI format) as
	// the embedder; empty is the local Ollama at MemoryEmbeddingOllamaURL.
	MemoryEmbeddingAccountID string `json:"MemoryEmbeddingAccountID,omitempty"`
	// MemoryEmbeddingContextTokens is the embedder context window; 0 is the
	// model's own maximum. Otherwise 512 to the model's declared maximum.
	MemoryEmbeddingContextTokens int `json:"MemoryEmbeddingContextTokens,omitempty"`
	MemoryEmbeddingTimeout       int `json:"MemoryEmbeddingTimeout,omitempty"`
	// RoutingDecisionKeepAlive is the Ollama keep_alive sent with every Auto
	// router decision request: "30m" unloads the router after 30 idle minutes,
	// "-1m" keeps it loaded, "0" unloads it after every decision.
	RoutingDecisionKeepAlive string `json:"RoutingDecisionKeepAlive,omitempty"`
	// WebSearchBraveKey is the Brave Search API key web_search uses. Plaintext in
	// memory, protected on disk (web_search_key.go); never shown by the view.
	WebSearchBraveKey string `json:"WebSearchBraveKey,omitempty"`
	// Nil marks a legacy snapshot; explicit zero settings remain distinguishable.
	ContextCompaction *seam.ContextCompactionSettings `json:"ContextCompaction,omitempty"`
	// PalaceToolFaces is the `palace_tool_faces` list: one entry per Palace tool
	// face, each with its ID, listen address, served families, hook flag and
	// per-database access table.
	// It is the ONE authoritative list. nil means no list is stored and serves no
	// face; an explicit empty list means no faces. The retired single
	// `palace_tool_face` object is migrated into the list on read and boot and is
	// never written again (palace_tool_faces_migrate.go).
	//
	// The default is the ruled DISABLED face (palace_tool_face.go), so a fresh
	// install stores exactly what it stored before the list existed.
	// Startup precedence lives in cmd/gormlin/toolface.go, not here.
	// palace_tool_faces.go owns the validation and the whole-list apply.
	PalaceToolFaces []seam.FaceConfig `json:"palace_tool_faces"`
	// PalaceSimilarity is the `palace.similarity` knob set, read by
	// the similarity projection at rebuild start together with the revision it
	// was read at (BuiltUnder.ConfigRevision). Not omitempty for the same reason the
	// face list is not (nil and empty are different states): a persisted `{"threshold":0,…}` and an absent value
	// must not read the same, because a zero threshold admits every pair and an
	// absent value means the ruled default. internal/config/palace_similarity.go
	// owns the default, the validation and the whole-value apply.
	PalaceSimilarity seam.PalaceSimilarityPolicy `json:"PalaceSimilarity"`
	// PalaceProfiles is the `palace.profiles` list, read by scoped
	// bootstrap's ProfileSource and by the boot enumeration through the `standing` flag. The default is empty, so
	// omitempty is correct here: an absent list and a stored empty list are the
	// same state, "this install declares no profiles".
	// internal/config/palace_profiles.go owns the validation and the whole-list
	// apply.
	PalaceProfiles []seam.PalaceProfile `json:"PalaceProfiles,omitempty"`
	// Decode-only permission to retain this exact historically admitted list
	// for repair. Never serialized; strict explicit replacements clear it.
	palaceProfilesLegacyDigest string
	// MCPServers is the ordered external MCP client configuration. Public views
	// expose literal environment keys only; server settings live in this authority.
	MCPServers []seam.MCPServerConfig `json:"mcp_servers,omitempty"`
	// BillingSources holds non-secret source descriptors and environment key names.
	BillingSources []seam.BillingSourceConfig `json:"billing_sources,omitempty"`
}

// MarshalJSON preserves the legacy snapshot shape when Providers is nil. A
// normalized provider snapshot omits the duplicate top-level Bindings view;
// read/validation regenerates it from Providers.Desired and generations.
func (c Config) MarshalJSON() ([]byte, error) {
	type plainConfig Config
	raw, err := json.Marshal(plainConfig(c))
	if err != nil || (c.Providers == nil && !(c.SkillsDirectories != nil && len(c.SkillsDirectories) == 0)) {
		return raw, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	if c.Providers != nil {
		delete(fields, "Bindings")
	}
	// `omitempty` keeps legacy nil snapshots compact, but explicit [] means the
	// operator disabled skill roots and must survive a durable round trip.
	if c.SkillsDirectories != nil && len(c.SkillsDirectories) == 0 {
		fields["SkillsDirectories"] = json.RawMessage("[]")
	}
	return json.Marshal(fields)
}

// FieldError identifies one invalid configuration field.
type FieldError struct {
	Field  string
	Reason string
}

func (e *FieldError) Error() string {
	return e.Field + ": " + e.Reason
}

// WithDataRoot returns a copy using root and, unless overridden, paths derived
// from the previous DataRoot. A path is considered explicitly set when it is
// non-empty and differs from the old root's derived default; this comparison is
// intentional because exported fields can be changed directly by callers.
func (c Config) WithDataRoot(root string) Config {
	oldShellUDF := filepath.Join(c.DataRoot, "shell-udf")
	oldMemoryDir := filepath.Join(c.DataRoot, "memory")
	shellUDFWasExplicit := c.ShellUDF != "" && c.ShellUDF != oldShellUDF
	memoryWasExplicit := c.MemoryDatabaseDirectory != "" && c.MemoryDatabaseDirectory != oldMemoryDir

	c.DataRoot = root
	if !shellUDFWasExplicit {
		c.ShellUDF = filepath.Join(root, "shell-udf")
	}
	if !memoryWasExplicit {
		c.MemoryDatabaseDirectory = filepath.Join(root, "memory")
	}
	return c
}

// ResolveModels applies the per-binding model resolver (models.go) to every
// loaded binding and logs one boot receipt line per binding with the resolved
// model and the layer that supplied it. The operator override argument is
// empty for every binding because no config-file override field exists yet
// (models.go documents the planned keys; first-boot/onboarding will write
// them later per the project lead's 2026-09-16 ruling), so today's receipts normally read
// source=catalog. A binding that resolves to no model at all is a boot-time
// error — never a silently substituted default.
func (c *Config) ResolveModels(log *slog.Logger) error {
	if log == nil {
		log = slog.Default()
	}
	for i := range c.Bindings {
		b := &c.Bindings[i]
		resolved, err := ResolveModel(b.SelectionOrder, "")
		if err != nil {
			return fmt.Errorf("config: resolve model for binding %s: %w", b.SelectionOrder, err)
		}
		b.Coordinate.VendorModelID = resolved.ModelID
		b.ModelSelectionHold = false
		log.Info("boot receipt", "module", "config", "receipt", true, "stage", "model-resolve",
			"binding", string(b.SelectionOrder), "model_binding_id", string(b.Coordinate.ModelBindingID),
			"model", resolved.ModelID, "source", string(resolved.Source))
	}
	return nil
}
