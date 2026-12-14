package config

import (
	"path/filepath"

	"github.com/jeffpierce/gormlin/contracts/catalog"
	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Defaults returns the clean-room configuration defaults.
//
// DataRoot is PROVISIONAL so the clean room never shares a directory with the
// running old app at ~/.gormlin.
func Defaults() Config {
	cfg := PathDefaults()
	cfg.BrowserHomepage = defaultBrowserHomepage
	cfg.BrowserSearchURLPrefix = defaultBrowserSearchURLPrefix
	cfg.BrowserSidebarWidth = defaultBrowserSidebarWidth
	cfg.LoggingLevel = defaultLoggingLevel
	cfg.LoggingRetentionBudgetBytes = defaultLoggingRetentionBudgetBytes
	cfg.DAGReplayTotalBytes = DefaultDAGReplayTotalBytes
	cfg.DAGReplayMaxRecords = DefaultDAGReplayMaxRecords
	cfg.DAGReplayPerRunBytes = DefaultDAGReplayPerRunBytes
	cfg.ComposerHistoryEntries = DefaultComposerHistoryEntries
	cfg.SessionMode = defaultSessionMode
	cfg.MaxTokens = defaultMaxTokens
	cfg.ThinkingLevel = defaultThinkingLevel
	cfg.Temperature = defaultTemperature
	cfg.MemoryDatabaseDirectory = filepath.Join(cfg.DataRoot, "memory")
	cfg.MemoryDefaultDatabase = defaultMemoryDatabase
	cfg.MemoryEmbeddingOllamaURL = defaultMemoryEmbeddingOllamaURL
	cfg.MemoryEmbeddingModel = defaultMemoryEmbeddingModel
	cfg.MemoryEmbeddingKeepAlive = defaultMemoryEmbeddingKeepAlive
	cfg.MemoryEmbeddingTimeout = defaultMemoryEmbeddingTimeout
	cfg.RoutingDecisionKeepAlive = defaultRoutingDecisionKeepAlive
	contextCompaction := seam.DefaultContextCompactionSettings()
	cfg.ContextCompaction = &contextCompaction
	cfg.PalaceToolFaces = DefaultPalaceToolFaces()
	cfg.PalaceSimilarity = DefaultPalaceSimilarity()
	cfg.PalaceProfiles = DefaultPalaceProfiles()
	cfg.MCPServers = []seam.MCPServerConfig{}
	cfg.BillingSources = []seam.BillingSourceConfig{}
	cfg.ReviewCoAuthorLines = []string{}
	cfg.ComputerUseHolders = DefaultComputerUseHolders()
	first := mustBinding("first", catalog.FirstBinding)
	fastFollow := mustBinding("fast-follow", catalog.FastFollowBinding)

	cfg.Bindings = []catalog.ModelBinding{first, fastFollow}
	return cfg
}

const defaultLoggingLevel = "warn"
const defaultLoggingFormat = "json"
const defaultLoggingRetentionBudgetBytes int64 = diag.DefaultLogRetentionBudgetBytes
const defaultSessionMode = "auto"
const defaultMaxTokens int64 = 65536
const defaultThinkingLevel = "medium"
const defaultTemperature = seam.DefaultGeneralTemperature
const defaultMemoryDatabase = "gormlin"
const defaultMemoryEmbeddingOllamaURL = "http://localhost:11434"
const defaultMemoryEmbeddingModel = "qwen3-embedding:0.6b"
const defaultMemoryEmbeddingKeepAlive = "0"
const defaultMemoryEmbeddingTimeout = 120

// defaultRoutingDecisionKeepAlive unloads the Auto router from Ollama after 30
// idle minutes, so an unused router does not stay resident.
const defaultRoutingDecisionKeepAlive = "30m"
