package config

// fileConfigFields is the one registry for gormlin.json names, aliases, and
// typed decode targets. Canonical names are accepted by the decoder so the
// overlay can safely re-decode the normalized key.
type fileConfigField struct {
	canonical string
	aliases   []string
	target    func(*fileConfig) any
}

func fileField(canonical string, target func(*fileConfig) any, aliases ...string) fileConfigField {
	return fileConfigField{canonical: canonical, aliases: aliases, target: target}
}

var fileConfigFields = []fileConfigField{
	fileField("dataRoot", func(f *fileConfig) any { return &f.DataRoot }, "data_root", "DataRoot"),
	fileField("debug", func(f *fileConfig) any { return &f.Debug }, "Debug"),
	fileField("debugModules", func(f *fileConfig) any { return &f.DebugModules }, "debug_modules", "DebugModules"),
	fileField("skills.dirs", func(f *fileConfig) any { return &f.SkillsDirectories }, "skillsDirs", "SkillsDirs", "SkillsDirectories"),
	fileField("shellUDF", func(f *fileConfig) any { return &f.ShellUDF }, "shell_udf", "ShellUDF"),
	fileField("codexHome", func(f *fileConfig) any { return &f.CodexHome }, "codex_home", "CodexHome"),
	fileField("claudeCredentialsPath", func(f *fileConfig) any { return &f.ClaudeCredentialsPath }, "claude_credentials_path", "ClaudeCredentialsPath"),
	fileField("browserHomepage", func(f *fileConfig) any { return &f.BrowserHomepage }, "browser_homepage", "BrowserHomepage"),
	fileField("browserSearchURLPrefix", func(f *fileConfig) any { return &f.BrowserSearchURLPrefix }, "browser_search_url_prefix", "BrowserSearchURLPrefix"),
	fileField("browserSidebarWidth", func(f *fileConfig) any { return &f.BrowserSidebarWidth }, "browser_sidebar_width", "BrowserSidebarWidth"),
	fileField("loggingLevel", func(f *fileConfig) any { return &f.LoggingLevel }, "logging_level", "LoggingLevel"),
	fileField("loggingFormat", func(f *fileConfig) any { return &f.LoggingFormat }, "logging_format", "LoggingFormat"),
	fileField("loggingFilePath", func(f *fileConfig) any { return &f.LoggingFilePath }, "logging_file_path", "LoggingFilePath"),
	fileField("loggingRetentionBudgetBytes", func(f *fileConfig) any { return &f.LoggingRetentionBudgetBytes }, "logging_retention_budget_bytes", "LoggingRetentionBudgetBytes"),
	fileField("loggingRetentionDays", func(f *fileConfig) any { return &f.LoggingRetentionDays }, "logging_retention_days", "LoggingRetentionDays"),
	fileField("dagReplayTotalBytes", func(f *fileConfig) any { return &f.DAGReplayTotalBytes }, "dag_replay_total_bytes", "DAGReplayTotalBytes"),
	fileField("dagReplayMaxRecords", func(f *fileConfig) any { return &f.DAGReplayMaxRecords }, "dag_replay_max_records", "DAGReplayMaxRecords"),
	fileField("dagReplayPerRunBytes", func(f *fileConfig) any { return &f.DAGReplayPerRunBytes }, "dag_replay_per_run_bytes", "DAGReplayPerRunBytes"),
	fileField("composerHistoryEntries", func(f *fileConfig) any { return &f.ComposerHistoryEntries }, "composer_history_entries", "ComposerHistoryEntries"),
	fileField("sessionMode", func(f *fileConfig) any { return &f.SessionMode }, "session_mode", "SessionMode"),
	fileField("onboarding", func(f *fileConfig) any { return &f.Onboarding }, "Onboarding"),
	fileField("personName", func(f *fileConfig) any { return &f.PersonName }, "person_name", "PersonName"),
	fileField("pageAccessibilityPolicy", func(f *fileConfig) any { return &f.PageAccessibilityPolicy }, "page_accessibility_policy", "PageAccessibilityPolicy"),
	fileField("maxTokens", func(f *fileConfig) any { return &f.MaxTokens }, "max_tokens", "MaxTokens"),
	fileField("thinkingLevel", func(f *fileConfig) any { return &f.ThinkingLevel }, "thinking_level", "ThinkingLevel"),
	fileField("temperature", func(f *fileConfig) any { return &f.Temperature }, "Temperature"),
	fileField("editorExecutable", func(f *fileConfig) any { return &f.EditorExecutable }, "editor_executable", "EditorExecutable"),
	fileField("editorArguments", func(f *fileConfig) any { return &f.EditorArguments }, "editor_arguments", "EditorArguments"),
	fileField("memoryDatabaseDirectory", func(f *fileConfig) any { return &f.MemoryDatabaseDirectory }, "memory_database_directory", "MemoryDatabaseDirectory"),
	fileField("memoryDefaultDatabase", func(f *fileConfig) any { return &f.MemoryDefaultDatabase }, "memory_default_database", "MemoryDefaultDatabase"),
	fileField("memoryEmbeddingOllamaURL", func(f *fileConfig) any { return &f.MemoryEmbeddingOllamaURL }, "memory_embedding_ollama_url", "MemoryEmbeddingOllamaURL"),
	fileField("memoryEmbeddingModel", func(f *fileConfig) any { return &f.MemoryEmbeddingModel }, "memory_embedding_model", "MemoryEmbeddingModel"),
	fileField("memoryEmbeddingKeepAlive", func(f *fileConfig) any { return &f.MemoryEmbeddingKeepAlive }, "memory_embedding_keep_alive", "MemoryEmbeddingKeepAlive"),
	fileField("memoryEmbeddingAccountID", func(f *fileConfig) any { return &f.MemoryEmbeddingAccountID }, "memory_embedding_account_id", "MemoryEmbeddingAccountID"),
	fileField("memoryEmbeddingContextTokens", func(f *fileConfig) any { return &f.MemoryEmbeddingContextTokens }, "memory_embedding_context_tokens", "MemoryEmbeddingContextTokens"),
	fileField("memoryEmbeddingTimeout", func(f *fileConfig) any { return &f.MemoryEmbeddingTimeout }, "memory_embedding_timeout", "MemoryEmbeddingTimeout"),
	fileField("routingDecisionKeepAlive", func(f *fileConfig) any { return &f.RoutingDecisionKeepAlive }, "routing_decision_keep_alive", "RoutingDecisionKeepAlive"),
	fileField("tools", func(f *fileConfig) any { return &f.Tools }, "Tools"),
	fileField("composer", func(f *fileConfig) any { return &f.Composer }, "Composer"),
	fileField("storage", func(f *fileConfig) any { return &f.Storage }, "Storage"),
	fileField("agentsCanReadPrivateTabs", func(f *fileConfig) any { return &f.AgentsCanReadPrivateTabs }, "agents_can_read_private_tabs", "AgentsCanReadPrivateTabs"),
	fileField("showThinkingByDefault", func(f *fileConfig) any { return &f.ShowThinkingByDefault }, "show_thinking_by_default", "ShowThinkingByDefault"),
	fileField("browserSidebarCollapsedByDefault", func(f *fileConfig) any { return &f.BrowserSidebarCollapsedByDefault }, "browser_sidebar_collapsed_by_default", "BrowserSidebarCollapsedByDefault"),
	fileField("contextCompaction", func(f *fileConfig) any { return &f.ContextCompaction }, "context_compaction", "ContextCompaction"),
	fileField("defaultPermissionTier", func(f *fileConfig) any { return &f.authorityFileFields.DefaultPermissionTier }, "default_permission_tier", "DefaultPermissionTier"),
	fileField("standingAgentPermissionTiers", func(f *fileConfig) any { return &f.authorityFileFields.StandingAgentPermissionTiers }, "standing_agent_permission_tiers", "StandingAgentPermissionTiers"),
	fileField("conversationPermissionTiers", func(f *fileConfig) any { return &f.authorityFileFields.ConversationPermissionTiers }, "conversation_permission_tiers", "ConversationPermissionTiers"),
	fileField("palaceToolFace", func(f *fileConfig) any { return &f.authorityFileFields.PalaceToolFace }, "palace_tool_face", "PalaceToolFace"),
	fileField("palaceToolFaces", func(f *fileConfig) any { return &f.authorityFileFields.PalaceToolFaces }, "palace_tool_faces", "PalaceToolFaces"),
	fileField("palaceSimilarity", func(f *fileConfig) any { return &f.authorityFileFields.PalaceSimilarity }, "palace_similarity", "PalaceSimilarity"),
	fileField("palaceProfiles", func(f *fileConfig) any { return &f.authorityFileFields.PalaceProfiles }, "palace_profiles", "PalaceProfiles"),
	fileField("requestLimits", func(f *fileConfig) any { return &f.authorityFileFields.RequestLimits }, "request_limits", "RequestLimits"),
	fileField("timeLimits", func(f *fileConfig) any { return &f.authorityFileFields.TimeLimits }, "time_limits", "TimeLimits"),
	fileField("moneyLimits", func(f *fileConfig) any { return &f.authorityFileFields.MoneyLimits }, "money_limits", "MoneyLimits"),
	fileField("providerOrigin", func(f *fileConfig) any { return &f.authorityFileFields.ProviderOrigin }, "provider_origin", "ProviderOrigin"),
	fileField("providers", func(f *fileConfig) any { return &f.authorityFileFields.Providers }, "Providers"),
	fileField("standingAgentRevisions", func(f *fileConfig) any { return &f.authorityFileFields.StandingAgentRevisions }, "standing_agent_revisions", "StandingAgentRevisions"),
	fileField("mcpServers", func(f *fileConfig) any { return &f.authorityFileFields.MCPServers }, "mcp_servers", "MCPServers"),
	fileField("billingSources", func(f *fileConfig) any { return &f.authorityFileFields.BillingSources }, "billing_sources", "BillingSources"),
	fileField("reviewCoAuthorLines", func(f *fileConfig) any { return &f.authorityFileFields.ReviewCoAuthorLines }, "review_co_author_lines", "ReviewCoAuthorLines"),
	fileField("computerUseHolders", func(f *fileConfig) any { return &f.authorityFileFields.ComputerUseHolders }, "computer_use_holders", "ComputerUseHolders"),
	fileField("pagePermissions", func(f *fileConfig) any { return &f.authorityFileFields.PagePermissions }, "page_permissions", "PagePermissions"),
}

func fileConfigFieldByName(name string) (fileConfigField, bool) {
	for _, field := range fileConfigFields {
		if name == field.canonical {
			return field, true
		}
		for _, alias := range field.aliases {
			if name == alias {
				return field, true
			}
		}
	}
	return fileConfigField{}, false
}

func canonicalFileKey(name string) string {
	field, ok := fileConfigFieldByName(name)
	if !ok {
		return ""
	}
	return field.canonical
}

// fileConfigAliasConflicts names canonical fields supplied under more than
// one registered spelling. A conflict is skipped rather than resolved by map
// iteration or key order.
func fileConfigAliasConflicts(names []string) map[string]bool {
	first := make(map[string]struct{}, len(names))
	conflicts := map[string]bool{}
	for _, name := range names {
		canonical := canonicalFileKey(name)
		if canonical == "" {
			continue
		}
		if _, exists := first[canonical]; exists {
			conflicts[canonical] = true
		} else {
			first[canonical] = struct{}{}
		}
	}
	return conflicts
}
