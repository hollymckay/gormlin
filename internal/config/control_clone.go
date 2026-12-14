package config

// control_clone.go — the DETACHING of one settings command and its receipt, and
// the one commit log line.
//
// Gormlin-native; nothing ported. The earlier implementation had no settings command, no receipt
// and nothing to detach.
//
// Named split of internal/config/control_prepare.go at the clone boundary, for
// the 300-line file limit. control_prepare.go keeps preparation and the
// revision fence; this file is the copying only.
//
// WHY EVERY POINTER AND SLICE IS DETACHED, once, here: the prepared command is
// applied later (control_prepare.go re-prepares the cloned command under the
// write lock). A caller that kept a reference into a patch and reordered a slice
// afterwards would change the edit that is applied after it was validated. That
// is a durable-state hazard, not a tidiness rule, which is why a new pointer field in seam.ConfigPatch must gain a
// branch below rather than being left to the shallow struct copy.

import (
	"github.com/jeffpierce/gormlin/internal/seam"
)

func cloneControlCommand(cmd seam.ConfigApplyCommand) seam.ConfigApplyCommand {
	if cmd.Patch.ExecRuntimes != nil {
		values := cloneExecRuntimes(*cmd.Patch.ExecRuntimes)
		cmd.Patch.ExecRuntimes = &values
	}
	cmd.Patch.Composer = cloneComposer(cmd.Patch.Composer)
	cmd.Patch.Storage = cloneStorage(cmd.Patch.Storage)
	cmd.Patch.ModelPicker = cloneModelPicker(cmd.Patch.ModelPicker)
	if cmd.Patch.Security != nil {
		v := cloneSecurity(*cmd.Patch.Security)
		cmd.Patch.Security = &v
	}
	if cmd.Patch.RequestLimit != nil {
		v := *cmd.Patch.RequestLimit
		cmd.Patch.RequestLimit = &v
	}
	if cmd.Patch.TimeLimit != nil {
		v := *cmd.Patch.TimeLimit
		cmd.Patch.TimeLimit = &v
	}
	if cmd.Patch.MoneyLimit != nil {
		v := *cmd.Patch.MoneyLimit
		cmd.Patch.MoneyLimit = &v
	}
	if cmd.Patch.DebugModules != nil {
		v := cloneStrings(*cmd.Patch.DebugModules)
		cmd.Patch.DebugModules = &v
	}
	if cmd.Patch.SkillsDirectories != nil {
		v := cloneStrings(*cmd.Patch.SkillsDirectories)
		cmd.Patch.SkillsDirectories = &v
	}
	if cmd.Patch.PalaceToolFace != nil {
		// Detach the Families slice as well as the struct: the caller keeps its
		// own value and a prepared command must not alias it (a caller that
		// reordered its slice afterwards would change the edit applied after validation).
		v := clonePalaceToolFace(*cmd.Patch.PalaceToolFace)
		cmd.Patch.PalaceToolFace = &v
	}
	if cmd.Patch.PalaceToolFaces != nil {
		// The whole list, detached face by face: each face's Families slice and its
		// Access table, for the same aliasing reason as the single face above.
		v := ClonePalaceToolFaces(*cmd.Patch.PalaceToolFaces)
		cmd.Patch.PalaceToolFaces = &v
	}
	if cmd.Patch.PalaceSimilarity != nil {
		// Four scalars: the struct copy is the whole detach.
		v := *cmd.Patch.PalaceSimilarity
		cmd.Patch.PalaceSimilarity = &v
	}
	if cmd.Patch.PalaceProfiles != nil {
		// Detach the list AND each profile's Databases slice, for the reason the
		// face's Families is detached above: a caller that
		// reordered its own slice afterwards would change the edit applied after
		// validation.
		v := seam.ClonePalaceProfiles(*cmd.Patch.PalaceProfiles)
		cmd.Patch.PalaceProfiles = &v
	}
	if cmd.Patch.MCPServer != nil {
		v := cloneMCPServerItem(*cmd.Patch.MCPServer)
		cmd.Patch.MCPServer = &v
	}
	if cmd.Patch.BillingSources != nil {
		v := cloneBillingSources(*cmd.Patch.BillingSources)
		cmd.Patch.BillingSources = &v
	}
	if cmd.Patch.ReviewCoAuthorLines != nil {
		v := append([]string{}, (*cmd.Patch.ReviewCoAuthorLines)...)
		cmd.Patch.ReviewCoAuthorLines = &v
	}
	if cmd.Patch.ComputerUseHolders != nil {
		v := append([]string{}, (*cmd.Patch.ComputerUseHolders)...)
		cmd.Patch.ComputerUseHolders = &v
	}
	if cmd.Patch.AccountShortname != nil {
		v := *cmd.Patch.AccountShortname
		cmd.Patch.AccountShortname = &v
	}
	if cmd.Patch.AccountFullInputWindow != nil {
		v := *cmd.Patch.AccountFullInputWindow
		cmd.Patch.AccountFullInputWindow = &v
	}
	if cmd.Patch.AccountImageGeneration != nil {
		v := *cmd.Patch.AccountImageGeneration
		cmd.Patch.AccountImageGeneration = &v
	}
	if cmd.Patch.AccountPlanCredit != nil {
		v := *cmd.Patch.AccountPlanCredit
		if v.BillingDay != nil {
			day := *v.BillingDay
			v.BillingDay = &day
		}
		cmd.Patch.AccountPlanCredit = &v
	}
	if cmd.Patch.StandingAgentFullAuthority != nil {
		v := *cmd.Patch.StandingAgentFullAuthority
		cmd.Patch.StandingAgentFullAuthority = &v
	}
	if cmd.Patch.StandingAgentPermissionTier != nil {
		v := *cmd.Patch.StandingAgentPermissionTier
		if v.Tier != nil {
			tier := *v.Tier
			v.Tier = &tier
		}
		cmd.Patch.StandingAgentPermissionTier = &v
	}
	if cmd.Patch.ConversationPermissionTier != nil {
		v := *cmd.Patch.ConversationPermissionTier
		if v.Tier != nil {
			tier := *v.Tier
			v.Tier = &tier
		}
		cmd.Patch.ConversationPermissionTier = &v
	}
	if cmd.Patch.PagePermission != nil {
		v := *cmd.Patch.PagePermission
		cmd.Patch.PagePermission = &v
	}
	if cmd.Patch.General != nil {
		v := *cmd.Patch.General
		if v.DefaultPermissionTier != nil {
			tier := *v.DefaultPermissionTier
			v.DefaultPermissionTier = &tier
		}
		if v.ContextCompaction != nil {
			policy := *v.ContextCompaction
			v.ContextCompaction = &policy
		}
		if v.WorkspaceRoot != nil {
			value := *v.WorkspaceRoot
			v.WorkspaceRoot = &value
		}
		if v.BrowserHomepage != nil {
			homepage := *v.BrowserHomepage
			v.BrowserHomepage = &homepage
		}
		if v.BrowserDownloadDirectory != nil {
			dir := *v.BrowserDownloadDirectory
			v.BrowserDownloadDirectory = &dir
		}
		if v.LoggingLevel != nil {
			level := *v.LoggingLevel
			v.LoggingLevel = &level
		}
		if v.LoggingFormat != nil {
			format := *v.LoggingFormat
			v.LoggingFormat = &format
		}
		if v.LoggingFilePath != nil {
			path := *v.LoggingFilePath
			v.LoggingFilePath = &path
		}
		if v.LoggingRetentionBudgetBytes != nil {
			budget := *v.LoggingRetentionBudgetBytes
			v.LoggingRetentionBudgetBytes = &budget
		}
		if v.LoggingRetentionDays != nil {
			days := *v.LoggingRetentionDays
			v.LoggingRetentionDays = &days
		}
		if v.DAGReplayTotalBytes != nil {
			value := *v.DAGReplayTotalBytes
			v.DAGReplayTotalBytes = &value
		}
		if v.DAGReplayMaxRecords != nil {
			value := *v.DAGReplayMaxRecords
			v.DAGReplayMaxRecords = &value
		}
		if v.DAGReplayPerRunBytes != nil {
			value := *v.DAGReplayPerRunBytes
			v.DAGReplayPerRunBytes = &value
		}
		if v.ComposerHistoryEntries != nil {
			value := *v.ComposerHistoryEntries
			v.ComposerHistoryEntries = &value
		}
		if v.Onboarding != nil {
			value := *v.Onboarding
			v.Onboarding = &value
		}
		if v.PersonName != nil {
			value := *v.PersonName
			v.PersonName = &value
		}
		if v.PageAccessibilityPolicy != nil {
			value := *v.PageAccessibilityPolicy
			v.PageAccessibilityPolicy = &value
		}
		if v.SessionMode != nil {
			mode := *v.SessionMode
			v.SessionMode = &mode
		}
		if v.MaxTokens != nil {
			maxTokens := *v.MaxTokens
			v.MaxTokens = &maxTokens
		}
		if v.SessionBudgetTokens != nil {
			budget := *v.SessionBudgetTokens
			v.SessionBudgetTokens = &budget
		}
		if v.ThinkingLevel != nil {
			level := *v.ThinkingLevel
			v.ThinkingLevel = &level
		}
		if v.Temperature != nil {
			temperature := *v.Temperature
			v.Temperature = &temperature
		}
		if v.EditorExecutable != nil {
			executable := *v.EditorExecutable
			v.EditorExecutable = &executable
		}
		if v.EditorArguments != nil {
			arguments := cloneStrings(*v.EditorArguments)
			v.EditorArguments = &arguments
		}
		if v.MemoryDatabaseDirectory != nil {
			value := *v.MemoryDatabaseDirectory
			v.MemoryDatabaseDirectory = &value
		}
		if v.MemoryDefaultDatabase != nil {
			value := *v.MemoryDefaultDatabase
			v.MemoryDefaultDatabase = &value
		}
		if v.MemoryEmbeddingOllamaURL != nil {
			value := *v.MemoryEmbeddingOllamaURL
			v.MemoryEmbeddingOllamaURL = &value
		}
		if v.MemoryEmbeddingModel != nil {
			value := *v.MemoryEmbeddingModel
			v.MemoryEmbeddingModel = &value
		}
		if v.MemoryEmbeddingKeepAlive != nil {
			value := *v.MemoryEmbeddingKeepAlive
			v.MemoryEmbeddingKeepAlive = &value
		}
		if v.MemoryEmbeddingAccountID != nil {
			value := *v.MemoryEmbeddingAccountID
			v.MemoryEmbeddingAccountID = &value
		}
		if v.MemoryEmbeddingContextTokens != nil {
			value := *v.MemoryEmbeddingContextTokens
			v.MemoryEmbeddingContextTokens = &value
		}
		if v.MemoryEmbeddingTimeout != nil {
			value := *v.MemoryEmbeddingTimeout
			v.MemoryEmbeddingTimeout = &value
		}
		if v.RoutingDecisionKeepAlive != nil {
			value := *v.RoutingDecisionKeepAlive
			v.RoutingDecisionKeepAlive = &value
		}
		if v.WebSearchBraveKey != nil {
			value := *v.WebSearchBraveKey
			v.WebSearchBraveKey = &value
		}
		if v.AgentsCanReadPrivateTabs != nil {
			value := *v.AgentsCanReadPrivateTabs
			v.AgentsCanReadPrivateTabs = &value
		}
		if v.BlockPopupsInPrivateTabs != nil {
			value := *v.BlockPopupsInPrivateTabs
			v.BlockPopupsInPrivateTabs = &value
		}
		if v.ShowThinkingByDefault != nil {
			value := *v.ShowThinkingByDefault
			v.ShowThinkingByDefault = &value
		}
		if v.BrowserSidebarCollapsedByDefault != nil {
			value := *v.BrowserSidebarCollapsedByDefault
			v.BrowserSidebarCollapsedByDefault = &value
		}
		if v.BrowserSearchURLPrefix != nil {
			value := *v.BrowserSearchURLPrefix
			v.BrowserSearchURLPrefix = &value
		}
		if v.BrowserSidebarWidth != nil {
			value := *v.BrowserSidebarWidth
			v.BrowserSidebarWidth = &value
		}
		cmd.Patch.General = &v
	}
	if cmd.Endpoint != nil {
		v := *cmd.Endpoint
		cmd.Endpoint = &v
	}
	if cmd.FileInput != nil {
		input := *cmd.FileInput
		input.Fields = append([]seam.ConfigFileValue(nil), cmd.FileInput.Fields...)
		for i := range input.Fields {
			input.Fields[i].Value = append([]byte(nil), input.Fields[i].Value...)
		}
		cmd.FileInput = &input
	}
	return cmd
}
