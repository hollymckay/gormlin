package onboardinglocal

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func unavailableSetupJob() error {
	return &Error{Cause: "operation_not_found", Message: "The setup job is unavailable for this principal."}
}

func unavailableSetupStorage() error {
	return &Error{Cause: "setup_storage_unavailable", Message: "Setup job storage could not be confirmed."}
}

func (m *Manager) readSetupJobStore() (*jobfiles.Store, error) {
	m.mu.Lock()
	store := m.setupJobs
	m.mu.Unlock()
	if store == nil {
		return nil, &Error{Cause: "setup_storage_unavailable", Message: "Setup job storage is unavailable."}
	}
	return store, nil
}

// A cold attempt owns the last confirmed version and the currently selected
// exact candidate. Outcome selection is protected by m.mu and the epoch.
type coldSetupRead struct {
	principal seam.OpaqueID
	original  jobfiles.Job
	prepared  jobfiles.Job
	idle      bool
}

func (m *Manager) coldSetupReads() (map[string]coldSetupRead, uint64, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	epoch, ok := m.setupProjectionVersion()
	if !ok {
		return nil, 0, false
	}
	reads := make(map[string]coldSetupRead, len(m.setupColdAttempts))
	for id, cold := range m.setupColdAttempts {
		if cold == nil || cold.attempt == nil || cold.principal == "" || cold.original.ID != id ||
			cold.attempt.prepared.ID != id || cold.original.Kind != SetupJobKind || cold.attempt.prepared.Kind != SetupJobKind {
			return nil, 0, false
		}
		original, prepared := cold.original, cold.attempt.prepared
		original.Body = append([]byte(nil), original.Body...)
		prepared.Body = append([]byte(nil), prepared.Body...)
		op := m.ops[id]
		liveOwner := op != nil && op.setupLease != nil
		reads[id] = coldSetupRead{principal: cold.principal, original: original, prepared: prepared, idle: !cold.busy && !liveOwner}
	}
	return reads, epoch, true
}

// qualifyColdSetupJob answers with the last confirmed version when the file holds it or the
// attempted one. A file holding anything else is shown as it is: this process
// is the only writer, so a different version is a newer one.
func qualifyColdSetupJob(read coldSetupRead, job jobfiles.Job, archived bool) jobfiles.Job {
	actual, actualErr := json.Marshal(job)
	original, originalErr := json.Marshal(read.original)
	prepared, preparedErr := json.Marshal(read.prepared)
	if archived || actualErr != nil || originalErr != nil || preparedErr != nil || (!bytes.Equal(actual, original) && !bytes.Equal(actual, prepared)) {
		return job
	}
	return read.original
}

// Jobs persists RawMessage with indentation; compare the entire normalized
// envelope, matching the exact confirmation path's JSON representation.
func sameSetupJobEnvelope(left, right jobfiles.Job) bool {
	a, aErr := json.Marshal(left)
	b, bErr := json.Marshal(right)
	return aErr == nil && bErr == nil && bytes.Equal(a, b)
}

// ReadSetupJob resolves exactly one retained setup job for the trusted caller.
// It does not adopt or restart a job merely because its envelope says running.
func (m *Manager) ReadSetupJob(ctx context.Context, principal seam.OpaqueID, jobID string) (SetupJobView, error) {
	if ctx == nil || principal == "" || jobID == "" {
		return SetupJobView{}, unavailableSetupJob()
	}
	if err := ctx.Err(); err != nil {
		return SetupJobView{}, err
	}
	// Retry a retained lease only for the exact owner identified by this
	// principal. The lease helper checks all remaining cleanup obligations.
	m.mu.Lock()
	op := m.ops[jobID]
	if op == nil || op.kind != "embedding_setup" || op.principalID != principal || op.setupJobID != jobID || setupJobID(principal, op.id) != jobID {
		op = nil
	}
	m.mu.Unlock()
	if op != nil {
		m.maybeReleaseSetupLease(op)
	}
	store, err := m.readSetupJobStore()
	if err != nil {
		return SetupJobView{}, err
	}
	cold, _, ok := m.coldSetupReads()
	if !ok {
		m.log.Warn("onboarding setup read ignored unresolved write attempts", "module", "onboarding.local", "job_id", jobID, "cause_type", "cold_attempts_unresolved")
		cold = nil
	}
	read, hasCold := cold[jobID]
	if hasCold && read.principal != principal {
		return SetupJobView{}, unavailableSetupJob()
	}
	job, archived, err := store.ReadRetained(jobID)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return SetupJobView{}, ctxErr
	}
	pending, hasPending := m.pendingSetupAdmission(principal, jobID)
	if err != nil {
		if hasCold {
			// The file cannot be read now; this process knows the last version it confirmed.
			m.log.Info("onboarding setup read used the last confirmed version", "module", "onboarding.local", "job_id", jobID, "error", err.Error())
			job, archived, err = read.original, false, nil
		} else if jobfiles.IsMissing(err) && hasPending {
			job, archived, err = pending, false, nil
		} else if jobfiles.IsMissing(err) {
			return SetupJobView{}, unavailableSetupJob()
		} else {
			return SetupJobView{}, unavailableSetupStorage()
		}
	}
	if hasCold {
		job = qualifyColdSetupJob(read, job, archived)
	}
	if err := ctx.Err(); err != nil {
		return SetupJobView{}, err
	}
	if job.Kind != SetupJobKind {
		return SetupJobView{}, unavailableSetupJob()
	}
	body, err := decodeSetupJob(job)
	if err != nil {
		return SetupJobView{}, unavailableSetupStorage()
	}
	if body.PrincipalID != principal {
		return SetupJobView{}, unavailableSetupJob()
	}
	view := m.projectSetupJob(job, archived, body)
	if hasCold {
		view.Operation = body.Operation
		view.Operation.Cause = "persistence_unconfirmed"
		view.JobState = job.State
		if read.idle && (view.Operation.Status == seam.LocalModelQueued || view.Operation.Status == seam.LocalModelRunning) {
			view.Operation.Status = seam.LocalModelInterrupted
			view.JobState = jobfiles.StateInterrupted
		}
		view.EffectPhase, view.EffectState = body.EffectPhase, body.EffectState
		view.EffectAcknowledged, view.CancelRequested = body.EffectAcknowledged, body.CancelRequested
		view.OwnerActive, view.CleanupUnconfirmed = true, true
	}
	if err := ctx.Err(); err != nil {
		return SetupJobView{}, err
	}
	return view, nil
}

func (m *Manager) projectSetupJob(job jobfiles.Job, archived bool, body setupJobBody) SetupJobView {
	view := SetupJobView{
		JobID: job.ID, OperationID: body.CommandID, PrincipalID: body.PrincipalID,
		Consent: body.Consent.toSeam(), Operation: body.Operation, JobState: job.State,
		EffectPhase: body.EffectPhase, EffectState: body.EffectState, EffectAcknowledged: body.EffectAcknowledged, CancelRequested: body.CancelRequested,
		CleanupUnconfirmed: body.CleanupUnconfirmed, CleanupAtRisk: body.CleanupAtRisk, CreatedAt: job.CreatedAt, UpdatedAt: job.UpdatedAt, Archived: archived,
		Version:   setupJobVersion(job),
		Resources: append([]setupResource(nil), body.Resources...),
	}
	m.mu.Lock()
	op := m.ops[job.ID]
	admitting := !archived && m.ownsSetupAdmissionCandidateLocked(job, body)
	cold := m.setupColdAttempts[job.ID]
	coldPending := !archived && cold != nil && cold.principal == body.PrincipalID
	live := !archived && op != nil && op.kind == "embedding_setup" && op.principalID == body.PrincipalID &&
		op.setupJobID == job.ID && op.consent == body.Consent.toSeam()
	view.OwnerActive = (live && op.setupLease != nil) || admitting || m.setupRecoveries[job.ID] || coldPending
	retry := m.setupRetryWorker
	retryInFlight := !archived && retry != nil && retry.inFlight && retry.principal == body.PrincipalID && retry.jobID == job.ID && retry.version == view.Version
	view.PersistenceInFlight = admitting || retryInFlight || (coldPending && cold.busy) || (live && (op.setupReconciling || (op.setupStatusAttempt != nil && op.setupStatusAttempt.inFlight)))
	if coldPending {
		view.CleanupUnconfirmed = true
	}
	if live {
		view.Operation = op.view
		view.CancelRequested = op.cancelRequested
		view.EffectPhase, view.EffectState = op.effectPhase, op.effectState
		if op.setupAggregateDirty || op.cleanupProducers != 0 {
			view.CleanupUnconfirmed = true
			view.CleanupAtRisk = true
		}
		if op.setupAggregateDirty {
			view.Operation.Cause = "persistence_unconfirmed"
		}
		if op.setupPersistError || op.setupCancelPending != 0 {
			view.Operation.Cause = "persistence_unconfirmed"
			view.EffectState = "unconfirmed"
			select {
			case <-op.done:
				view.Operation.Status = seam.LocalModelInterrupted
				view.JobState = jobfiles.StateInterrupted
			default:
			}
		}
		if m.setupCleanupUnconfirmedLocked(op) {
			view.CleanupUnconfirmed = true
		}
		for path, owner := range m.retainedPaths {
			if owner == op && path != "" {
				view.CleanupUnconfirmed = true
			}
		}
		view.CleanupChecks = make(map[string]ownedCleanupCheckView)
		for _, resource := range view.Resources {
			if resource.Kind != "process" {
				continue
			}
			_, _, cleanup := m.ownedCleanupForCheckLocked(body.PrincipalID, job.ID, resource.ID)
			if cleanup == nil {
				continue
			}
			checkView := ownedCleanupCheckView{available: !m.closed && m.setupCleanupCheck == nil}
			if check := cleanup.check; check != nil && check.version == view.Version {
				checkView.state = check.state
				if check.state == "observed" {
					checkView.rootExited, checkView.groupEmpty = check.exit.RootExited, check.exit.GroupEmpty
				}
			}
			if check := m.setupCleanupCheck; check != nil && check.principal == body.PrincipalID && check.jobID == job.ID && check.resourceID == resource.ID && check.version == view.Version && check.state == "checking" {
				checkView.state = "checking"
			}
			view.CleanupChecks[resource.ID] = checkView
		}
	}
	m.mu.Unlock()
	if !live && !admitting && len(body.Resources) == 0 && (body.EffectPhase == "install" || body.EffectPhase == "start") &&
		(body.EffectState == "intent" || body.EffectState == "unconfirmed") {
		view.CleanupUnconfirmed = true
	}
	if !live && !admitting {
		left := len(body.Resources) == 0 && body.CleanupAtRisk
		for _, resource := range body.Resources {
			if resource.State != "released" && resource.State != "not_created" {
				left = true
				break
			}
		}
		if left {
			view.CleanupUnconfirmed = true
		} else if len(body.Resources) != 0 && !coldPending {
			// The last save of a setup is made while its server is being stopped, so it still says that something may be left.
			view.CleanupUnconfirmed, view.CleanupAtRisk = false, false
		}
	}
	// The job file of a setup says running for as long as the server it started runs. That does not make a setup
	// that had finished an interrupted one.
	finished := body.Operation.Status == seam.LocalModelSucceeded || body.Operation.Status == seam.LocalModelFailed || body.Operation.Status == seam.LocalModelCancelled
	if !live && !admitting && finished {
		view.JobState = setupEnvelopeState(body.Operation.Status)
	} else if !live && !admitting && (job.State == jobfiles.StateRunning || job.State == jobfiles.StateHeld || job.State == jobfiles.StateInterrupted ||
		body.Operation.Status == seam.LocalModelQueued || body.Operation.Status == seam.LocalModelRunning) {
		view.JobState = jobfiles.StateInterrupted
		view.Operation.Status = seam.LocalModelInterrupted
		view.Operation.Cause = "outcome_unknown"
		if view.EffectPhase != "" && view.EffectState != "completed" {
			view.EffectState = "unconfirmed"
		}
	}
	if coldPending {
		view.Operation.Cause = "persistence_unconfirmed"
	}
	return view
}
