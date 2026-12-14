package config

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/jeffpierce/gormlin/internal/appdata"
	"github.com/jeffpierce/gormlin/internal/providerconfig"
	"github.com/jeffpierce/gormlin/internal/seam"
)

const FreshEmptyProviderOrigin = "fresh-empty-v1"

// LegacyAdoptedProviderOrigin records desired-graph provenance. Each missing
// credential source is still retried; this is never an enrollment-done flag.
const LegacyAdoptedProviderOrigin = "legacy-adopted-v1"

// InitialSeedOptions is a composition choice, not an operator-editable setting.
// Existing canonical state and explicit bootstrap files always take precedence.
type InitialSeedOptions struct {
	FreshEmptyProviders bool
	ProfileRelocation   *ProfileRelocation
}

// envDirOr resolves a vendor CLI's directory the way that CLI does: the named
// environment variable when set, otherwise the home-relative default. The seed
// is read once; a profile that already saved a path keeps it.
func envDirOr(name, fallback string) string {
	if dir := os.Getenv(name); dir != "" {
		return dir
	}
	return fallback
}

// PathDefaults does not read embedded provider catalogs or resolve models.
func PathDefaults() Config {
	home := userHomeDir()
	root, err := appdata.DefaultRoot()
	if err != nil {
		panic(err)
	}
	contextCompaction := seam.DefaultContextCompactionSettings()
	return Config{DataRoot: root,
		ShellUDF: filepath.Join(root, "shell-udf"), CodexHome: envDirOr("CODEX_HOME", filepath.Join(home, ".codex")),
		ClaudeCredentialsPath:   filepath.Join(envDirOr("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude")), ".credentials.json"),
		MemoryDatabaseDirectory: filepath.Join(root, "memory"), MemoryDefaultDatabase: defaultMemoryDatabase,
		MemoryEmbeddingOllamaURL: defaultMemoryEmbeddingOllamaURL, MemoryEmbeddingModel: defaultMemoryEmbeddingModel,
		MemoryEmbeddingKeepAlive: defaultMemoryEmbeddingKeepAlive, MemoryEmbeddingTimeout: defaultMemoryEmbeddingTimeout,
		RoutingDecisionKeepAlive: defaultRoutingDecisionKeepAlive,
		BrowserHomepage:          defaultBrowserHomepage, LoggingLevel: defaultLoggingLevel, LoggingFormat: defaultLoggingFormat, SessionMode: defaultSessionMode,
		LoggingRetentionBudgetBytes: defaultLoggingRetentionBudgetBytes,
		LoggingRetentionDays:        defaultLoggingRetentionDays,
		DAGReplayTotalBytes:         DefaultDAGReplayTotalBytes, DAGReplayMaxRecords: DefaultDAGReplayMaxRecords, DAGReplayPerRunBytes: DefaultDAGReplayPerRunBytes,
		ComposerHistoryEntries: DefaultComposerHistoryEntries,
		BrowserSearchURLPrefix: defaultBrowserSearchURLPrefix, BrowserSidebarWidth: defaultBrowserSidebarWidth,
		MaxTokens: defaultMaxTokens, ThinkingLevel: defaultThinkingLevel, Temperature: defaultTemperature,
		DefaultPermissionTier: seam.PermissionTierFull, ContextCompaction: &contextCompaction}
}

func userHomeDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		panic(fmt.Errorf("config: resolve user home directory: %w", err))
	}
	return home
}

func freshEmptyProviderSeed(seed Config) Config {
	seed.ProviderOrigin = FreshEmptyProviderOrigin
	seed.Providers = &ProviderState{Desired: providerconfig.Desired{SchemaVersion: providerconfig.SchemaVersion}}
	seed.Bindings = nil
	return seed
}
