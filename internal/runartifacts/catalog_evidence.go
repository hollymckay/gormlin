package runartifacts

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// currentEvidence returns the run's evidence part: the cached one when nothing
// it was built from has changed (catalog_parts.go says what does), else a new one.
func (s *Store) currentEvidence(ctx context.Context, run seam.OpaqueID, principal string, prior *evidencePart, refresh bool, trace *catalogTrace) *evidencePart {
	recordErr := s.loadEvidenceRecord(run)
	generation := s.evidenceGeneration(run)
	started := time.Now()
	logs, logErr := s.sources.LogExports(ctx, principal, run)
	logPrint := logExportsPrint(logs, logErr)
	trace.stage("log_exports", started)
	stamp := s.jobsStamp()
	var jobs []seam.JobRecord
	var jobsErr error
	var jobsPrinted string
	if prior != nil && prior.jobsErr == nil && recordErr == nil && stamp != "" && stamp == prior.jobsStamp {
		jobs, jobsErr, jobsPrinted = prior.jobs, prior.jobsErr, prior.jobsPrint
	} else {
		started = time.Now()
		jobs, jobsErr = s.runJobs(ctx, run)
		jobsErr = errors.Join(jobsErr, recordErr)
		jobsPrinted = jobsPrint(jobs, jobsErr)
		trace.stage("command_jobs", started)
	}
	transcripts, transcriptPrint, transcriptErr := s.transcriptPresence(ctx, run, principal)
	transcriptErr = errors.Join(transcriptErr, recordErr)
	reason := ""
	switch {
	case prior == nil:
		reason = "first_read"
	case refresh:
		reason = "refresh"
	case generation != prior.generation:
		reason = "evidence"
	case logPrint != prior.logs:
		reason = "log_exports"
	case transcriptPrint != prior.transcriptPrint:
		reason = "transcript_placement"
	case jobsPrinted != prior.jobsPrint:
		reason = "command_jobs"
	}
	if reason == "" {
		kept := *prior
		kept.jobsStamp = stamp
		return &kept
	}
	trace.evidence = "rebuilt:" + reason
	started = time.Now()
	s.stats.evidenceBuilds.Add(1)
	out := catalogSnapshot{Files: []seam.RunArtifactFile{}, Resources: []seam.RunArtifactResource{}, OpenReceipts: []seam.RunArtifactsOpenReceipt{}, Issues: []seam.RunArtifactIssue{}}
	out.Issues = append(out.Issues, s.transcriptIssues(run)...)
	s.readSource(run, "dag_logs", &out, func() error { return s.logExportFiles(logs, logErr, run, &out) })
	s.readSource(run, "job_output", &out, func() error { return s.jobOutputFiles(jobs, jobsErr, run, &out) })
	s.readSource(run, "transcripts", &out, func() error { s.readTranscriptExports(transcripts, &out); return transcriptErr })
	s.readSource(run, "open_actions", &out, func() error { return s.readOpenReceipts(ctx, run, principal, &out) })
	trace.stage("evidence_files", started)
	return &evidencePart{version: s.cache.nextVersion(), files: out.Files, resources: out.Resources, receipts: out.OpenReceipts, issues: out.Issues,
		generation: generation, transcriptPrint: transcriptPrint, logs: logPrint, jobsStamp: stamp, jobsPrint: jobsPrinted, jobs: jobs, jobsErr: jobsErr}
}

func (s *Store) runJobs(ctx context.Context, run seam.OpaqueID) ([]seam.JobRecord, error) {
	if s.jobs == nil {
		return nil, errors.New("run artifacts: command jobs are not connected")
	}
	return s.jobs.JobsForRun(ctx, run)
}

func (s *Store) transcriptPresence(ctx context.Context, run seam.OpaqueID, principal string) ([]exportRecord, string, error) {
	exports := s.mem.transcriptExports(seam.OpaqueID(principal), run)
	var fingerprint strings.Builder
	var failures []error
	for i := range exports {
		rec := &exports[i]
		if !rec.Referenced || s.transcripts == nil {
			continue
		}
		_, _, err := s.transcripts.ArtifactTranscript(ctx, rec.coordinate())
		rec.Deleted = transcriptDeleted(err)
		switch {
		case rec.Deleted:
			fingerprint.WriteByte('d')
		case err != nil:
			fingerprint.WriteByte('e')
			failures = append(failures, err)
		default:
			fingerprint.WriteByte('p')
		}
	}
	return exports, fingerprint.String(), errors.Join(failures...)
}
