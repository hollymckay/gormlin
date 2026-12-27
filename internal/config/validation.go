package config

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/jeffpierce/gormlin/internal/providerconfig"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Validate checks durable structural invariants. A saved workspace may be
// unavailable after a rename, unmount, or checkout move; that state remains
// readable so the operator can repair it through Admin.
func (c Config) Validate() error {
	if c.Providers != nil {
		if _, _, err := ValidateProviderState(c.Providers.DeepCopy(), providerconfig.DefaultRegistry()); err != nil {
			return &FieldError{Field: "Providers", Reason: err.Error()}
		}
	}
	return c.validateBase()
}

func (c Config) validateBase() error {
	if err := validateComputerUseHolders(c.ComputerUseHolders); err != nil {
		return &FieldError{Field: "computer_use_holders", Reason: err.Error()}
	}
	if err := validateReviewCoAuthorLines(c.ReviewCoAuthorLines); err != nil {
		return &FieldError{Field: "review_co_author_lines", Reason: err.Error()}
	}
	if err := validateMCPServers(c.MCPServers); err != nil {
		return &FieldError{Field: "mcp_servers", Reason: err.Error()}
	}
	if err := validateBillingSources(c.BillingSources); err != nil {
		return &FieldError{Field: "billing_sources", Reason: err.Error()}
	}
	if c.ProviderOrigin != "" && ((c.ProviderOrigin != FreshEmptyProviderOrigin && c.ProviderOrigin != LegacyAdoptedProviderOrigin) || c.Providers == nil) {
		return &FieldError{Field: "ProviderOrigin", Reason: "invalid provider initialization origin"}
	}
	if c.DataRoot == "" {
		return &FieldError{Field: "DataRoot", Reason: "must not be empty"}
	}
	if !filepath.IsAbs(c.DataRoot) {
		return &FieldError{Field: "DataRoot", Reason: "must be an absolute path"}
	}
	paths := []struct{ name, value string }{{"ShellUDF", c.ShellUDF}, {"CodexHome", c.CodexHome}, {"ClaudeCredentialsPath", c.ClaudeCredentialsPath}}
	for _, path := range paths {
		if !filepath.IsAbs(path.value) {
			return &FieldError{Field: path.name, Reason: "must be an absolute path"}
		}
	}
	for i, module := range c.DebugModules {
		if strings.TrimSpace(module) == "" {
			return &FieldError{Field: fmt.Sprintf("DebugModules[%d]", i), Reason: "must not be empty"}
		}
	}
	for id, path := range c.Tools.ExecRuntimes {
		if !execRuntimeIDs[id] {
			return &FieldError{Field: "tools.exec.runtimes." + id, Reason: "unknown runtime id (valid: pwsh, cmd, bash, wsl)"}
		}
		if strings.TrimSpace(path) == "" {
			return &FieldError{Field: "tools.exec.runtimes." + id, Reason: "must not be empty when set"}
		}
	}
	if c.Tools.WorkspaceRoot != "" && !filepath.IsAbs(c.Tools.WorkspaceRoot) {
		return &FieldError{Field: "tools.workspace", Reason: "must be an absolute path when set"}
	}
	if c.BrowserHomepage == "" {
		return &FieldError{Field: "BrowserHomepage", Reason: "must not be empty"}
	}
	homepage, err := url.Parse(c.BrowserHomepage)
	if err != nil || (homepage.Scheme != "https" && c.BrowserHomepage != defaultBrowserHomepage) || (homepage.Scheme == "https" && homepage.Host == "") {
		return &FieldError{Field: "BrowserHomepage", Reason: "must be gormlin://home or an absolute https URL"}
	}
	switch c.LoggingLevel {
	case "trace", "debug", "info", "warn", "error":
	default:
		return &FieldError{Field: "LoggingLevel", Reason: "must be trace, debug, info, warn, or error"}
	}
	if c.LoggingFormat != "text" && c.LoggingFormat != "json" {
		return &FieldError{Field: "LoggingFormat", Reason: "must be text or json"}
	}
	if strings.IndexByte(c.LoggingFilePath, 0) >= 0 {
		return &FieldError{Field: "LoggingFilePath", Reason: "must not contain a NUL byte"}
	}
	if c.LoggingRetentionBudgetBytes < 1<<20 || c.LoggingRetentionBudgetBytes > 64<<30 {
		return &FieldError{Field: "LoggingRetentionBudgetBytes", Reason: "must be between 1 MiB and 64 GiB"}
	}
	if c.LoggingRetentionDays < minLoggingRetentionDays || c.LoggingRetentionDays > maxLoggingRetentionDays {
		return &FieldError{Field: "LoggingRetentionDays", Reason: "must be between 1 and 3650 days"}
	}
	if !seam.ValidOnboardingPreference(seam.OnboardingPreference(c.Onboarding)) {
		return &FieldError{Field: "Onboarding", Reason: "must be empty, completed, skipped, or in_progress"}
	}
	if err := validatePersonName(c.PersonName); err != nil {
		return err
	}
	if !seam.ValidPageAccessibilityPolicy(seam.PageAccessibilityPolicy(c.PageAccessibilityPolicy)) {
		return &FieldError{Field: "PageAccessibilityPolicy", Reason: "must be empty, auto, or none"}
	}
	if c.SessionMode != "auto" && c.SessionMode != "manual" {
		return &FieldError{Field: "SessionMode", Reason: "must be auto or manual"}
	}
	if c.MaxTokens < 1 || c.MaxTokens > 1_000_000 {
		return &FieldError{Field: "MaxTokens", Reason: "must be a whole number from 1 to 1000000"}
	}
	if c.SessionBudgetTokens < 0 || c.SessionBudgetTokens > 1_000_000_000_000 {
		return &FieldError{Field: "SessionBudgetTokens", Reason: "must be 0 (off) or a whole number of tokens up to 1000000000000"}
	}
	if err := validateComposer(c); err != nil {
		return err
	}
	if err := validateStorage(c); err != nil {
		return err
	}
	if c.ThinkingLevel != seam.ProviderDefaultEffort && !seam.ValidReasoningEffort(c.ThinkingLevel) {
		return &FieldError{Field: "ThinkingLevel", Reason: "must be provider_default or a non-empty native effort token up to 128 bytes"}
	}
	if c.Temperature < 0 || c.Temperature > 2 {
		return &FieldError{Field: "Temperature", Reason: "must be a number from 0 to 2"}
	}
	if c.EditorExecutable != "" && !filepath.IsAbs(c.EditorExecutable) {
		return &FieldError{Field: "EditorExecutable", Reason: "must be an absolute executable path when set"}
	}
	if !filepath.IsAbs(c.MemoryDatabaseDirectory) {
		return &FieldError{Field: "MemoryDatabaseDirectory", Reason: "must be an absolute path"}
	}
	if strings.TrimSpace(c.MemoryDefaultDatabase) == "" || strings.ContainsAny(c.MemoryDefaultDatabase, `/\\`) {
		return &FieldError{Field: "MemoryDefaultDatabase", Reason: "must be a non-empty database name without path separators"}
	}
	if c.MemoryEmbeddingOllamaURL == "" {
		return &FieldError{Field: "MemoryEmbeddingOllamaURL", Reason: "must not be empty"}
	}
	embeddingURL, err := url.Parse(c.MemoryEmbeddingOllamaURL)
	if err != nil || (embeddingURL.Scheme != "http" && embeddingURL.Scheme != "https") || embeddingURL.Host == "" {
		return &FieldError{Field: "MemoryEmbeddingOllamaURL", Reason: "must be an absolute http or https URL"}
	}
	if strings.TrimSpace(c.MemoryEmbeddingModel) == "" {
		return &FieldError{Field: "MemoryEmbeddingModel", Reason: "must not be empty"}
	}
	if _, ok := seam.PalaceEmbeddingTimeout(c.MemoryEmbeddingTimeout); !ok {
		// The same contract the embedder reads (internal/palace/embedding_config_validate.go):
		// a whole-second timeout that a time.Duration can represent. Admin used to
		// save values this side accepted and the embedder refused.
		return &FieldError{Field: "MemoryEmbeddingTimeout", Reason: fmt.Sprintf("must be whole seconds from 1 to %d", seam.MaxPalaceEmbeddingTimeoutSeconds)}
	}
	if n := c.MemoryEmbeddingContextTokens; n != 0 && (n < seam.MinPalaceEmbeddingContextTokens || n > seam.MaxPalaceEmbeddingContextTokens) {
		return &FieldError{Field: "MemoryEmbeddingContextTokens", Reason: fmt.Sprintf("must be 0 (the model's maximum) or %d to %d tokens",
			seam.MinPalaceEmbeddingContextTokens, seam.MaxPalaceEmbeddingContextTokens)}
	}
	if len(c.MemoryEmbeddingAccountID) > 128 {
		return &FieldError{Field: "MemoryEmbeddingAccountID", Reason: "must be an account id of at most 128 bytes"}
	}
	if c.ContextCompaction != nil {
		if err := c.ContextCompaction.Validate(); err != nil {
			return &FieldError{Field: "ContextCompaction", Reason: err.Error()}
		}
	}
	// The three palace.* authority fields are validated here as well as at their
	// apply path, because a bootstrap FILE is a second door into
	// them: Seed applies a file value and then calls Validate, so a loopback rule
	// or a bound that only ran in applyPatch would not run at boot at all. Each
	// validator lives beside its field (palace_tool_face.go,
	// palace_similarity.go, palace_profiles.go) and is the same function the live
	// edit calls, so the two doors can never disagree.
	if err := validatePalaceToolFaces(c.PalaceToolFaces); err != nil {
		return &FieldError{Field: "PalaceToolFaces", Reason: err.Error()}
	}
	if err := validatePalaceSimilarity(c.PalaceSimilarity); err != nil {
		return &FieldError{Field: "PalaceSimilarity", Reason: err.Error()}
	}
	if err := c.validateStoredPalaceProfiles(); err != nil {
		return &FieldError{Field: "PalaceProfiles", Reason: err.Error()}
	}
	if err := validateBrowserGeneral(c); err != nil {
		return err
	}
	if err := validateSecurity(c.Security); err != nil {
		return &FieldError{Field: "Security", Reason: err.Error()}
	}
	if err := validateDAGReplayLimits(c); err != nil {
		return err
	}
	if err := validateComposerHistory(c); err != nil {
		return err
	}
	return nil
}

func validateWorkspaceSelection(path string) error {
	if path == "" {
		return nil
	}
	if !filepath.IsAbs(path) {
		return &FieldError{Field: "tools.workspace", Reason: "must be an absolute path when set"}
	}
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return &FieldError{Field: "tools.workspace", Reason: "must name an existing directory"}
	}
	return nil
}
