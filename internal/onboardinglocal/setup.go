package onboardinglocal

import (
	"context"
	"errors"
	"strings"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func (m *Manager) ReadSetup(ctx context.Context, operationID string) (seam.LocalModelSnapshot, error) {
	return seam.LocalModelSnapshot{}, &Error{Cause: "principal_required", Message: "Setup requires a qualified operator."}
}

func (m *Manager) StartEmbeddingSetup(ctx context.Context, commandID string, consent seam.LocalModelSetupConsent) (seam.LocalModelSnapshot, error) {
	return seam.LocalModelSnapshot{}, &Error{Cause: "principal_required", Message: "Setup requires a qualified operator."}
}

// ErrEmbeddingAccountSelected is what the embedding config reader returns
// when a provider account is the embedder. The configured model then names
// that provider's model, not one on the local Ollama, so setup must neither
// look for it locally nor pull it.
var ErrEmbeddingAccountSelected = errors.New("onboardinglocal: embedding account selected")

func (m *Manager) embeddingConfig(ctx context.Context) (uint64, string, string, error) {
	if m.readEmbeddingConfig == nil {
		return 0, "", "", &Error{Cause: "config_unavailable", Message: "The configured embedding endpoint and model are unavailable."}
	}
	revision, endpoint, model, err := m.readEmbeddingConfig(ctx)
	if errors.Is(err, ErrEmbeddingAccountSelected) {
		return 0, "", "", &Error{Cause: "embedding_account_selected", Message: "Embeddings use a provider account, so there is no local Ollama embedding model to set up."}
	}
	if err != nil {
		return 0, "", "", &Error{Cause: "config_unavailable", Message: "The configured embedding endpoint and model could not be read."}
	}
	if revision == 0 || strings.TrimSpace(model) == "" || invalidToken(model, 256) {
		return 0, "", "", &Error{Cause: "config_unavailable", Message: "The configured embedding endpoint and model are incomplete."}
	}
	if _, _, err := setupEndpoint(endpoint); err != nil {
		return revision, endpoint, model, err
	}
	return revision, endpoint, model, nil
}

func (m *Manager) setupSnapshot(ctx context.Context, operationID string, revision uint64, endpoint, model string) (seam.LocalModelSnapshot, error) {
	observation := m.installer.observe(ctx, m, nil)
	_, scope, endpointErr := setupEndpoint(endpoint)
	if endpointErr != nil {
		return seam.LocalModelSnapshot{}, endpointErr
	}
	if scope == "external" {
		observation.state, observation.available = "not_applicable", false
	}
	state := m.setupMetadata(endpoint, model, revision, observation, "")
	snapshot := seam.LocalModelSnapshot{SchemaVersion: seam.OnboardingLocalModelsSchema, ConfigRevision: revision,
		Endpoint: endpoint, Models: []seam.LocalModel{}, SetupState: state}
	m.mu.Lock()
	var op *operation
	if operationID != "" {
		op = m.ops[operationID]
		if op != nil && op.kind != "embedding_setup" {
			op = nil
		}
	} else {
		for _, candidate := range m.ops {
			if candidate.kind == "embedding_setup" && (op == nil || candidate.seq > op.seq) {
				op = candidate
			}
		}
	}
	if op != nil {
		view := op.view
		if view.Cause != "process_cleanup_unconfirmed" {
			for _, owner := range m.retainedPaths {
				if owner == op {
					view.Cause = "staging_cleanup_unconfirmed"
					break
				}
			}
		}
		snapshot.Operation = &view
	} else if operationID != "" {
		snapshot.OperationError = "operation_not_found"
	}
	// The page reads this on every change of a running setup, once a second
	// while setup waits for the server. While a setup runs against this same
	// endpoint and will still read it (not past its last read, readsDone) the
	// read is one more try of that setup (diag.WithRetry): setup reads the
	// server again or gives up and names its own failure. The try ends when
	// setup stops reading (endReadsLocked), even mid-read. Any other read
	// (setup ended or past its last read, or another endpoint) is the page's
	// one read and logs its failure as before.
	var try *diag.RetryScope
	if op != nil && op.view.Status == seam.LocalModelRunning && op.endpoint == endpoint && !op.readsDone {
		ctx, try = diag.WithRetry(ctx)
		if op.pageReads == nil {
			op.pageReads = setupPageReads{}
		}
		op.pageReads[try] = struct{}{}
	}
	m.mu.Unlock()
	models, err := m.tagsAt(ctx, endpoint)
	if try != nil {
		m.mu.Lock()
		delete(op.pageReads, try)
		m.mu.Unlock()
		try.Done()
	}
	if err != nil {
		state.DaemonState, state.EmbeddingState = "unreachable", "unavailable"
		if state.Cause == "" || state.Cause == "observation_pending" {
			state.Cause = "endpoint_unavailable"
		}
		markOwnedEndpointUnavailable(state, endpoint)
		return snapshot, nil
	}
	snapshot.Models, snapshot.InventoryObserved = models, true
	snapshot.ObservedAt = now()
	state.DaemonState = "reachable"
	state.EmbeddingState, state.Digest = embeddingPresence(models, model)
	if state.EmbeddingState == "present" {
		state.Cause = ""
	} else if state.EmbeddingState == "remote" {
		state.Cause = "embedding_remote"
	} else if state.Cause == "" || state.Cause == "observation_pending" {
		state.Cause = "embedding_missing"
	}
	return snapshot, nil
}

func (m *Manager) setupMetadata(endpoint, model string, revision uint64, obs installObservation, cause string) *seam.LocalModelSetupState {
	_, scope, endpointErr := setupEndpoint(endpoint)
	if endpointErr != nil {
		scope, cause = "invalid", "invalid_endpoint"
	}
	if obs.cause != "" {
		cause = obs.cause
	}
	if scope == "external" {
		obs.state, obs.available, cause = "not_applicable", false, ""
	}
	if scope != "local" || ownedEndpointCause(obs.platform, endpoint) != "" {
		obs.place = "" // Gormlin does not start the Ollama at this address
	}
	return &seam.LocalModelSetupState{Platform: seam.LocalModelPlatform(obs.platform), EndpointScope: seam.LocalModelEndpointScope(scope), InstallState: seam.LocalModelInstallState(obs.state),
		DaemonState: "pending", EmbeddingState: "pending", ConfiguredModel: model, Cause: cause,
		MinimumOS: obs.minimumOS, AppPath: obs.appPath, InstallPlace: obs.place, InstallAvailable: scope == "local" && obs.available,
		InstallEffects: append([]string(nil), obs.effects...)}
}

func embeddingPresence(models []seam.LocalModel, target string) (seam.LocalModelEmbeddingState, string) {
	remote := false
	for _, model := range models {
		if canonicalModel(target) != canonicalModel(model.ID) {
			continue
		}
		if model.RemoteModel != "" || model.RemoteHost != "" {
			remote = true
			continue
		}
		if model.Digest != "" {
			return "present", model.Digest
		}
	}
	if remote {
		return "remote", ""
	}
	return "missing", ""
}

func embeddingPresent(models []seam.LocalModel, target string) (bool, string) {
	state, digest := embeddingPresence(models, target)
	return state == "present", digest
}

func typedCause(err error, fallback string) string {
	var typed *Error
	if errors.As(err, &typed) && typed.Cause != "" {
		return typed.Cause
	}
	return fallback
}
