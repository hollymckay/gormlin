package config

// seed_authority_fields.go — the rule: "**A boot file naming a real field never
// fails the boot.** `internal/config/seed.go` gains `palace_tool_face` (and every
// other field the authority already owns and the seed lacks; audit the list)."
//
// Gormlin-native; nothing ported. The earlier implementation had one TOON config struct with no
// separate bootstrap layer, so there is no "seed accepts a subset of the
// authority" shape to lift.
//
// Named split of internal/config/seed.go at the authority-field boundary, for
// the 300-line file limit. seed_file_fields.go owns the shared name/target
// registry; this file holds the audit, authority-field schema, and apply.
//
// THE DEFECT THIS CLOSES, exactly as it was reproduced on 2026-09-22: a `gormlin.json`
// merely NAMING `palace_tool_face` failed the ENTIRE boot with
// `stage=config-seed`, `error="palace_tool_face: unknown field"`, because the
// file decoder rejected a name the authority did not list. The field was real, seeded correctly
// by Defaults(), and live-editable through the authority — there was simply no
// boot-file door into it.
//
// ═══ THE AUDIT ═══
//
// The rule the table below follows: THE SEED ACCEPTS EVERY FIELD OF WHICH THE
// AUTHORITY HOLDS THE VALUE. It does not accept the one key whose content the
// authority GENERATES rather than holds.
//
// Authority-owned value fields the seed already had: data_root, debug,
// debug_modules, shell_udf, codex_home, claude_credentials_path,
// browser_homepage, logging_level, session_mode, max_tokens, thinking_level,
// temperature, editor_executable, editor_arguments, memory_database_directory,
// memory_default_database, memory_embedding_ollama_url, memory_embedding_model,
// memory_embedding_keep_alive, memory_embedding_timeout,
// routing_decision_keep_alive, tools.
//
// Authority-owned value fields the seed LACKED, added here, one line each on why
// the authority owns it:
//
//   - `palace_tool_faces` — Config.PalaceToolFaces, the face list.
//     The list replaced the single face object.
//   - `palace_tool_face` — the RETIRED single object. Read only to migrate it into
//     the list when the file names no list (palace_tool_faces_migrate.go).
//   - `palace_similarity` — Config.PalaceSimilarity.
//   - `palace_profiles` — Config.PalaceProfiles.
//   - `request_limits` — Config.RequestLimits.
//   - `time_limits` — Config.TimeLimits.
//   - `money_limits` — Config.MoneyLimits.
//   - `provider_origin` — Config.ProviderOrigin; validated by Config.validateBase's
//     ProviderOrigin invariant.
//   - `providers` — Config.Providers; validated by Config.Validate through
//     ValidateProviderState against the real provider registry.
//   - `standing_agent_revisions` — Config.StandingAgentRevisions; validated by
//     standingagent.ValidateReferences in Config.validateBase.
//
// NOT accepted: `bindings` (Config.Bindings) is a generated compatibility
// projection, not provider intent. A file key with that name is skipped by the
// shared per-key reader, while provider intent comes from `providers`.
//
// The palace/limit keys are checked per key by the shared file-overlay validator.
// Invalid values are skipped without discarding valid siblings.

import (
	"fmt"
	"strings"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// authorityFileFields is the file schema for the keys this file adds. It is a
// separate struct embedded into fileConfig so seed.go's own table stays the
// pre-existing set and the audit above has one place to live.
//
// Every member is a pointer: absent and "explicitly set to the zero value" are
// different instructions, and for palace_similarity in particular a stored
// `{"threshold":0}` is a real (if permissive) policy while an absent key means
// the ruled default. An explicit `[]` for palace_tool_faces is "no faces", which
// is why it too is a pointer.
type authorityFileFields struct {
	DefaultPermissionTier        *seam.PermissionTier            `json:"default_permission_tier"`
	ConversationPermissionTiers  *map[string]seam.PermissionTier `json:"conversation_permission_tiers"`
	StandingAgentPermissionTiers *map[string]seam.PermissionTier `json:"standing_agent_permission_tiers"`
	ContextCompaction            *seam.ContextCompactionSettings `json:"context_compaction"`
	PalaceToolFaces              *[]seam.FaceConfig              `json:"palace_tool_faces"`
	PalaceToolFace               *seam.FaceConfig                `json:"palace_tool_face"`
	PalaceSimilarity             *seam.PalaceSimilarityPolicy    `json:"palace_similarity"`
	PalaceProfiles               *[]seam.PalaceProfile           `json:"palace_profiles"`
	RequestLimits                *[]seam.RequestLimitRule        `json:"request_limits"`
	TimeLimits                   *[]seam.TimeLimitRule           `json:"time_limits"`
	MoneyLimits                  *[]seam.MoneyLimitRule          `json:"money_limits"`
	ProviderOrigin               *string                         `json:"provider_origin"`
	Providers                    *ProviderState                  `json:"providers"`
	StandingAgentRevisions       *map[string]uint64              `json:"standing_agent_revisions"`
	MCPServers                   *[]seam.MCPServerConfig         `json:"mcp_servers"`
	BillingSources               *[]seam.BillingSourceConfig     `json:"billing_sources"`
	ReviewCoAuthorLines          *[]string                       `json:"review_co_author_lines"`
	ComputerUseHolders           *[]string                       `json:"computer_use_holders"`
	PagePermissions              *[]seam.PagePermissionRule      `json:"page_permissions"`
}

// applyAuthorityFileFields is the file layer for these keys. Each assignment
// records its own source in `from` under the same field name renderedSources uses,
// so a boot receipt names the layer that supplied it exactly as it does for every
// other field.
//
// The list and the legacy object are checked one key at a time here. A file that
// names BOTH is resolved by applyBootstrapFileInput before this runs (the legacy
// key is skipped as superseded), so the switch below never sees both.
func applyAuthorityFileFields(cfg *Config, from map[string]string, file authorityFileFields) error {
	if err := applyStandingAgentTierFile(cfg, from, file.StandingAgentPermissionTiers); err != nil {
		return err
	}
	if err := applyPermissionTierFileFields(cfg, from, file.DefaultPermissionTier, file.ConversationPermissionTiers); err != nil {
		return err
	}
	if policy := file.ContextCompaction; policy != nil {
		if err := policy.Validate(); err != nil {
			return &FieldError{Field: "context_compaction", Reason: err.Error()}
		}
		value := *policy
		cfg.ContextCompaction = &value
		from["ContextCompaction"] = "file"
	}
	switch {
	case file.PalaceToolFaces != nil:
		if err := validatePalaceToolFaces(*file.PalaceToolFaces); err != nil {
			return &FieldError{Field: "palace_tool_faces", Reason: err.Error()}
		}
		cfg.PalaceToolFaces = ClonePalaceToolFaces(*file.PalaceToolFaces)
		from["PalaceToolFaces"] = "file"
	case file.PalaceToolFace != nil:
		list := []seam.FaceConfig{migrateLegacyPalaceToolFace(*file.PalaceToolFace)}
		if err := validatePalaceToolFaces(list); err != nil {
			return &FieldError{Field: "palace_tool_face", Reason: err.Error()}
		}
		cfg.PalaceToolFaces = list
		from["PalaceToolFaces"] = "file"
	}
	if policy := file.PalaceSimilarity; policy != nil {
		if err := validatePalaceSimilarity(*policy); err != nil {
			return &FieldError{Field: "palace_similarity", Reason: err.Error()}
		}
		cfg.PalaceSimilarity = *policy
		from["PalaceSimilarity"] = "file"
	}
	if profiles := file.PalaceProfiles; profiles != nil {
		if err := validatePalaceProfiles(*profiles); err != nil {
			return &FieldError{Field: "palace_profiles", Reason: err.Error()}
		}
		cfg.PalaceProfiles = seam.ClonePalaceProfiles(*profiles)
		if cfg.PalaceProfiles == nil {
			cfg.PalaceProfiles = DefaultPalaceProfiles()
		}
		cfg.palaceProfilesLegacyDigest = ""
		from["PalaceProfiles"] = "file"
	}
	if servers := file.MCPServers; servers != nil {
		updated, err := applyMCPServerConfigs(cfg.MCPServers, *servers)
		if err != nil {
			return &FieldError{Field: "mcp_servers", Reason: err.Error()}
		}
		cfg.MCPServers = updated
		from["MCPServers"] = "file"
	}
	if sources := file.BillingSources; sources != nil {
		updated, err := applyBillingSourcesPatch(*sources)
		if err != nil {
			return &FieldError{Field: "billing_sources", Reason: err.Error()}
		}
		cfg.BillingSources = updated
		from["BillingSources"] = "file"
	}
	if lines := file.ReviewCoAuthorLines; lines != nil {
		if err := validateReviewCoAuthorLines(*lines); err != nil {
			return &FieldError{Field: "review_co_author_lines", Reason: err.Error()}
		}
		cfg.ReviewCoAuthorLines = cloneStrings(*lines)
		from["ReviewCoAuthorLines"] = "file"
	}
	if holders := file.ComputerUseHolders; holders != nil {
		if err := validateComputerUseHolders(*holders); err != nil {
			return &FieldError{Field: "computer_use_holders", Reason: err.Error()}
		}
		cfg.ComputerUseHolders = cloneStrings(*holders)
		from["ComputerUseHolders"] = "file"
	}
	if rules := file.RequestLimits; rules != nil {
		if err := requestLimitShapeError(*rules); err != nil {
			return &FieldError{Field: "request_limits", Reason: err.Error()}
		}
		cfg.RequestLimits = append((*rules)[:0:0], (*rules)...)
		from["RequestLimits"] = "file"
	}
	if rules := file.TimeLimits; rules != nil {
		if err := timeLimitShapeError(*rules); err != nil {
			return &FieldError{Field: "time_limits", Reason: err.Error()}
		}
		cfg.TimeLimits = append((*rules)[:0:0], (*rules)...)
		from["TimeLimits"] = "file"
	}
	if rules := file.MoneyLimits; rules != nil {
		if err := moneyLimitShapeError(*rules); err != nil {
			return &FieldError{Field: "money_limits", Reason: err.Error()}
		}
		cfg.MoneyLimits = append((*rules)[:0:0], (*rules)...)
		from["MoneyLimits"] = "file"
	}
	if origin := file.ProviderOrigin; origin != nil {
		cfg.ProviderOrigin = *origin
		from["ProviderOrigin"] = "file"
	}
	if providers := file.Providers; providers != nil {
		state := providers.DeepCopy()
		cfg.Providers = &state
		from["Providers"] = "file"
	}
	if revisions := file.StandingAgentRevisions; revisions != nil {
		values := make(map[string]uint64, len(*revisions))
		for id, revision := range *revisions {
			values[id] = revision
		}
		cfg.StandingAgentRevisions = values
		from["StandingAgentRevisions"] = "file"
	}
	return applyPagePermissionsFile(cfg, from, file.PagePermissions)
}

// requestLimitShapeError is the structural half of the request-limit rules
// validateSnapshot enforces (policy_validation.go:76-105), run at the seed door
// because a seed goes through Config.Validate, which does not reach that loop.
//
// It deliberately does NOT repeat validateSnapshot's binding-match check: at seed
// time the provider projection that produces the subscription bindings has not
// been compiled (ResolveModels runs after this, and Providers may itself be
// arriving in the same file), so a binding match here would refuse a correct file
// for a reason that is not yet knowable. That check stays where it can be
// answered, at the first durable revision.
func requestLimitShapeError(rules []seam.RequestLimitRule) error {
	seen := make(map[string]struct{}, len(rules))
	for i := range rules {
		rule := rules[i]
		if strings.TrimSpace(rule.PolicyID) == "" {
			return fmt.Errorf("each request limit needs a policy_id")
		}
		if _, duplicate := seen[rule.PolicyID]; duplicate {
			return fmt.Errorf("request limit policy_id %q is named twice", rule.PolicyID)
		}
		seen[rule.PolicyID] = struct{}{}
		_, startOffset := rule.WindowStart.Zone()
		_, endOffset := rule.WindowEnd.Zone()
		if rule.RequestLimit < 0 || rule.WindowStart.IsZero() || rule.WindowEnd.IsZero() ||
			startOffset != 0 || endOffset != 0 || !rule.WindowEnd.After(rule.WindowStart) {
			return fmt.Errorf("request limit %q needs a nonnegative limit and a positive UTC period", rule.PolicyID)
		}
	}
	return nil
}
