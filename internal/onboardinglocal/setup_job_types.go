package onboardinglocal

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

const SetupJobKind = "embedding_setup"

// SetupJobView is the owner-qualified projection of one retained setup job.
// Consent describes the historical approval, not the current configuration.
type SetupJobView struct {
	JobID               string
	OperationID         string
	PrincipalID         seam.OpaqueID
	Consent             seam.LocalModelSetupConsent
	Operation           seam.LocalModelOperation
	JobState            string
	EffectPhase         string
	EffectState         string
	EffectAcknowledged  bool
	CancelRequested     bool
	CleanupUnconfirmed  bool
	PersistenceInFlight bool
	CleanupAtRisk       bool
	CreatedAt           time.Time
	UpdatedAt           time.Time
	Archived            bool
	Version             string
	Resources           []setupResource
	OwnerActive         bool
	CleanupChecks       map[string]ownedCleanupCheckView
}

type setupConsent struct {
	Action         string `json:"action"`
	ConfigRevision uint64 `json:"config_revision"`
	Endpoint       string `json:"endpoint"`
	Model          string `json:"model"`
}

func setupConsentFrom(value seam.LocalModelSetupConsent) setupConsent {
	return setupConsent{Action: value.Action, ConfigRevision: value.ConfigRevision, Endpoint: value.Endpoint, Model: value.Model}
}

func (value setupConsent) toSeam() seam.LocalModelSetupConsent {
	return seam.LocalModelSetupConsent{Action: value.Action, ConfigRevision: value.ConfigRevision, Endpoint: value.Endpoint, Model: value.Model}
}

// setupJobBody is the sole kind-owned payload inside an ordinary jobs envelope.
type setupJobBody struct {
	Version            int                      `json:"version"`
	PrincipalID        seam.OpaqueID            `json:"principal_id"`
	CommandID          string                   `json:"command_id"`
	Consent            setupConsent             `json:"consent"`
	Operation          seam.LocalModelOperation `json:"operation"`
	CancelRequested    bool                     `json:"cancel_requested"`
	EffectPhase        string                   `json:"effect_phase"`
	EffectState        string                   `json:"effect_state"`
	EffectAcknowledged bool                     `json:"effect_acknowledged"`
	CleanupUnconfirmed bool                     `json:"cleanup_unconfirmed"`
	CleanupAtRisk      bool                     `json:"cleanup_at_risk"`
	Resources          []setupResource          `json:"resources,omitempty"`
}

// The hash is a filename-safe lookup key, not a replacement for comparing the
// complete qualified identity retained inside the envelope.
func setupJobID(principal seam.OpaqueID, commandID string) string {
	raw, _ := json.Marshal([2]string{string(principal), commandID})
	digest := sha256.Sum256(raw)
	return "embedding-setup-" + hex.EncodeToString(digest[:])
}

func setupJobVersion(job jobfiles.Job) string {
	raw, _ := json.Marshal(job)
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

func decodeSetupJob(job jobfiles.Job) (setupJobBody, error) {
	var body setupJobBody
	bad := errors.New("the retained setup job is invalid or unavailable")
	if job.Kind != SetupJobKind || len(job.Body) == 0 {
		return body, bad
	}
	dec := json.NewDecoder(bytes.NewReader(job.Body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || dec.Decode(&struct{}{}) != io.EOF {
		return setupJobBody{}, bad
	}
	// Older bodies may omit cleanup observations entirely. Preserve their
	// uncertainty on any later explicit mutation rather than decoding absence
	// as an affirmative clean result.
	var cleanupFields struct {
		Unconfirmed *bool `json:"cleanup_unconfirmed"`
		AtRisk      *bool `json:"cleanup_at_risk"`
	}
	if err := json.Unmarshal(job.Body, &cleanupFields); err != nil {
		return setupJobBody{}, bad
	}
	if (cleanupFields.Unconfirmed == nil || cleanupFields.AtRisk == nil) && (body.EffectPhase == "install" || body.EffectPhase == "start") {
		body.CleanupUnconfirmed = true
	}
	if body.Version != 1 || body.PrincipalID == "" || invalidToken(body.CommandID, 128) ||
		job.ID != setupJobID(body.PrincipalID, body.CommandID) || body.Consent.ConfigRevision == 0 ||
		(body.Consent.Action != "install" && body.Consent.Action != "start" && body.Consent.Action != "pull") ||
		invalidToken(body.Consent.Model, 256) {
		return setupJobBody{}, bad
	}
	if len(body.Resources) > maxSetupResources {
		return setupJobBody{}, bad
	}
	seen := make(map[string]bool, len(body.Resources))
	commands := make(map[string]bool, len(body.Resources))
	for _, resource := range body.Resources {
		if resource.ID == "" || len(resource.ID) > 64 || seen[resource.ID] || resource.Kind == "" || len(resource.Kind) > 64 ||
			len(resource.Root) > 4096 || len(resource.Path) > 4096 || len(resource.Related) > 64 ||
			len(resource.Identity.Filesystem) > 512 || len(resource.Identity.Mount) > 512 || len(resource.Identity.Provenance) > 64 || len(resource.RecoveryCommand) > 128 ||
			(resource.RecoveryVersion != "" && (len(resource.RecoveryVersion) != 64 || resource.RecoveryCommand == "")) ||
			(resource.RecoveryState == "") != (resource.RecoveryCommand == "") {
			return setupJobBody{}, bad
		}
		if id := resource.Identity.Process; id != nil && (len(id.MachineID) > 512 || len(id.CreationToken) > 512) {
			return setupJobBody{}, bad
		}
		seen[resource.ID] = true
		if resource.RecoveryCommand != "" {
			if invalidToken(resource.RecoveryCommand, 128) || commands[resource.RecoveryCommand] {
				return setupJobBody{}, bad
			}
			commands[resource.RecoveryCommand] = true
		}
		switch resource.State {
		case "reserved", "observed", "released", "unconfirmed", "not_created":
		default:
			return setupJobBody{}, bad
		}
		switch resource.RecoveryState {
		case "", "intent", "observed", "unconfirmed":
		default:
			return setupJobBody{}, bad
		}
	}
	if _, _, err := setupEndpoint(body.Consent.Endpoint); err != nil {
		return setupJobBody{}, bad
	}
	op := body.Operation
	if op.OperationID != body.CommandID || op.Kind != seam.LocalModelEmbeddingSetup || op.ModelBindingID != "" ||
		op.Endpoint != body.Consent.Endpoint || op.Model != body.Consent.Model || op.ConfigRevision == 0 ||
		op.Completed < 0 || op.Total < 0 {
		return setupJobBody{}, bad
	}
	switch body.EffectPhase {
	case "", "install", "start", "pull":
	default:
		return setupJobBody{}, bad
	}
	switch body.EffectState {
	case "", "intent", "completed", "unconfirmed":
	default:
		return setupJobBody{}, bad
	}
	switch op.Status {
	case seam.LocalModelQueued, seam.LocalModelRunning, seam.LocalModelSucceeded, seam.LocalModelFailed, seam.LocalModelCancelled, seam.LocalModelInterrupted:
	default:
		return setupJobBody{}, bad
	}
	switch job.State {
	case jobfiles.StateRunning, jobfiles.StateHeld, jobfiles.StateDone, jobfiles.StateFailed, jobfiles.StateCancelled, jobfiles.StateInterrupted:
	default:
		return setupJobBody{}, bad
	}
	return body, nil
}
