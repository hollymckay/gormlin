package config

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"sort"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Flags contains the configuration values that the command line can seed.
// Debug is intentionally kept raw; the diagnostic package owns its parsing.
type Flags struct {
	DataRoot       string
	DataRootSource string
	Debug          string
	DebugSet       bool
	LogLevel       string // already validated by the CLI: trace, debug, info, warn or error
	LogLevelSet    bool
}

// Source records which input supplied one effective configuration field.
type Source struct {
	Field string
	From  string
	Value string
}

type fileConfig struct {
	inputDigest                      string
	keyDigests                       map[string]string
	inputFields                      []seam.ConfigFileValue
	issues                           []fileInputIssue
	DataRoot                         *string                `json:"data_root"`
	Debug                            *string                `json:"debug"`
	DebugModules                     *[]string              `json:"debug_modules"`
	SkillsDirectories                *[]string              `json:"skills.dirs"`
	ShellUDF                         *string                `json:"shell_udf"`
	CodexHome                        *string                `json:"codex_home"`
	ClaudeCredentialsPath            *string                `json:"claude_credentials_path"`
	BrowserHomepage                  *string                `json:"browser_homepage"`
	BrowserSearchURLPrefix           *string                `json:"browser_search_url_prefix"`
	BrowserSidebarWidth              *int                   `json:"browser_sidebar_width"`
	LoggingLevel                     *string                `json:"logging_level"`
	LoggingFormat                    *string                `json:"logging_format"`
	LoggingFilePath                  *string                `json:"logging_file_path"`
	LoggingRetentionBudgetBytes      *int64                 `json:"logging_retention_budget_bytes"`
	LoggingRetentionDays             *int                   `json:"logging_retention_days"`
	DAGReplayTotalBytes              *int64                 `json:"dag_replay_total_bytes"`
	DAGReplayMaxRecords              *int                   `json:"dag_replay_max_records"`
	DAGReplayPerRunBytes             *int64                 `json:"dag_replay_per_run_bytes"`
	ComposerHistoryEntries           *int                   `json:"composer_history_entries"`
	SessionMode                      *string                `json:"session_mode"`
	Onboarding                       *string                `json:"onboarding"`
	PersonName                       *string                `json:"person_name"`
	PageAccessibilityPolicy          *string                `json:"page_accessibility_policy"`
	MaxTokens                        *int64                 `json:"max_tokens"`
	ThinkingLevel                    *string                `json:"thinking_level"`
	Temperature                      *float64               `json:"temperature"`
	EditorExecutable                 *string                `json:"editor_executable"`
	EditorArguments                  *[]string              `json:"editor_arguments"`
	MemoryDatabaseDirectory          *string                `json:"memory_database_directory"`
	MemoryDefaultDatabase            *string                `json:"memory_default_database"`
	MemoryEmbeddingOllamaURL         *string                `json:"memory_embedding_ollama_url"`
	MemoryEmbeddingModel             *string                `json:"memory_embedding_model"`
	MemoryEmbeddingKeepAlive         *string                `json:"memory_embedding_keep_alive"`
	MemoryEmbeddingAccountID         *string                `json:"memory_embedding_account_id"`
	MemoryEmbeddingContextTokens     *int                   `json:"memory_embedding_context_tokens"`
	MemoryEmbeddingTimeout           *int                   `json:"memory_embedding_timeout"`
	RoutingDecisionKeepAlive         *string                `json:"routing_decision_keep_alive"`
	Tools                            *toolsFileConfig       `json:"tools"`
	Composer                         *seam.ComposerSettings `json:"composer"`
	Storage                          *seam.StorageSettings  `json:"storage"`
	AgentsCanReadPrivateTabs         *bool                  `json:"agents_can_read_private_tabs"`
	ShowThinkingByDefault            *bool                  `json:"show_thinking_by_default"`
	BrowserSidebarCollapsedByDefault *bool                  `json:"browser_sidebar_collapsed_by_default"`
	// authorityFileFields carries authority-owned keys this schema was missing.
	// seed_authority_fields.go holds the audit that says why each belongs here.
	// It is embedded rather than listed here so
	// the audit and the schema it produced stay in one file.
	authorityFileFields
}

// toolsFileConfig is the file schema for Config.Tools: the
// tools.exec.runtimes.<id> keys as an object plus tools.workspace.
type toolsFileConfig struct {
	ExecRuntimes *map[string]string `json:"exec_runtimes"`
	Workspace    *string            `json:"workspace"`
}

// UnmarshalJSON decodes one already-isolated file key, retaining its typed parse
// error so the shared reader can skip it without losing valid sibling keys.
func (f *fileConfig) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	keys := make([]string, 0, len(fields))
	for name := range fields {
		keys = append(keys, name)
	}
	sort.Strings(keys)
	seen := make(map[string]struct{}, len(fields))
	for _, name := range keys {
		field, ok := fileConfigFieldByName(name)
		if !ok {
			// The outer per-key reader records this as a skipped key and continues.
			return &FieldError{Field: name, Reason: "unknown field"}
		}
		if _, duplicate := seen[field.canonical]; duplicate {
			return &FieldError{Field: field.canonical, Reason: "multiple aliases name the same setting"}
		}
		seen[field.canonical] = struct{}{}
		if fileJSONValueIsNull(fields[name]) {
			return &FieldError{Field: field.canonical, Reason: "null is not supported; omit the key or provide an explicit value"}
		}
		if err := json.Unmarshal(fields[name], field.target(f)); err != nil {
			return fmt.Errorf("%s: %w", field.canonical, err)
		}
	}
	return nil
}

// SeedWithOptions may defer legacy model resolution; only OpenAuthorityWithOptions decides first seed.
func SeedWithOptions(flags Flags, options InitialSeedOptions, log *slog.Logger) (Config, []Source, error) {
	cfg := PathDefaults()
	from := map[string]string{
		"DataRoot":                    "default",
		"DebugModules":                "default",
		"ShellUDF":                    "default",
		"CodexHome":                   "default",
		"ClaudeCredentialsPath":       "default",
		"BrowserHomepage":             "default",
		"BrowserSearchURLPrefix":      "default",
		"BrowserSidebarWidth":         "default",
		"LoggingLevel":                "default",
		"LoggingFormat":               "default",
		"LoggingFilePath":             "default",
		"LoggingRetentionBudgetBytes": "default",
		"LoggingRetentionDays":        "default",
		"DAGReplayTotalBytes":         "default", "DAGReplayMaxRecords": "default", "DAGReplayPerRunBytes": "default",
		"ComposerHistoryEntries":           "default",
		"SessionMode":                      "default",
		"Onboarding":                       "default",
		"PersonName":                       "default",
		"PageAccessibilityPolicy":          "default",
		"MaxTokens":                        "default",
		"ThinkingLevel":                    "default",
		"Temperature":                      "default",
		"ContextCompaction":                "default",
		"EditorExecutable":                 "default",
		"EditorArguments":                  "default",
		"MemoryEmbeddingOllamaURL":         "default",
		"MemoryEmbeddingModel":             "default",
		"MemoryEmbeddingKeepAlive":         "default",
		"MemoryEmbeddingAccountID":         "default",
		"MemoryEmbeddingContextTokens":     "default",
		"MemoryEmbeddingTimeout":           "default",
		"RoutingDecisionKeepAlive":         "default",
		"Bindings":                         "default",
		"Composer":                         "default",
		"Storage":                          "default",
		"AgentsCanReadPrivateTabs":         "default",
		"ShowThinkingByDefault":            "default",
		"BrowserSidebarCollapsedByDefault": "default",
		"PalaceToolFaces":                  "default",
		"PalaceSimilarity":                 "default",
		"PalaceProfiles":                   "default",
		"MCPServers":                       "default",
		"BillingSources":                   "default",
		"ReviewCoAuthorLines":              "default",
		"ComputerUseHolders":               "default",
		"PagePermissions":                  "default",
	}

	dataRoot := cfg.DataRoot
	if flags.DataRoot != "" {
		dataRoot = flags.DataRoot
	}
	file, present, err := readFileConfig(dataRoot)
	if err == nil && (present || !options.FreshEmptyProviders) {
		cfg = Defaults()
	}
	cfg.BootstrapConfigPath = filepath.Join(dataRoot, "gormlin.json")
	cfg.BootstrapInputDigest = file.inputDigest
	if err != nil {
		return Config{}, nil, err
	}
	if log == nil {
		log = slog.Default()
	}
	for _, issue := range file.issues {
		if isObsoleteCronKey(issue.Field) {
			warnObsoleteCronKey(log, "gormlin.json", issue.Field)
			continue
		}
		log.Warn("bootstrap configuration key skipped", "effect", "the skipped key is not applied", "module", "config", "field", issue.Field, "cause", issue.Cause)
	}
	if present {
		input := &seam.ConfigFileInput{Digest: file.inputDigest, Fields: cloneFileValues(file.inputFields)}
		var skipped []fileInputIssue
		var applied map[string]string
		cfg, skipped, applied, err = applyBootstrapFileInput(cfg, input, true)
		if err != nil {
			return Config{}, nil, err
		}
		for key, source := range applied {
			from[key] = source
		}
		noteLegacyFaceSeed(log, file, applied)
		for _, issue := range skipped {
			log.Warn("bootstrap configuration key skipped", "effect", "the skipped key is not applied", "module", "config", "field", issue.Field, "cause", issue.Cause)
		}
	}
	cfg.BootstrapFileDigest = file.inputDigest
	if flags.DataRoot != "" {
		source := flags.DataRootSource
		if source == "" {
			source = "flag"
		}
		applyDataRoot(&cfg, from, flags.DataRoot, source)
	}
	if flags.DebugSet {
		setDebug(&cfg, from, flags.Debug, "flag")
	}
	if flags.LogLevelSet {
		cfg.LoggingLevel = flags.LogLevel
		from["LoggingLevel"] = "flag"
	}

	if err := cfg.Validate(); err != nil {
		return Config{}, nil, err
	}
	// Explicit bootstrap/import retains model resolution. The absent-file
	// candidate must not depend on a chosen model before canonical state opens.
	if present || !options.FreshEmptyProviders {
		if err := cfg.ResolveModels(log); err != nil {
			return Config{}, nil, err
		}
	}

	sources := renderedSources(cfg, from)
	if log == nil {
		log = slog.Default()
	}
	for _, source := range sources {
		log.Info("configuration field", "module", "config", "field", source.Field,
			"value", source.Value, "source", source.From)
	}
	return cfg, sources, nil
}
