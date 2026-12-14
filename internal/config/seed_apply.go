package config

// seed_apply.go — the FILE LAYER of the bootstrap seed: how one decoded
// gormlin.json is layered over the defaults, and the two derived-path rules that
// layering has to respect.
//
// Gormlin-native; nothing ported. The earlier implementation loaded one TOON struct with no
// separate bootstrap layer and no per-field source record.
//
// Named split of internal/config/seed.go at the apply boundary, for the
// 300-line file limit. seed.go keeps the file schema, the decode table and Seed's own
// layer order; this file is applyFileConfig and the two helpers only it uses.
// seed_authority_fields.go holds the ruling-71 keys' apply, which applyFileConfig
// ends by calling, and the audit that decides which keys those are.
//
// Every assignment records its layer in `from` under the field name
// renderedSources uses (seed_render.go), because a boot receipt that named a
// value without naming where it came from would leave an operator unable to tell
// a configured selection from a default.

import "path/filepath"

func applyFileConfig(cfg *Config, from map[string]string, file fileConfig) error {
	if file.Composer != nil {
		cfg.Composer = cloneComposer(file.Composer)
		from["Composer"] = "file"
	}
	if file.Storage != nil {
		if err := ValidateStorageSettings(*file.Storage); len(err) > 0 {
			return &FieldError{Field: "storage." + err[0].Field, Reason: err[0].Message}
		}
		cfg.Storage = cloneStorage(file.Storage)
		from["Storage"] = "file"
	}
	if file.AgentsCanReadPrivateTabs != nil {
		cfg.DisablePrivateTabAgentAccess = !*file.AgentsCanReadPrivateTabs
		from["AgentsCanReadPrivateTabs"] = "file"
	}
	if file.ShowThinkingByDefault != nil {
		cfg.HideThinkingByDefault = !*file.ShowThinkingByDefault
		from["ShowThinkingByDefault"] = "file"
	}
	if file.BrowserSidebarCollapsedByDefault != nil {
		cfg.BrowserTrailCollapsedByDefault = *file.BrowserSidebarCollapsedByDefault
		from["BrowserSidebarCollapsedByDefault"] = "file"
	}
	if file.DataRoot != nil {
		applyDataRoot(cfg, from, *file.DataRoot, "file")
	}
	if file.ShellUDF != nil {
		cfg.ShellUDF = *file.ShellUDF
		from["ShellUDF"] = "file"
	}
	if file.CodexHome != nil {
		cfg.CodexHome = *file.CodexHome
		from["CodexHome"] = "file"
	}
	if file.ClaudeCredentialsPath != nil {
		cfg.ClaudeCredentialsPath = *file.ClaudeCredentialsPath
		from["ClaudeCredentialsPath"] = "file"
	}
	if file.BrowserHomepage != nil {
		cfg.BrowserHomepage = *file.BrowserHomepage
		from["BrowserHomepage"] = "file"
	}
	if file.BrowserSearchURLPrefix != nil {
		if err := validateBrowserSearchPrefix(*file.BrowserSearchURLPrefix); err != nil {
			return err
		}
		cfg.BrowserSearchURLPrefix = *file.BrowserSearchURLPrefix
		from["BrowserSearchURLPrefix"] = "file"
	}
	if file.BrowserSidebarWidth != nil {
		cfg.BrowserSidebarWidth = *file.BrowserSidebarWidth
		from["BrowserSidebarWidth"] = "file"
	}
	if file.LoggingLevel != nil {
		cfg.LoggingLevel = *file.LoggingLevel
		from["LoggingLevel"] = "file"
	}
	if file.LoggingFormat != nil {
		cfg.LoggingFormat = *file.LoggingFormat
		from["LoggingFormat"] = "file"
	}
	if file.LoggingFilePath != nil {
		cfg.LoggingFilePath = *file.LoggingFilePath
		from["LoggingFilePath"] = "file"
	}
	if file.LoggingRetentionBudgetBytes != nil {
		cfg.LoggingRetentionBudgetBytes = *file.LoggingRetentionBudgetBytes
		from["LoggingRetentionBudgetBytes"] = "file"
	}
	if file.LoggingRetentionDays != nil {
		cfg.LoggingRetentionDays = *file.LoggingRetentionDays
		from["LoggingRetentionDays"] = "file"
	}
	if file.DAGReplayTotalBytes != nil {
		cfg.DAGReplayTotalBytes = *file.DAGReplayTotalBytes
		from["DAGReplayTotalBytes"] = "file"
	}
	if file.DAGReplayMaxRecords != nil {
		cfg.DAGReplayMaxRecords = *file.DAGReplayMaxRecords
		from["DAGReplayMaxRecords"] = "file"
	}
	if file.DAGReplayPerRunBytes != nil {
		cfg.DAGReplayPerRunBytes = *file.DAGReplayPerRunBytes
		from["DAGReplayPerRunBytes"] = "file"
	}
	if file.DAGReplayTotalBytes != nil || file.DAGReplayMaxRecords != nil || file.DAGReplayPerRunBytes != nil {
		if err := validateDAGReplayLimits(*cfg); err != nil {
			return err
		}
	}
	if file.ComposerHistoryEntries != nil {
		cfg.ComposerHistoryEntries = *file.ComposerHistoryEntries
		from["ComposerHistoryEntries"] = "file"
		if err := validateComposerHistory(*cfg); err != nil {
			return err
		}
	}
	if file.Onboarding != nil {
		cfg.Onboarding = *file.Onboarding
		from["Onboarding"] = "file"
	}
	if file.PersonName != nil {
		cfg.PersonName = NormalizePersonName(*file.PersonName)
		from["PersonName"] = "file"
	}
	if file.PageAccessibilityPolicy != nil {
		cfg.PageAccessibilityPolicy = *file.PageAccessibilityPolicy
		from["PageAccessibilityPolicy"] = "file"
	}
	if file.SessionMode != nil {
		cfg.SessionMode = *file.SessionMode
		from["SessionMode"] = "file"
	}
	if file.MaxTokens != nil {
		cfg.MaxTokens = *file.MaxTokens
		from["MaxTokens"] = "file"
	}
	if file.ThinkingLevel != nil {
		cfg.ThinkingLevel = *file.ThinkingLevel
		from["ThinkingLevel"] = "file"
	}
	if file.Temperature != nil {
		cfg.Temperature = *file.Temperature
		from["Temperature"] = "file"
	}
	if file.EditorExecutable != nil {
		cfg.EditorExecutable = *file.EditorExecutable
		from["EditorExecutable"] = "file"
	}
	if file.EditorArguments != nil {
		cfg.EditorArguments = cloneStrings(*file.EditorArguments)
		from["EditorArguments"] = "file"
	}
	if file.MemoryDatabaseDirectory != nil {
		cfg.MemoryDatabaseDirectory = *file.MemoryDatabaseDirectory
		from["MemoryDatabaseDirectory"] = "file"
	}
	if file.MemoryDefaultDatabase != nil {
		cfg.MemoryDefaultDatabase = *file.MemoryDefaultDatabase
		from["MemoryDefaultDatabase"] = "file"
	}
	if file.MemoryEmbeddingOllamaURL != nil {
		cfg.MemoryEmbeddingOllamaURL = *file.MemoryEmbeddingOllamaURL
		from["MemoryEmbeddingOllamaURL"] = "file"
	}
	if file.MemoryEmbeddingModel != nil {
		cfg.MemoryEmbeddingModel = *file.MemoryEmbeddingModel
		from["MemoryEmbeddingModel"] = "file"
	}
	if file.MemoryEmbeddingKeepAlive != nil {
		cfg.MemoryEmbeddingKeepAlive = *file.MemoryEmbeddingKeepAlive
		from["MemoryEmbeddingKeepAlive"] = "file"
	}
	if file.MemoryEmbeddingAccountID != nil {
		cfg.MemoryEmbeddingAccountID = *file.MemoryEmbeddingAccountID
		from["MemoryEmbeddingAccountID"] = "file"
	}
	if file.MemoryEmbeddingContextTokens != nil {
		cfg.MemoryEmbeddingContextTokens = *file.MemoryEmbeddingContextTokens
		from["MemoryEmbeddingContextTokens"] = "file"
	}
	if file.MemoryEmbeddingTimeout != nil {
		cfg.MemoryEmbeddingTimeout = *file.MemoryEmbeddingTimeout
		from["MemoryEmbeddingTimeout"] = "file"
	}
	if file.RoutingDecisionKeepAlive != nil {
		cfg.RoutingDecisionKeepAlive = *file.RoutingDecisionKeepAlive
		from["RoutingDecisionKeepAlive"] = "file"
	}
	if file.Tools != nil {
		if file.Tools.ExecRuntimes != nil {
			cfg.Tools.ExecRuntimes = make(map[string]string, len(*file.Tools.ExecRuntimes))
			for id, path := range *file.Tools.ExecRuntimes {
				cfg.Tools.ExecRuntimes[id] = path
			}
			from["Tools.ExecRuntimes"] = "file"
		}
		if file.Tools.Workspace != nil {
			cfg.Tools.WorkspaceRoot = *file.Tools.Workspace
			from["Tools.WorkspaceRoot"] = "file"
		}
	}
	if file.Debug != nil {
		setDebug(cfg, from, *file.Debug, "file")
	}
	if file.DebugModules != nil {
		cfg.DebugModules = append([]string(nil), (*file.DebugModules)...)
		from["DebugModules"] = "file"
	}
	if file.SkillsDirectories != nil {
		if err := validateSkillsDirectories(*file.SkillsDirectories); err != nil {
			return err
		}
		cfg.SkillsDirectories = cloneStrings(*file.SkillsDirectories)
		from["SkillsDirectories"] = "file"
	}
	return applyAuthorityFileFields(cfg, from, file.authorityFileFields)
}

func applyDataRoot(cfg *Config, from map[string]string, root, source string) {
	oldRoot := cfg.DataRoot
	shellDerived := cfg.ShellUDF == "" || cfg.ShellUDF == filepath.Join(oldRoot, "shell-udf")
	*cfg = cfg.WithDataRoot(root)
	from["DataRoot"] = source
	if shellDerived {
		from["ShellUDF"] = source
	}
}

func setDebug(cfg *Config, from map[string]string, raw, source string) {
	// Keep the unparsed flag/file value intact. ParseDebugFlag is the single
	// owner of turning this raw selection into diagnostic module names.
	cfg.DebugModules = []string{raw}
	from["DebugModules"] = source
}
