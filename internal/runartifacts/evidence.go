package runartifacts

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// CaptureRunArtifactEvidence qualifies a drained command capture using its
// envelope. Its output bytes stay with the job owner.
func (s *Store) CaptureRunArtifactEvidence(ctx context.Context, request seam.RunArtifactEvidenceCapture) (seam.RunArtifactEvidenceReceipt, error) {
	var out seam.RunArtifactEvidenceReceipt
	if s == nil || s.mem == nil || s.jobs == nil || request.RunID == "" || request.ResourceID == "" || request.AttemptID == "" {
		return out, artifactError("evidence_identity", "The exact run output resource is incomplete.")
	}
	if err := s.loadEvidenceRecord(request.RunID); err != nil {
		return out, err
	}
	if old, ok := s.mem.export("", request.RunID, "job_output", request.ResourceID, request.AttemptID); ok {
		return s.outputReferenceReceipt(ctx, old, "already_recorded"), nil
	}
	target := seam.JobTarget{JobID: request.ResourceID, JobAttemptID: request.AttemptID}
	record, err := s.jobs.Get(ctx, target)
	if missingJob(err) {
		s.log.WarnContext(ctx, "run output evidence decision", "run_id", request.RunID, "resource_id", target.JobID, "attempt_id", target.JobAttemptID,
			"decision", "not_recorded", "reason", "job_missing", "cause", err.Error())
	}
	if err != nil {
		return out, err
	}
	if record.JobTarget != target || record.Producer.Upstream == nil || record.Producer.Upstream.RunID != request.RunID {
		return out, artifactError("evidence_identity", "The command does not match the requested run output.")
	}
	return s.referenceOutput(ctx, request.RunID, record)
}

// The refresh pass already has the verified hot or archived envelope. Use
// that snapshot instead of resolving it a second time across moves/deletes.
func (s *Store) referenceOutput(ctx context.Context, run seam.OpaqueID, record seam.JobRecord) (seam.RunArtifactEvidenceReceipt, error) {
	var out seam.RunArtifactEvidenceReceipt
	target := record.JobTarget
	origin := record.Producer
	if record.State != seam.JobTerminal {
		return out, artifactError("evidence_job_running", "The command is still running; its output is listed when it ends.")
	}
	if record.Output == nil {
		return out, artifactError("evidence_incomplete", "The command has no output capture.")
	}
	coverage := *record.Output
	// A capture still open past outputCloseGrace never closes (its process
	// died): its output is listed as it stands.
	if (!coverage.Closed || !coverage.DrainComplete) && time.Since(record.UpdatedAt) < outputCloseGrace {
		return out, artifactError("evidence_incomplete", "Command output is still being written; it is listed once its capture closes.")
	}
	// An exit that was never observed leaves ExitObserved false and no code;
	// the output is listed all the same.
	rec, changed := s.mem.putReference(exportRecord{ID: seam.NewOpaqueID(), Artifact: seam.NewOpaqueID(), Source: seam.NewOpaqueID(),
		Principal: origin.PrincipalID, Run: run, Kind: "job_output", Resource: target.JobID, Attempt: target.JobAttemptID,
		Path: "job-output-" + shortIdentity(target.JobID) + "-" + shortIdentity(target.JobAttemptID), Size: coverage.RetainedBytes, Coverage: mustJSON(coverage),
		ExitObserved: exitCode(record.Exit) != nil, ExitCode: exitCode(record.Exit), Referenced: true, Settled: true, Created: time.Now().UTC()})
	if changed {
		s.evidenceChanged(run)
	}
	return s.outputReferenceReceipt(ctx, rec, "retained_job_output"), nil
}

func (s *Store) outputReferenceReceipt(ctx context.Context, rec exportRecord, reason string) seam.RunArtifactEvidenceReceipt {
	decision := "referenced"
	if !rec.Referenced {
		decision, reason = "copied", "existing_legacy_copy"
	}
	s.log.DebugContext(ctx, "run output evidence decision", "run_id", rec.Run, "resource_id", rec.Resource,
		"attempt_id", rec.Attempt, "decision", decision, "reason", reason, "bytes", rec.Size)
	return seam.RunArtifactEvidenceReceipt{RunID: rec.Run, PublicationID: rec.ID, ArtifactID: rec.Artifact, SourceID: rec.Source,
		Path: rec.Path, Digest: rec.Digest, Size: rec.Size, ExitObserved: rec.ExitObserved, ExitCode: rec.ExitCode}
}

func missingJob(err error) bool {
	var typed interface{ JobErrorCode() seam.Code }
	return errors.As(err, &typed) && typed.JobErrorCode() == seam.CodeJobMissing
}

func exitCode(exit *seam.JobProcessExit) *int {
	if exit == nil || exit.RootExitCode == nil {
		return nil
	}
	value := int(*exit.RootExitCode)
	return &value
}
func mustJSON(value any) string { raw, _ := json.Marshal(value); return strings.TrimSpace(string(raw)) }
