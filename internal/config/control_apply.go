package config

import (
	"github.com/jeffpierce/gormlin/internal/seam"
)

func applyPatch(c Config, cmd seam.ConfigApplyCommand) (Config, error) {
	if cmd.Source == "" {
		return Config{}, invalidPolicy("The settings action needs a trusted source.")
	}
	patches := configPatchCount(cmd.Patch)
	if patches == 0 {
		return Config{}, invalidPolicy("The settings action has no changes.")
	}
	multiCeilingRuling := cmd.Source == "policy_park_ruling" && cmd.Patch.OnlyCeilingRules()
	if cmd.Patch.TimeLimit != nil && patches != 1 && !multiCeilingRuling {
		return Config{}, invalidTimePolicy("An elapsed-time settings action must contain only one typed patch.")
	}
	if cmd.Patch.MoneyLimit != nil && patches != 1 && !multiCeilingRuling {
		return Config{}, invalidMoneyPolicy("A money settings action must contain only one typed patch.")
	}
	if general := cmd.Patch.General; general != nil {
		if general.BrowserSearchURLPrefix != nil || general.BrowserSidebarWidth != nil || general.BrowserDownloadDirectory != nil || general.AgentsCanReadPrivateTabs != nil || general.BlockPopupsInPrivateTabs != nil {
			updated, err := applyBrowserGeneral(c, *general)
			if err != nil {
				return Config{}, err
			}
			c = updated
		}
		if noGeneralFields(*general) {
			return Config{}, invalidPolicy("The General settings patch has no supported field.")
		}
	}
	c = cloneConfig(c)
	if edit := cmd.Patch.StandingAgentFullAuthority; edit != nil {
		if err := applyStandingAgentFullAuthority(&c, cmd.Source, *edit); err != nil {
			return Config{}, err
		}
	}
	if edit := cmd.Patch.StandingAgentPermissionTier; edit != nil {
		var err error
		c, err = applyStandingAgentPermissionTier(c, cmd.Source, *edit)
		if err != nil {
			return Config{}, err
		}
	}

	if cmd.Patch.ExecRuntimes != nil {
		c.Tools.ExecRuntimes = cloneExecRuntimes(*cmd.Patch.ExecRuntimes)
	}
	if cmd.Patch.Composer != nil {
		c.Composer = cloneComposer(cmd.Patch.Composer)
	}
	if cmd.Patch.Storage != nil {
		updated, err := applyStorageSettings(c, *cmd.Patch.Storage)
		if err != nil {
			return Config{}, err
		}
		c = updated
	}
	if cmd.Patch.ModelPicker != nil {
		if err := validateModelPickerPatch(c, *cmd.Patch.ModelPicker); err != nil {
			return Config{}, err
		}
		c.ModelPicker = cloneModelPicker(cmd.Patch.ModelPicker)
	}
	if general := cmd.Patch.General; general != nil {
		if general.DefaultPermissionTier != nil {
			if !general.DefaultPermissionTier.Valid() {
				return Config{}, invalidPolicy("Choose plan, project, or full as the default permission tier.")
			}
			c.DefaultPermissionTier = *general.DefaultPermissionTier
		}
		if general.ShowThinkingByDefault != nil {
			c.HideThinkingByDefault = !*general.ShowThinkingByDefault
		}
		if general.BrowserSidebarCollapsedByDefault != nil {
			c.BrowserTrailCollapsedByDefault = *general.BrowserSidebarCollapsedByDefault
		}
		if general.BrowserSearchURLPrefix != nil {
			c.BrowserSearchURLPrefix = *general.BrowserSearchURLPrefix
		}
		if general.BrowserSidebarWidth != nil {
			c.BrowserSidebarWidth = *general.BrowserSidebarWidth
		}
	}
	// The retired single-face patch is refused by name, never silently applied or
	// read as a whole list.
	if legacy := cmd.Patch.PalaceToolFace; legacy != nil {
		return Config{}, invalidPolicy(palaceToolFaceLegacyPatchCause)
	}
	if faces := cmd.Patch.PalaceToolFaces; faces != nil {
		// The whole selection at once, validated against the same loopback rule
		// the launch flag uses (palace_tool_face.go). A refusal here is a rejected
		// receipt and no revision: an operator never loses the face they had to a
		// selection the host would not bind.
		updated, err := applyPalaceToolFacesPatch(c, *faces)
		if err != nil {
			return Config{}, err
		}
		c = updated
	}
	if policy := cmd.Patch.PalaceSimilarity; policy != nil {
		// The whole knob set at once, for the reason seam.ConfigPatch states: the
		// projection reads all four at rebuild start, so a per-knob patch would be
		// one whole-corpus rebuild per knob. A refusal here is a rejected receipt
		// and no revision.
		updated, err := applyPalaceSimilarityPatch(c, *policy)
		if err != nil {
			return Config{}, err
		}
		c = updated
	}
	if edit := cmd.Patch.AccountShortname; edit != nil {
		// One account's presentation name. A collision is a rejected receipt and no
		// revision (account_shortname.go), so the operator keeps the name they had.
		updated, err := applyAccountShortnameValue(c, *edit)
		if err != nil {
			return Config{}, err
		}
		c = updated
	}
	if edit := cmd.Patch.AccountFullInputWindow; edit != nil {
		// One account's opt-in past a long-context price tier
		// (account_full_input_window.go); a refusal leaves no revision.
		updated, err := applyAccountFullInputWindowValue(c, *edit)
		if err != nil {
			return Config{}, err
		}
		c = updated
	}
	if edit := cmd.Patch.AccountImageGeneration; edit != nil {
		// One account's hosted image generation opt-in
		// (account_image_generation.go); a refusal leaves no revision.
		updated, err := applyAccountImageGenerationValue(c, *edit)
		if err != nil {
			return Config{}, err
		}
		c = updated
	}
	if edit := cmd.Patch.AccountPlanCredit; edit != nil {
		updated, err := applyAccountPlanCreditValue(c, *edit)
		if err != nil {
			return Config{}, err
		}
		c = updated
	}
	if edit := cmd.Patch.ConversationPermissionTier; edit != nil {
		updated, err := applyConversationPermissionTier(c, *edit)
		if err != nil {
			return Config{}, err
		}
		c = updated
	}
	if edit := cmd.Patch.PagePermission; edit != nil {
		updated, err := applyPagePermission(c, *edit)
		if err != nil {
			return Config{}, err
		}
		c = updated
	}
	if profiles := cmd.Patch.PalaceProfiles; profiles != nil {
		// The whole list at once: a profile is identified by its name, so a merge
		// would make "remove this profile" unexpressible.
		updated, err := applyPalaceProfilesPatch(c, *profiles)
		if err != nil {
			return Config{}, err
		}
		c = updated
	}
	if item := cmd.Patch.MCPServer; item != nil {
		updated, err := applyMCPServerItem(c.MCPServers, *item)
		if err != nil {
			return Config{}, err
		}
		c.MCPServers = updated
	}
	if sources := cmd.Patch.BillingSources; sources != nil {
		updated, err := applyBillingSourcesPatch(*sources)
		if err != nil {
			return Config{}, err
		}
		c.BillingSources = updated
	}
	if lines := cmd.Patch.ReviewCoAuthorLines; lines != nil {
		if err := validateReviewCoAuthorLines(*lines); err != nil {
			return Config{}, invalidPolicy(err.Error())
		}
		c.ReviewCoAuthorLines = append([]string{}, (*lines)...)
	}
	if holders := cmd.Patch.ComputerUseHolders; holders != nil {
		if err := validateComputerUseHolders(*holders); err != nil {
			return Config{}, invalidPolicy(err.Error())
		}
		c.ComputerUseHolders = append([]string{}, (*holders)...)
	}
	if cmd.Patch.DebugModules != nil {
		c.DebugModules = cloneStrings(*cmd.Patch.DebugModules)
	}
	if cmd.Patch.SkillsDirectories != nil {
		if err := validateSkillsDirectories(*cmd.Patch.SkillsDirectories); err != nil {
			return Config{}, err
		}
		c.SkillsDirectories = cloneStrings(*cmd.Patch.SkillsDirectories)
	}
	c = applyBrowserHomepageGeneral(c, cmd.Patch.General)
	if err := applyWorkspaceGeneral(&c, cmd.Patch.General); err != nil {
		return Config{}, err
	}
	c = applyLoggingGeneral(c, cmd.Patch.General)
	c = applyPersonNameGeneral(c, cmd.Patch.General)
	c = applyDAGReplayGeneral(c, cmd.Patch.General)
	if err := validateDAGReplayLimits(c); err != nil {
		return Config{}, invalidPolicy(err.Error())
	}
	c = applyComposerHistoryGeneral(c, cmd.Patch.General)
	if err := validateComposerHistory(c); err != nil {
		return Config{}, invalidPolicy(err.Error())
	}
	updated, err := applyModelAndMemoryGeneral(c, cmd.Patch.General)
	if err != nil {
		return Config{}, err
	}
	c = updated
	if rule := cmd.Patch.RequestLimit; rule != nil {
		if err := validateAuthoredRequestLimit(c, *rule); err != nil {
			return Config{}, err
		}
		authored := *rule
		authored.InactiveReason = ""
		found := false
		for i := range c.RequestLimits {
			if c.RequestLimits[i].PolicyID == authored.PolicyID {
				c.RequestLimits[i] = authored
				found = true
				break
			}
		}
		if !found {
			c.RequestLimits = append(c.RequestLimits, authored)
		}
	}
	if rule := cmd.Patch.TimeLimit; rule != nil {
		updated, err := applyTimeLimitPatch(c, *rule)
		if err != nil {
			return Config{}, err
		}
		c = updated
	}
	if rule := cmd.Patch.MoneyLimit; rule != nil {
		updated, err := applyMoneyLimitPatch(c, *rule)
		if err != nil {
			return Config{}, err
		}
		c = updated
	}
	if security := cmd.Patch.Security; security != nil {
		if err := validateSecurity(*security); err != nil {
			return Config{}, invalidPolicy(err.Error())
		}
		c.Security = cloneSecurity(*security)
	}
	return validateSnapshot(c)
}
