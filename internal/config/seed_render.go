package config

// seed_render.go — the BOOT RECEIPT: one line per effective configuration field,
// naming its value and the layer that supplied it.
//
// Gormlin-native; nothing ported. The earlier implementation logged no per-field configuration
// receipt at all, which is the gap the rule that "debug logging must be extensive
// enough that needing to read code to diagnose an ordinary issue is a smell"
// closes here: an operator asking "why is this value what it is" reads the layer
// off this receipt instead of reconstructing Seed's precedence from source.
//
// Named split of internal/config/seed.go at the rendering boundary, for
// the 300-line file limit. The three palace.* renderers this file calls live in
// seed_authority_fields_render.go beside the audit that added those rows.
//
// Receipt values keep useful configuration observations without echoing URL
// components or editor argument contents: URLs report presence and scheme,
// editor arguments and sensitive collections report counts, and other rows use
// their established setting value. Credential material is never read here.

import (
	"fmt"
	"strings"
)

func renderedSources(cfg Config, from map[string]string) []Source {
	values := []struct {
		field string
		value string
	}{
		{field: "DataRoot", value: cfg.DataRoot},
		{field: "DebugModules", value: renderDebug(cfg.DebugModules)},
		{field: "SkillsDirectories", value: renderSkillsDirectories(cfg)},
		{field: "ShellUDF", value: cfg.ShellUDF},
		{field: "CodexHome", value: cfg.CodexHome},
		{field: "ClaudeCredentialsPath", value: cfg.ClaudeCredentialsPath},
		{field: "BrowserHomepage", value: renderConfiguredURL(cfg.BrowserHomepage)},
		{field: "BrowserSearchURLPrefix", value: fmt.Sprintf("configured=%t", cfg.BrowserSearchURLPrefix != "")},
		{field: "BrowserSidebarWidth", value: fmt.Sprintf("%d", cfg.BrowserSidebarWidth)},
		{field: "LoggingLevel", value: cfg.LoggingLevel},
		{field: "LoggingFormat", value: cfg.LoggingFormat},
		{field: "LoggingFilePath", value: cfg.LoggingFilePath},
		{field: "LoggingRetentionBudgetBytes", value: fmt.Sprintf("%d", cfg.LoggingRetentionBudgetBytes)},
		{field: "LoggingRetentionDays", value: fmt.Sprintf("%d", cfg.LoggingRetentionDays)},
		{field: "DAGReplayTotalBytes", value: fmt.Sprintf("%d", cfg.DAGReplayTotalBytes)},
		{field: "DAGReplayMaxRecords", value: fmt.Sprintf("%d", cfg.DAGReplayMaxRecords)},
		{field: "DAGReplayPerRunBytes", value: fmt.Sprintf("%d", cfg.DAGReplayPerRunBytes)},
		{field: "ComposerHistoryEntries", value: fmt.Sprintf("%d", cfg.ComposerHistoryEntries)},
		{field: "SessionMode", value: cfg.SessionMode},
		{field: "Composer", value: fmt.Sprintf("send_hold_ms=%d", composerSettings(cfg).SendHoldMS)},
		{field: "Storage", value: fmt.Sprintf("%+v", storageSettings(cfg))},
		{field: "AgentsCanReadPrivateTabs", value: fmt.Sprintf("%t", cfg.AgentsCanReadPrivateTabs())},
		{field: "ShowThinkingByDefault", value: fmt.Sprintf("%t", !cfg.HideThinkingByDefault)},
		{field: "BrowserSidebarCollapsedByDefault", value: fmt.Sprintf("%t", cfg.BrowserTrailCollapsedByDefault)},
		{field: "Onboarding", value: cfg.Onboarding},
		{field: "PersonName", value: renderPersonName(cfg.PersonName)},
		{field: "PageAccessibilityPolicy", value: cfg.PageAccessibilityPolicy},
		{field: "MaxTokens", value: fmt.Sprintf("%d", cfg.MaxTokens)},
		{field: "ThinkingLevel", value: cfg.ThinkingLevel},
		{field: "Temperature", value: fmt.Sprintf("%g", cfg.Temperature)},
		{field: "ContextCompaction", value: renderContextCompaction(cfg.ContextCompaction)},
		{field: "EditorExecutable", value: cfg.EditorExecutable},
		{field: "EditorArguments", value: fmt.Sprintf("count=%d", len(cfg.EditorArguments))},
		{field: "MemoryDatabaseDirectory", value: cfg.MemoryDatabaseDirectory},
		{field: "MemoryDefaultDatabase", value: cfg.MemoryDefaultDatabase},
		{field: "MemoryEmbeddingOllamaURL", value: renderConfiguredURL(cfg.MemoryEmbeddingOllamaURL)},
		{field: "MemoryEmbeddingModel", value: cfg.MemoryEmbeddingModel},
		{field: "MemoryEmbeddingKeepAlive", value: cfg.MemoryEmbeddingKeepAlive},
		{field: "MemoryEmbeddingAccountID", value: cfg.MemoryEmbeddingAccountID},
		{field: "MemoryEmbeddingContextTokens", value: fmt.Sprintf("%d", cfg.MemoryEmbeddingContextTokens)},
		{field: "MemoryEmbeddingTimeout", value: fmt.Sprintf("%d", cfg.MemoryEmbeddingTimeout)},
		{field: "RoutingDecisionKeepAlive", value: cfg.RoutingDecisionKeepAlive},
		{field: "Bindings", value: fmt.Sprintf("%v", cfg.Bindings)},
		// The three palace.* fields added to this layer report their
		// effective value beside the layer that supplied it, exactly as every row
		// above does. None carries a secret: the face's rendered value is its
		// enabled flag, label, configured listen address and family names (the
		// EFFECTIVE bound address is the face's own receipt, never assumed here),
		// similarity is four numbers, and profiles renders names and database names
		// only. seed_authority_fields_render.go holds the three renderers.
		{field: "PalaceToolFaces", value: renderPalaceToolFaces(cfg.PalaceToolFaces)},
		{field: "PalaceSimilarity", value: renderPalaceSimilarity(cfg.PalaceSimilarity)},
		{field: "PalaceProfiles", value: renderPalaceProfiles(cfg.PalaceProfiles)},
		{field: "TimeLimits", value: fmt.Sprintf("count=%d", len(cfg.TimeLimits))},
		{field: "MoneyLimits", value: fmt.Sprintf("count=%d", len(cfg.MoneyLimits))},
		{field: "MCPServers", value: fmt.Sprintf("count=%d", len(cfg.MCPServers))},
		{field: "BillingSources", value: fmt.Sprintf("count=%d", len(cfg.BillingSources))},
		{field: "ReviewCoAuthorLines", value: fmt.Sprintf("count=%d", len(cfg.ReviewCoAuthorLines))},
		{field: "ComputerUseHolders", value: fmt.Sprintf("count=%d", len(cfg.ComputerUseHolders))},
		{field: "PagePermissions", value: fmt.Sprintf("count=%d", len(cfg.PagePermissions))},
	}
	sources := make([]Source, 0, len(values))
	for _, field := range values {
		sources = append(sources, Source{
			Field: field.field,
			From:  from[field.field],
			Value: field.value,
		})
	}
	return sources
}

func renderDebug(modules []string) string {
	return strings.Join(modules, ",")
}
