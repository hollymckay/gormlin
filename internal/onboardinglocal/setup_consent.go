package onboardinglocal

import "github.com/jeffpierce/gormlin/internal/seam"

// setupConsentMatches compares what the person agreed to: the server and the model.
// Any other setting may change while setup runs. The settings revision is not
// compared: connecting an AI service on the first setup page advances it, and that
// stopped the Ollama install running beside it.
func setupConsentMatches(consent seam.LocalModelSetupConsent, endpoint, model string) bool {
	return consent.Endpoint == endpoint && consent.Model == model
}

// setupAction describes the next host effect, not a promise that the model
// can produce embeddings. Explicit remote rows are never pulled here.
func setupAction(state *seam.LocalModelSetupState) string {
	if state == nil || state.EmbeddingState == "present" || state.EmbeddingState == "remote" {
		return ""
	}
	if state.DaemonState == "reachable" && state.EmbeddingState == "missing" {
		return "pull"
	}
	if state.EndpointScope != "local" || state.DaemonState == "reachable" {
		return ""
	}
	if state.Cause == "owned_endpoint_unsupported" || state.Cause == "macos_custom_endpoint_manual" {
		return ""
	}
	if state.InstallState == "missing" && state.InstallAvailable {
		return "install"
	}
	if state.InstallState == "installed" && state.AppPath != "" {
		return "start"
	}
	return ""
}

func (m *Manager) setupStillApproved(op *operation) bool {
	_, endpoint, model, err := m.embeddingConfig(op.ctx)
	if err != nil {
		if op.ctx.Err() != nil {
			m.interrupted(op)
		} else {
			m.fail(op, typedCause(err, "config_unavailable"))
		}
		return false
	}
	if !setupConsentMatches(op.consent, endpoint, model) {
		m.fail(op, "setup_changed")
		return false
	}
	return true
}
