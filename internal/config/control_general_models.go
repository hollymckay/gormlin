package config

import "github.com/jeffpierce/gormlin/internal/seam"

func applyModelAndMemoryGeneral(c Config, general *seam.GeneralPatch) (Config, error) {
	if general == nil {
		return c, nil
	}
	if general.Onboarding != nil {
		c.Onboarding = string(*general.Onboarding)
	}
	if general.PageAccessibilityPolicy != nil {
		c.PageAccessibilityPolicy = string(*general.PageAccessibilityPolicy)
	}
	if general.SessionMode != nil {
		c.SessionMode = *general.SessionMode
	}
	if general.MaxTokens != nil {
		c.MaxTokens = *general.MaxTokens
	}
	if general.SessionBudgetTokens != nil {
		c.SessionBudgetTokens = *general.SessionBudgetTokens
	}
	if general.ThinkingLevel != nil {
		c.ThinkingLevel = *general.ThinkingLevel
	}
	if general.Temperature != nil {
		c.Temperature = *general.Temperature
	}
	if general.ContextCompaction != nil {
		if err := general.ContextCompaction.Validate(); err != nil {
			return Config{}, invalidPolicy(err.Error())
		}
		policy := *general.ContextCompaction
		c.ContextCompaction = &policy
	}
	if general.EditorExecutable != nil {
		c.EditorExecutable = *general.EditorExecutable
	}
	if general.EditorArguments != nil {
		c.EditorArguments = cloneStrings(*general.EditorArguments)
	}
	if general.MemoryDatabaseDirectory != nil {
		c.MemoryDatabaseDirectory = *general.MemoryDatabaseDirectory
	}
	if general.MemoryDefaultDatabase != nil {
		c.MemoryDefaultDatabase = *general.MemoryDefaultDatabase
	}
	if general.MemoryEmbeddingOllamaURL != nil {
		c.MemoryEmbeddingOllamaURL = *general.MemoryEmbeddingOllamaURL
	}
	if general.MemoryEmbeddingModel != nil {
		c.MemoryEmbeddingModel = *general.MemoryEmbeddingModel
	}
	if general.MemoryEmbeddingKeepAlive != nil {
		c.MemoryEmbeddingKeepAlive = *general.MemoryEmbeddingKeepAlive
	}
	if general.MemoryEmbeddingAccountID != nil {
		c.MemoryEmbeddingAccountID = *general.MemoryEmbeddingAccountID
	}
	if general.MemoryEmbeddingContextTokens != nil {
		c.MemoryEmbeddingContextTokens = *general.MemoryEmbeddingContextTokens
	}
	if general.MemoryEmbeddingTimeout != nil {
		c.MemoryEmbeddingTimeout = *general.MemoryEmbeddingTimeout
	}
	if general.RoutingDecisionKeepAlive != nil {
		c.RoutingDecisionKeepAlive = *general.RoutingDecisionKeepAlive
	}
	if general.WebSearchBraveKey != nil {
		if err := validateWebSearchKey(*general.WebSearchBraveKey); err != nil {
			return Config{}, err
		}
		c.WebSearchBraveKey = *general.WebSearchBraveKey
	}
	return c, nil
}
