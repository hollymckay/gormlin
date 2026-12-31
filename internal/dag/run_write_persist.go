package dag

import (
	"bytes"
	"encoding/json"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
)

// persistRunFile writes the run's job file. It takes no registry lock: the
// caller holds the run's own write lock (or the registry lock at load), and a
// write to one run never makes another run or a read wait.
//
// A writer that returns an error after it was entered leaves the file in an
// unknown state. That is settled here, at once, by reading the file back
// (settleUnknownRunWrite): if the new body landed the write succeeded; if the
// old one is still there the write failed; either way the run carries on. attempted is true only when
// the file could not be read back, so the caller still treats its resources as
// possibly in use. adopted is the run as found on disk when it matches neither
// the new nor the prior body.
func (s *Store) persistRunFile(r, prior *runDoc, notices *[]func()) (attempted bool, adopted *runDoc, err error) {
	jobs, err := s.jobs()
	if err != nil {
		return false, nil, err
	}
	if prior == nil || prior.GoalID != r.GoalID {
		if err := linkGoalRun(s.homes.Files, r); err != nil {
			return false, nil, err
		}
	}
	body, err := json.Marshal(r)
	if err != nil {
		return false, nil, err
	}
	created := parseTime(r.CreatedAt)
	state := envelopeState(r)
	var notice func()
	defer func() {
		original := recover()
		if notice != nil {
			*notices = append(*notices, notice)
			if original != nil || err != nil {
				var landed bool
				attempted, landed, adopted = s.settleUnknownRunWrite(jobs, r, prior, body, err, notices)
				if landed {
					err = nil
				}
				if original != nil {
					// The panic still propagates; the file outcome is settled above.
					panic(original)
				}
			}
		} else if original != nil {
			panic(original)
		}
	}()
	err = jobs.WriteDeferred(jobfiles.Job{ID: string(r.RunID), Kind: kindDAG, Title: r.Title, State: state, RecoveryPending: recoveryPending(r), Cause: runCause(r, state), CreatedAt: created,
		Owner: jobfiles.Owner{ConversationID: string(r.Parent.ConversationID), StandingAgentID: string(r.Parent.StandingAgentID)}, Body: body}, &notice)
	return notice != nil && err != nil, nil, err
}

// settleUnknownRunWrite resolves a run write whose outcome is unknown: it
// reads the run file back and compares it with the body that was being written. It logs
// "dag run write unconfirmed resolved by reload" with the outcome. The registry
// is never poisoned: nothing here blocks another run, the run list or a new run.
func (s *Store) settleUnknownRunWrite(jobs *jobfiles.Store, r, prior *runDoc, body []byte, writeErr error, notices *[]func()) (unresolved, landed bool, adopted *runDoc) {
	id := string(r.RunID)
	cause := ""
	if writeErr != nil {
		cause = writeErr.Error()
	}
	job, archived, readErr := jobs.ReadRetained(id)
	outcome := "not_landed"
	switch {
	case readErr != nil:
		outcome, unresolved = "reload_failed", true
	case archived:
		outcome, unresolved = "archived_meanwhile", true
	default:
		var compact bytes.Buffer
		if json.Compact(&compact, job.Body) == nil && bytes.Equal(compact.Bytes(), body) {
			outcome, landed = "landed", true
		} else if prior != nil {
			if old, marshalErr := json.Marshal(prior); marshalErr == nil && !bytes.Equal(compact.Bytes(), old) {
				var onDisk runDoc
				if json.Unmarshal(job.Body, &onDisk) == nil && onDisk.RunID == r.RunID {
					outcome, adopted = "adopted_file", &onDisk
				}
			}
		}
	}
	detail := ""
	if readErr != nil {
		detail = readErr.Error()
	}
	*notices = append(*notices, func() {
		log := s.log.Info
		if unresolved || adopted != nil {
			log = s.log.Warn
		}
		log("dag run write unconfirmed resolved by reload", "module", "dag", "run_id", id, "outcome", outcome, "write_error", cause,
			"reload_error", detail, "effect", "the run carries on from what is on disk; no other run, list or new run was blocked")
	})
	return unresolved, landed, adopted
}
