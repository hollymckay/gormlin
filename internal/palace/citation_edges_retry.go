package palace

// citation_edges_retry.go - the follow-up for citation crosslinks a memory
// write could not land: the pending set (saved in the catalog file with the
// crosslink rows, so a restart resumes it) and the retry loop that drains it.
//
// Logging follows gormlin:284: a follow-up that lands on a retry is an INFO
// receipt, never a WARN; one WARN per outage once the same cause has failed
// 3 passes in a row or for 30 s, naming the cause and what to do; one INFO
// when that outage recovers.

import (
	"path/filepath"
	"sort"
	"time"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
)

const (
	citationRetryWarnAttempts = 3
	citationRetryWarnAfter    = 30 * time.Second
)

// citationRetryDelay is the wait before retry pass attempt (1-based).
var citationRetryDelay = func(attempt int) time.Duration {
	switch attempt {
	case 1:
		return 2 * time.Second
	case 2:
		return 5 * time.Second
	case 3:
		return 10 * time.Second
	}
	return 30 * time.Second
}

// citationPendingRow is one source whose citation crosslinks have not landed.
type citationPendingRow struct {
	Source MemoryRef
	Cause  string
	Since  time.Time
}

// citationRetryState is guarded by Store.mu.
type citationRetryState struct {
	pending  map[MemoryRef]citationPendingRow
	running  bool
	attempts int // consecutive passes that ended pending with cause
	cause    string
	since    time.Time
	warned   bool
	told     string // the sentence on the page for this outage, withdrawn when it ends
	// settledAt and sweepFrom are the citation clean point and an owed sweep
	// (citation_edges_sweep.go).
	settledAt time.Time
	sweepFrom time.Time
}

func (c *citationRetryState) adopt(rows []citationPendingRow) {
	for _, row := range rows {
		if row.Source.Database != "" && row.Source.ID > 0 {
			c.set(row.Source, row.Cause, row.Since)
		}
	}
}

// rows is the durable form, sorted so the catalog bytes are deterministic.
func (c *citationRetryState) rows() []citationPendingRow {
	if len(c.pending) == 0 {
		return nil
	}
	out := make([]citationPendingRow, 0, len(c.pending))
	for _, row := range c.pending {
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Source.Database != out[j].Source.Database {
			return out[i].Source.Database < out[j].Source.Database
		}
		return out[i].Source.ID < out[j].Source.ID
	})
	return out
}

// set records cause for source, or clears it when cause is empty, and reports
// whether the pending set changed. An existing row keeps its first Since.
func (c *citationRetryState) set(source MemoryRef, cause string, now time.Time) bool {
	current, ok := c.pending[source]
	if cause == "" {
		if ok {
			delete(c.pending, source)
		}
		return ok
	}
	if ok && current.Cause == cause {
		return false
	}
	if c.pending == nil {
		c.pending = map[MemoryRef]citationPendingRow{}
	}
	since := now
	if ok {
		since = current.Since
	}
	c.pending[source] = citationPendingRow{Source: source, Cause: cause, Since: since}
	return true
}

// kickCitationRetryLocked starts the retry loop when something is pending.
// The loop gets the delay schedule here, on the kicking goroutine, and stops
// when the store closes (s.citeStop), so no loop outlives its store.
func (s *Store) kickCitationRetryLocked() {
	if (len(s.cite.pending) == 0 && s.cite.sweepFrom.IsZero()) || s.cite.running {
		return
	}
	s.cite.running = true
	go s.citationRetryLoop(citationRetryDelay, s.citeStop)
}

func (s *Store) citationRetryLoop(delay func(int) time.Duration, stop <-chan struct{}) {
	for attempt := 1; ; attempt++ {
		timer := time.NewTimer(delay(attempt))
		closed := false
		select {
		case <-timer.C:
		case <-stop:
			timer.Stop()
			closed = true
		}
		s.similarityMu.Lock()
		closed = closed || s.similarityClosed
		s.similarityMu.Unlock()
		if !closed {
			s.preloadCitationSweep(stop) // file reads stay off the Store lock
		}
		s.mu.Lock()
		if closed {
			// Pending rows are in the catalog file; the next Open resumes them.
			if left := len(s.cite.pending); left > 0 && s.log != nil {
				s.log.Info("palace citation edges retry stopped: store closed", "module", string(seam.ModulePalaceCitations),
					"operation", "citation_edges_retry", "cause", "store_closed", "pending_sources", left)
			}
			s.cite.running = false
			s.mu.Unlock()
			return
		}
		if s.retryPendingCitationsLocked() == 0 {
			s.cite.running = false
			s.mu.Unlock()
			return
		}
		s.mu.Unlock()
	}
}

// retryPendingCitationsLocked makes one pass over the pending sources from
// their current stored text, after any owed sweep, and returns how many are
// still pending (an owed sweep counts as one).
func (s *Store) retryPendingCitationsLocked() int {
	if len(s.cite.pending) == 0 && s.cite.sweepFrom.IsZero() {
		return 0
	}
	firstCause, firstDetail := s.sweepCitationsSinceLocked("retry")
	rows := s.cite.rows()
	now := time.Now().UTC()
	writer := seam.WriterStamp{Kind: seam.WriterKindHostAPI, OperationID: "palace.citation_edges_retry"}
	vocabulary := s.citationVocabularyLocked()
	load := s.citationLoaderLocked("", nil)
	for _, row := range rows {
		engine, err := load(row.Source.Database)
		var plan citationSourcePlan
		var added, removed int
		cause, detail := "source_database_unavailable", ""
		if err == nil {
			plan = planCitationSource(row.Source, engine.Memories[row.Source.ID], vocabulary, engine, load)
			added, removed, cause, detail = s.writeCrossCitationsLocked(plan, &writer, now)
		} else {
			plan.source, detail = row.Source, err.Error()
			s.cite.set(row.Source, cause, now)
		}
		if cause == "" {
			out := citationOutcome(plan, added, removed, "")
			s.citationEdgeDiagnostic("citation_edges_retry", "", "retry", plan, out, "", "pending_since", row.Since.Format(time.RFC3339Nano))
		} else if firstCause == "" {
			firstCause, firstDetail = cause, detail
		}
	}
	left := len(s.cite.pending)
	if !s.cite.sweepFrom.IsZero() {
		left++
	}
	s.citationRetryOutcomeLocked(left, firstCause, firstDetail, now)
	return left
}

// citationRetryOutcomeLocked applies the one-WARN-per-outage rule.
func (s *Store) citationRetryOutcomeLocked(left int, cause, detail string, now time.Time) {
	c := &s.cite
	if left == 0 {
		diag.Withdraw(s.log, c.told)
		if c.warned && s.log != nil {
			s.log.Info("palace citation edges recovered", "module", string(seam.ModulePalaceCitations), "operation", "citation_edges_retry",
				"receipt", true, "cause", c.cause, "attempts", c.attempts, "outage_ms", now.Sub(c.since).Milliseconds())
		}
		*c = citationRetryState{pending: c.pending, running: c.running, settledAt: c.settledAt}
		return
	}
	if cause != c.cause || c.since.IsZero() {
		c.cause, c.attempts, c.warned, c.since = cause, 0, false, s.oldestCitationPending(now)
	}
	c.attempts++
	if s.log == nil {
		return
	}
	args := []any{"module", string(seam.ModulePalaceCitations), "operation", "citation_edges_retry", "cause", cause, "error", detail,
		"attempts", c.attempts, "pending_sources", left, "pending_ms", now.Sub(c.since).Milliseconds()}
	if !c.warned && (c.attempts >= citationRetryWarnAttempts || now.Sub(c.since) >= citationRetryWarnAfter) {
		c.warned = true
		sentence := s.citationFileSentence()
		diag.Withdraw(nil, c.told) // an outage that moved to another file
		c.told = sentence
		s.log.Warn("palace citation edges still pending; retrying until they land", append(args,
			diag.PersonCan, sentence)...)
		return
	}
	s.log.Debug("palace citation edges retry pass left sources pending", args...)
}

// citationFileSentence names the Memory Bank file the oldest pending source is
// in, which is the one the person has to make readable.
func (s *Store) citationFileSentence() string {
	var oldest *citationPendingRow
	for _, row := range s.cite.pending {
		if oldest == nil || row.Since.Before(oldest.Since) {
			row := row
			oldest = &row
		}
	}
	file := "Memory Bank file"
	if oldest != nil {
		file = "Memory Bank file " + filepath.Join(s.dir, oldest.Source.Database+".gob")
	}
	return "Make the " + file + " readable again: restore it or close whatever holds it open. Links between memories wait until then."
}

func (s *Store) oldestCitationPending(now time.Time) time.Time {
	oldest := now
	for _, row := range s.cite.pending {
		if !row.Since.IsZero() && row.Since.Before(oldest) {
			oldest = row.Since
		}
	}
	return oldest
}
