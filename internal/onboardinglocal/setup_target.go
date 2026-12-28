package onboardinglocal

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// resolveSetupTarget fills the setup target from the host's embedding
// configuration as the click arrives (gormlin:154 S2-35): the operator's click
// names only the action; the host decides which endpoint and model it applies
// to. A config that cannot be read is the only refusal (config_unavailable).
func (m *Manager) resolveSetupTarget(ctx context.Context, commandID string, consent seam.LocalModelSetupConsent) (seam.LocalModelSetupConsent, error) {
	revision, endpoint, model, err := m.embeddingConfig(ctx)
	if err != nil {
		m.log.Info("onboarding setup target unavailable", "module", "onboarding.local", "operation_id", commandID, "action", consent.Action, "cause_type", typedCause(err, "config_unavailable"))
		return consent, err
	}
	consent.ConfigRevision, consent.Endpoint, consent.Model = revision, endpoint, model
	m.log.Info("onboarding setup target resolved", "module", "onboarding.local", "operation_id", commandID, "action", consent.Action, "config_revision", revision, "model", model)
	return consent, nil
}

// adoptSetupTarget keeps the admission on the configuration read just before
// the setup is recorded; a save between the two reads moves the target and is
// logged, never refused.
func (m *Manager) adoptSetupTarget(commandID string, consent seam.LocalModelSetupConsent, revision uint64, endpoint, model string) seam.LocalModelSetupConsent {
	if setupConsentMatches(consent, endpoint, model) {
		consent.ConfigRevision = revision
		return consent
	}
	m.log.Info("onboarding setup target moved during admission", "module", "onboarding.local", "operation_id", commandID, "action", consent.Action,
		"resolved_config_revision", consent.ConfigRevision, "config_revision", revision, "resolved_model", consent.Model, "model", model, "decision", "target_moved")
	consent.ConfigRevision, consent.Endpoint, consent.Model = revision, endpoint, model
	return consent
}
