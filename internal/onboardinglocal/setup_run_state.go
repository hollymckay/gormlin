package onboardinglocal

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// daemonWaitWarnAfter is the failed poll of a daemon that does not answer
// that writes the one WARN while the wait goes on. The first poll is
// immediate; each later one starts a second after the one before it began,
// or as soon as that one ended when its read took longer (a loopback read may
// take up to readhttp's 15 s budget, an external one 5 s; tagsAt), so the 30th
// failed poll starts 29 s or more after the first.
const daemonWaitWarnAfter = 30

// daemonAnswerLimit ends the wait for a server Gormlin started that runs but never
// answers. The first start took 30 s on GitHub's Mac. This bounds a program, not a person.
const daemonAnswerLimit = 5 * time.Minute

// probeTags reads the server's model list as one try of the running setup
// (diag.WithRetry): setup reads it again (the next poll or inspection) or
// gives up, and a give-up names this read's failure (probeFailed). So a
// refused connection while the server starts is no ERROR of its own; its unit
// ends INFO with its cause, written at every level.
func (m *Manager) probeTags(ctx context.Context, endpoint string) ([]seam.LocalModel, error) {
	tryCtx, try := diag.WithRetry(ctx)
	models, err := m.tagsAt(tryCtx, endpoint)
	try.Done()
	if err != nil {
		return nil, &probeError{err: err, failure: diag.Failure("failure", try, err)}
	}
	return models, nil
}

// probeError is a failed probeTags read: the read's error, and its failure
// for the line that gives up on it (its error and the last unit that failed
// under it, such as a refused connection at the endpoint).
type probeError struct {
	err     error
	failure slog.Attr
}

func (e *probeError) Error() string { return e.err.Error() }
func (e *probeError) Unwrap() error { return e.err }

// probeFailure is a failed probeTags read's failure, or the empty attribute.
func probeFailure(err error) slog.Attr {
	var probe *probeError
	if errors.As(err, &probe) {
		return probe.failure
	}
	return slog.Attr{}
}

// probeFailed is what a give-up after a failed probeTags read adds to its
// WARN (fail): that read's failure. Nothing for any other error or none.
func probeFailed(err error) []any {
	if failure := probeFailure(err); failure.Key != "" {
		return []any{failure}
	}
	return nil
}

// waitForDaemon polls the daemon until it answers, the managed process ends
// or the operation stops. Each poll is a try (probeTags): a refused
// connection while the daemon starts is INFO, not ERROR. Every failed poll
// that is polled again is one INFO line with will_retry and its failure,
// written at every level: its own error (such as a reply that does not decode
// after HTTP 200) and the last unit that failed under it. The wait writes at
// most two WARNs, each naming the first poll's failure and the last one's,
// both at every level: the start-failing line ("not answering"), besides the
// daemonWaitWarnAfter-th poll's own line, while the wait goes on; and the one
// give-up line when the managed process ends (daemon_start_failed, the only
// line for that poll, which is not polled again). A daemon that ends after
// the start-failing line gets both, the intended two; never two give-up
// lines, since the give-up ends the wait. The line when the daemon answers
// after failed polls names them too.
func (m *Manager) waitForDaemon(op *operation, managedServe bool) bool {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var first, last slog.Attr
	failed := 0
	started := time.Now()
	for {
		if op.ctx.Err() != nil {
			m.interrupted(op)
			return false
		}
		revision, endpoint, model, err := m.embeddingConfig(op.ctx)
		if err != nil {
			if op.ctx.Err() != nil {
				m.interrupted(op)
			} else {
				m.fail(op, typedCause(err, "config_unavailable"))
			}
			return false
		}
		if !setupConsentMatches(op.consent, revision, endpoint, model) {
			m.fail(op, "setup_changed")
			return false
		}
		m.updateTarget(op, revision, endpoint, model)
		_, err = m.probeTags(op.ctx, endpoint)
		if err == nil {
			if failed > 0 {
				diag.LogDurable(m.log, "onboarding local daemon answered", "operation_id", op.id, "receipt", true,
					"failed_polls", failed, first, last)
			}
			return true
		}
		failed++
		failure := probeFailure(err)
		last = failure
		last.Key = "last_failure"
		if failed == 1 {
			first = failure
			first.Key = "first_failure"
		}
		if managedServe {
			m.mu.Lock()
			processEnded := op.process == nil
			m.mu.Unlock()
			if !processEnded && time.Since(started) > daemonAnswerLimit {
				m.fail(op, "daemon_not_answering", "failed_polls", failed, first, last)
				return false
			}
			if processEnded {
				// The give-up line, after the start-failing one if that was
				// written: the intended two.
				m.fail(op, "daemon_start_failed", "failed_polls", failed, first, last)
				return false
			}
		}
		diag.LogRetried(m.log, "onboarding local daemon poll failed", "operation_id", op.id, "failed_polls", failed, failure)
		if failed == daemonWaitWarnAfter {
			// The start-failing line, written at every level like the polls
			// it sums up.
			diag.LogRetryWarn(m.log, "onboarding local daemon not answering", "operation_id", op.id, "failed_polls", failed,
				first, last, diag.KeyWillRetry, true, "effect", "setup waits for the Ollama server; it is polled again about a second after each failed read until it answers or setup stops")
		}
		select {
		case <-op.ctx.Done():
			m.interrupted(op)
			return false
		case <-ticker.C:
		}
	}
}

// setupPageReads are the setup page's reads of a running setup's endpoint
// still in flight, each one more try of that setup (setupSnapshot).
type setupPageReads map[*diag.RetryScope]struct{}

// lastRead marks op past its last read of the server (endReadsLocked).
func (m *Manager) lastRead(op *operation) {
	m.mu.Lock()
	m.endReadsLocked(op)
	m.mu.Unlock()
}

// endReadsLocked marks op past its last read of the server: setup ended or
// will not read it again. From here on the setup page's read of that
// endpoint is its own one read, not a try of this setup (setupSnapshot), and
// logs its failure as before; so does a page read still in flight, whose try
// ends here, since a unit's level is decided when it ends. The caller holds
// m.mu.
func (m *Manager) endReadsLocked(op *operation) {
	op.readsDone = true
	for try := range op.pageReads {
		try.Done()
	}
	op.pageReads = nil
}

func (m *Manager) setStage(op *operation, stage string, revision uint64, endpoint, model string) {
	m.mu.Lock()
	op.stage, op.revision, op.endpoint, op.model, op.pullModel = stage, revision, endpoint, model, model
	op.view.Stage, op.view.ConfigRevision, op.view.Endpoint, op.view.Model, op.view.ObservedAt = stage, revision, endpoint, model, now()
	m.bumpSetupProjection()
	m.mu.Unlock()
	m.changedOperation(op)
	_ = m.persistSetup(op)
}

func (m *Manager) updateTarget(op *operation, revision uint64, endpoint, model string) {
	m.mu.Lock()
	op.revision, op.endpoint, op.model, op.pullModel = revision, endpoint, model, model
	op.view.ConfigRevision, op.view.Endpoint, op.view.Model, op.view.ObservedAt = revision, endpoint, model, now()
	m.bumpSetupProjection()
	m.mu.Unlock()
	m.changedOperation(op)
	_ = m.persistSetup(op)
}

func (m *Manager) finishSetup(op *operation, status, cause, digest string) {
	m.mu.Lock()
	if op.cancelRequested || op.ctx.Err() != nil {
		status, cause, digest = "cancelled", "cancel_requested", ""
		if m.ctx.Err() != nil {
			cause = "host_shutdown"
		}
	}
	if op.view.Cause == "process_cleanup_unconfirmed" || op.setupPersistError {
		if status == "failed" {
			op.cleanupPreviousCause = cause
		}
		cause = op.view.Cause
	}
	op.view.Status, op.view.Cause, op.view.Digest, op.view.ObservedAt = seam.LocalModelOperationStatus(status), cause, digest, now()
	m.bumpSetupProjection()
	m.mu.Unlock()
	m.changedOperation(op)
	_ = m.persistSetup(op)
	m.log.Info("Ollama embedding setup completed", "operation_id", op.id, "status", status, "cause", cause, "config_revision", op.revision)
}
