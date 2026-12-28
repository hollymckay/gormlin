package onboardinglocal

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (m *Manager) runEmbeddingSetup(op *operation) {
	defer m.wg.Done()
	defer m.maybeReleaseSetupLease(op)
	defer func() { m.mu.Lock(); close(op.done); m.bumpSetupProjection(); m.mu.Unlock() }()
	defer op.cancel()
	defer m.cleanupFailedSetup(op)
	defer m.lastRead(op) // however it ends, it reads the server no more
	defer m.recoverSetupWorkerPanic(op)
	m.setStatus(op, "running", "")
	installed := false
	startedApp := false
	authorized := false
	for {
		if op.ctx.Err() != nil {
			m.interrupted(op)
			return
		}
		revision, endpoint, model, err := m.embeddingConfig(op.ctx)
		if err != nil {
			if op.ctx.Err() != nil {
				m.interrupted(op)
			} else {
				m.fail(op, typedCause(err, "config_unavailable"))
			}
			return
		}
		if !setupConsentMatches(op.consent, revision, endpoint, model) {
			m.fail(op, "setup_changed")
			return
		}
		_, scope, _ := setupEndpoint(endpoint)
		m.updateTarget(op, revision, endpoint, model)
		state, models, observeErr := m.inspectTarget(op.ctx, endpoint, model)
		if op.ctx.Err() != nil {
			m.interrupted(op)
			return
		}
		if state.EmbeddingState == "remote" {
			m.fail(op, "embedding_remote")
			return
		}
		if observeErr == nil {
			if present, digest := embeddingPresent(models, model); present {
				m.lastRead(op)
				currentRevision, currentEndpoint, currentModel, configErr := m.embeddingConfig(op.ctx)
				if configErr != nil {
					m.fail(op, typedCause(configErr, "config_unavailable"))
					return
				}
				if !setupConsentMatches(op.consent, currentRevision, currentEndpoint, currentModel) {
					m.fail(op, "setup_changed")
					return
				}
				m.updateTarget(op, currentRevision, currentEndpoint, currentModel)
				m.finishSetup(op, "succeeded", "", digest)
				return
			}
		}
		// Every read of the server below is one try of this setup (probeTags);
		// a give-up right after a failed one names its failure (probeFailed).
		if !authorized {
			if setupAction(state) != op.consent.Action {
				if state.Cause == "owned_endpoint_unsupported" || state.Cause == "macos_custom_endpoint_manual" {
					m.fail(op, state.Cause, probeFailed(observeErr)...)
				} else {
					m.fail(op, "setup_changed", probeFailed(observeErr)...)
				}
				return
			}
			authorized = true
		}
		if scope == "local" && !installed && state.InstallState == "missing" && state.DaemonState != "reachable" {
			if op.consent.Action != "install" {
				m.fail(op, "setup_changed", probeFailed(observeErr)...)
				return
			}
			if !state.InstallAvailable {
				m.fail(op, state.Cause, probeFailed(observeErr)...)
				return
			}
			currentRevision, currentEndpoint, currentModel, configErr := m.embeddingConfig(op.ctx)
			if configErr != nil {
				m.fail(op, typedCause(configErr, "config_unavailable"))
				return
			}
			if !setupConsentMatches(op.consent, currentRevision, currentEndpoint, currentModel) {
				m.fail(op, "setup_changed")
				return
			}
			m.updateTarget(op, currentRevision, currentEndpoint, currentModel)
			// Recheck immediately before the installation side effect.
			fresh, _, freshErr := m.inspectTarget(op.ctx, currentEndpoint, currentModel)
			if op.ctx.Err() != nil {
				m.interrupted(op)
				return
			}
			if setupAction(fresh) != "install" {
				m.fail(op, "setup_changed", probeFailed(freshErr)...)
				return
			}
			if !m.setupStillApproved(op) {
				return
			}
			m.setStage(op, "install_download", currentRevision, currentEndpoint, currentModel)
			if !m.setupEffectIntent(op, "install") {
				m.interrupted(op)
				return
			}
			installErr := m.installer.install(op.ctx, m, op)
			if installErr != nil {
				m.lastRead(op) // a failed install ends setup: no further read
			}
			if !m.setupEffectFinished(op, installErr) {
				return
			}
			if err := installErr; err != nil {
				m.interruptedOrFailed(op, err)
				return
			}
			installed = true
			continue
		}
		if scope == "local" && !startedApp && state.InstallState == "installed" && state.DaemonState != "reachable" && state.AppPath != "" {
			if op.consent.Action != "start" && !(op.consent.Action == "install" && installed) {
				m.fail(op, "setup_changed", probeFailed(observeErr)...)
				return
			}
			if !m.setupStillApproved(op) {
				return
			}
			m.setStage(op, "install_launch", revision, endpoint, model)
			if !m.setupEffectIntent(op, "start") {
				m.interrupted(op)
				return
			}
			startErr := m.installer.start(op.ctx, m, op, state.AppPath)
			if !m.setupEffectFinished(op, startErr) {
				return
			}
			if err := startErr; err != nil {
				if _, probeErr := m.probeTags(op.ctx, endpoint); probeErr != nil {
					m.fail(op, typedCause(err, "install_launch_failed"), probeFailed(probeErr)...)
					return
				}
			}
			startedApp = true
		}
		if state.DaemonState != "reachable" {
			if op.consent.Action == "pull" {
				m.fail(op, "setup_changed", probeFailed(observeErr)...)
				return
			}
			m.setStage(op, "reconnect", revision, endpoint, model)
			if !m.waitForDaemon(op, state.Platform == "windows" || state.Platform == "linux" || state.Platform == "darwin") {
				return
			}
			continue
		}
		checkRevision, checkEndpoint, checkModel, err := m.embeddingConfig(op.ctx)
		if err != nil {
			m.fail(op, typedCause(err, "config_unavailable"))
			return
		}
		if !setupConsentMatches(op.consent, checkRevision, checkEndpoint, checkModel) {
			m.fail(op, "setup_changed")
			return
		}
		if (op.consent.Action == "install" && !installed) || (op.consent.Action == "start" && !startedApp) {
			m.fail(op, "setup_changed")
			return
		}
		fresh, _, freshErr := m.inspectTarget(op.ctx, checkEndpoint, checkModel)
		if op.ctx.Err() != nil {
			m.interrupted(op)
			return
		}
		if fresh.EmbeddingState == "remote" {
			m.fail(op, "embedding_remote")
			return
		}
		if freshErr != nil || fresh.DaemonState != "reachable" {
			m.fail(op, "setup_changed", probeFailed(freshErr)...)
			return
		}
		if fresh.EmbeddingState == "present" {
			m.lastRead(op)
			if !m.setupStillApproved(op) {
				return
			}
			m.finishSetup(op, "succeeded", "", fresh.Digest)
			return
		}
		if !m.setupStillApproved(op) {
			return
		}
		m.updateTarget(op, checkRevision, checkEndpoint, checkModel)
		m.setStage(op, "pull", checkRevision, checkEndpoint, checkModel)
		if !m.setupEffectIntent(op, "pull") {
			m.interrupted(op)
			return
		}
		pullErr := m.pull(op)
		if pullErr != nil {
			m.lastRead(op) // a failed pull ends setup: no further read
		}
		if !m.setupEffectFinished(op, pullErr) {
			return
		}
		if err := pullErr; err != nil {
			m.interruptedOrFailed(op, err)
			return
		}
		latestRevision, latestEndpoint, latestModel, err := m.embeddingConfig(op.ctx)
		if err != nil {
			m.fail(op, typedCause(err, "config_unavailable"))
			return
		}
		if !setupConsentMatches(op.consent, latestRevision, latestEndpoint, latestModel) {
			m.fail(op, "setup_changed")
			return
		}
		m.setStage(op, "verify", latestRevision, latestEndpoint, latestModel)
		verified, models, err := m.inspectTarget(op.ctx, latestEndpoint, latestModel)
		m.lastRead(op)
		if err != nil || verified.DaemonState != "reachable" {
			if err == nil {
				err = &Error{Cause: "endpoint_unavailable"}
			}
			m.interruptedOrFailed(op, err)
			return
		}
		currentRevision, currentEndpoint, currentModel, currentErr := m.embeddingConfig(op.ctx)
		if currentErr != nil {
			m.fail(op, typedCause(currentErr, "config_unavailable"))
			return
		}
		if !setupConsentMatches(op.consent, currentRevision, currentEndpoint, currentModel) {
			m.fail(op, "setup_changed")
			return
		}
		if verified.EmbeddingState == "remote" {
			m.fail(op, "embedding_remote")
			return
		}
		if present, digest := embeddingPresent(models, currentModel); present {
			m.finishSetup(op, "succeeded", "", digest)
			return
		}
		m.finishSetup(op, "failed", "embedding_missing", "")
		return
	}
}

func (m *Manager) inspectTarget(ctx context.Context, endpoint, model string) (*seam.LocalModelSetupState, []seam.LocalModel, error) {
	obs := m.installer.observe(ctx, m, nil)
	_, scope, err := setupEndpoint(endpoint)
	if err != nil {
		return m.setupMetadata(endpoint, model, 0, obs, "invalid_endpoint"), nil, err
	}
	if scope == "external" {
		obs.state, obs.available = "not_applicable", false
	}
	state := m.setupMetadata(endpoint, model, 0, obs, "")
	models, err := m.probeTags(ctx, endpoint)
	if err != nil {
		state.DaemonState, state.EmbeddingState, state.Cause = "unreachable", "unavailable", "endpoint_unavailable"
		markOwnedEndpointUnavailable(state, endpoint)
		return state, nil, err
	}
	state.DaemonState = "reachable"
	state.EmbeddingState, state.Digest = embeddingPresence(models, model)
	return state, models, nil
}
