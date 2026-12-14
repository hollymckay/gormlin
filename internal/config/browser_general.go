package config

import (
	"net/url"
	"strings"

	"github.com/jeffpierce/gormlin/internal/browser/downloadfolder"
	"github.com/jeffpierce/gormlin/internal/seam"
)

const defaultBrowserHomepage = "gormlin://home"
const defaultBrowserSearchURLPrefix = "https://www.google.com/search?q="
const defaultBrowserSidebarWidth = 244

const browserSidebarMinWidth = 180
const browserSidebarMaxWidth = 360

func validateBrowserSearchPrefix(value string) error {
	parsed, err := url.Parse(value)
	if err != nil || (!strings.EqualFold(parsed.Scheme, "http") && !strings.EqualFold(parsed.Scheme, "https")) || parsed.Host == "" || parsed.User != nil {
		return &FieldError{Field: "BrowserSearchURLPrefix", Reason: "must be an absolute http or https URL without user information"}
	}
	return nil
}

func validateBrowserGeneral(c Config) error {
	if err := validateBrowserSearchPrefix(c.BrowserSearchURLPrefix); err != nil {
		return err
	}
	if c.BrowserSidebarWidth < browserSidebarMinWidth || c.BrowserSidebarWidth > browserSidebarMaxWidth {
		return &FieldError{Field: "BrowserSidebarWidth", Reason: "must be between 180 and 360 pixels"}
	}
	return nil
}

// AgentsCanReadPrivateTabs is the starting access policy for a new private tab.
func (c Config) AgentsCanReadPrivateTabs() bool {
	return !c.DisablePrivateTabAgentAccess
}

// BlockPopupsInPrivateTabs samples the live policy inside the native popup callback.
func (a *Authority) BlockPopupsInPrivateTabs() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.config.BlockPopupsInPrivateTabs
}

func applyBrowserGeneral(c Config, patch seam.GeneralPatch) (Config, error) {
	if patch.BlockPopupsInPrivateTabs != nil {
		c.BlockPopupsInPrivateTabs = *patch.BlockPopupsInPrivateTabs
	}
	if patch.AgentsCanReadPrivateTabs != nil {
		c.DisablePrivateTabAgentAccess = !*patch.AgentsCanReadPrivateTabs
	}
	if patch.BrowserSearchURLPrefix != nil {
		if err := validateBrowserSearchPrefix(*patch.BrowserSearchURLPrefix); err != nil {
			return Config{}, err
		}
		c.BrowserSearchURLPrefix = *patch.BrowserSearchURLPrefix
	}
	if patch.BrowserSidebarWidth != nil {
		c.BrowserSidebarWidth = *patch.BrowserSidebarWidth
	}
	if patch.BrowserDownloadDirectory != nil {
		dir := strings.TrimSpace(*patch.BrowserDownloadDirectory)
		if dir != "" {
			// Checked when saved so a typo shows in Admin, and again at each
			// download because the folder can go away later.
			if _, err := downloadfolder.Folder(dir); err != nil {
				return Config{}, &FieldError{Field: "BrowserDownloadDirectory", Reason: err.Error()}
			}
		}
		c.BrowserDownloadDirectory = dir
	}
	if err := validateBrowserGeneral(c); err != nil {
		return Config{}, err
	}
	return c, nil
}

func generalSettings(c Config) seam.GeneralSettings {
	return seam.GeneralSettings{DefaultPermissionTier: c.DefaultPermissionTier,
		ConversationPermissionTiers:      seam.ClonePermissionTierMap(c.ConversationPermissionTiers),
		StandingAgentPermissionTiers:     seam.ClonePermissionTierMap(c.StandingAgentPermissionTiers),
		ShowThinkingByDefault:            !c.HideThinkingByDefault,
		BrowserSidebarCollapsedByDefault: c.BrowserTrailCollapsedByDefault,
		BrowserSearchURLPrefix:           c.BrowserSearchURLPrefix, BrowserSidebarWidth: c.BrowserSidebarWidth,
		AgentsCanReadPrivateTabs: c.AgentsCanReadPrivateTabs(),
		BlockPopupsInPrivateTabs: c.BlockPopupsInPrivateTabs,
		BrowserDownloadDirectory: c.BrowserDownloadDirectory, BrowserDownloadDefaultDirectory: defaultDownloadDirectory(),
		WorkspaceRoot: c.Tools.WorkspaceRoot, BrowserHomepage: c.BrowserHomepage, LoggingLevel: c.LoggingLevel,
		LoggingFormat: c.LoggingFormat, LoggingFilePath: c.LoggingFilePath,
		LoggingRetentionBudgetBytes: c.LoggingRetentionBudgetBytes,
		LoggingRetentionDays:        c.LoggingRetentionDays,
		DAGReplayTotalBytes:         c.DAGReplayTotalBytes, DAGReplayMaxRecords: c.DAGReplayMaxRecords, DAGReplayPerRunBytes: c.DAGReplayPerRunBytes,
		ComposerHistoryEntries: c.ComposerHistoryEntries,
		SessionMode:            c.SessionMode, Onboarding: seam.OnboardingPreference(c.Onboarding), PersonName: c.PersonName, PageAccessibilityPolicy: seam.PageAccessibilityPolicy(c.PageAccessibilityPolicy),
		MaxTokens: c.MaxTokens, SessionBudgetTokens: c.SessionBudgetTokens, ThinkingLevel: c.ThinkingLevel, Temperature: c.Temperature,
		EditorExecutable: c.EditorExecutable, EditorArguments: cloneStrings(c.EditorArguments),
		MemoryDatabaseDirectory: c.MemoryDatabaseDirectory, MemoryDefaultDatabase: c.MemoryDefaultDatabase,
		MemoryEmbeddingOllamaURL: c.MemoryEmbeddingOllamaURL, MemoryEmbeddingModel: c.MemoryEmbeddingModel,
		MemoryEmbeddingKeepAlive: c.MemoryEmbeddingKeepAlive, MemoryEmbeddingTimeout: c.MemoryEmbeddingTimeout,
		MemoryEmbeddingAccountID: c.MemoryEmbeddingAccountID, MemoryEmbeddingContextTokens: c.MemoryEmbeddingContextTokens,
		RoutingDecisionKeepAlive:    c.RoutingDecisionKeepAlive,
		WebSearchBraveKeyConfigured: c.WebSearchBraveKey != "",
		ContextCompaction:           *c.ContextCompaction,
		FullInputWindowAccounts:     fullInputWindowAccounts(c), ImageGenerationAccounts: imageGenerationAccounts(c),
		AboutDatabase: seam.SetupAboutDatabase(c.PalaceProfiles)}
}

func noGeneralFields(p seam.GeneralPatch) bool {
	if p.DAGReplayTotalBytes != nil || p.DAGReplayMaxRecords != nil || p.DAGReplayPerRunBytes != nil || p.ComposerHistoryEntries != nil {
		return false
	}
	return p.DefaultPermissionTier == nil && p.ShowThinkingByDefault == nil && p.BrowserSidebarCollapsedByDefault == nil &&
		p.BrowserSearchURLPrefix == nil && p.BrowserSidebarWidth == nil && p.BrowserDownloadDirectory == nil && p.AgentsCanReadPrivateTabs == nil && p.BlockPopupsInPrivateTabs == nil && p.WorkspaceRoot == nil &&
		p.BrowserHomepage == nil && p.LoggingLevel == nil && p.LoggingFormat == nil && p.LoggingFilePath == nil && p.LoggingRetentionBudgetBytes == nil && p.LoggingRetentionDays == nil && p.SessionMode == nil && p.Onboarding == nil &&
		p.PersonName == nil && p.PageAccessibilityPolicy == nil && p.MaxTokens == nil && p.SessionBudgetTokens == nil && p.ThinkingLevel == nil && p.Temperature == nil &&
		p.EditorExecutable == nil && p.EditorArguments == nil && p.MemoryDatabaseDirectory == nil &&
		p.MemoryDefaultDatabase == nil && p.MemoryEmbeddingOllamaURL == nil && p.MemoryEmbeddingModel == nil &&
		p.MemoryEmbeddingKeepAlive == nil && p.MemoryEmbeddingTimeout == nil && p.MemoryEmbeddingAccountID == nil && p.MemoryEmbeddingContextTokens == nil && p.RoutingDecisionKeepAlive == nil && p.WebSearchBraveKey == nil && p.ContextCompaction == nil
}

// defaultDownloadDirectory names the system Downloads folder for Admin; empty
// when the system cannot say (the download itself then fails with the cause).
func defaultDownloadDirectory() string {
	dir, err := downloadfolder.Default()
	if err != nil {
		return ""
	}
	return dir
}
