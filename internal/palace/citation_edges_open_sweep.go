package palace

// citation_edges_open_sweep.go - Open's sweep of the sources written since the
// catalog's clean point runs after Open returns, and its file reads happen
// outside the Store lock. On f86e3805 Open ran the sweep inline: vgc (5.1 GB
// snapshot, 1.26 GB journal; an index run's vector writes count as written)
// took 61.6 s to load, Open took 63.2 s, and every Palace-backed read at boot
// waited on it (onboarding's model read failed with owner_call_deadline).
//
// Cost: until this sweep ends, a cross-database citation edge that a crash
// lost stays missing - the same state a pending follow-up row is in today.
// Nothing is lost: the clean point advances only when the sweep lands.

import (
	"sort"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// openCitationSweep runs once per Open, on its own goroutine. Open sets
// cite.running before starting it, so no retry loop starts a second,
// concurrent read of the same files; at the end it hands what is left to that
// loop. citeOpenSwept is closed when it ends.
func (s *Store) openCitationSweep(stop <-chan struct{}) {
	defer close(s.citeOpenSwept)
	s.preloadCitationSweep(stop)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cite.running = false
	select {
	case <-stop:
		return // the clean point did not advance; the next Open sweeps again
	default:
	}
	s.sweepCitationsSinceLocked("open")
	s.kickCitationRetryLocked()
}

// preloadCitationSweep reads, with the Store lock free, every database the owed
// sweep will load (the same test sweepCitationsSinceLocked applies), so the
// sweep holds the lock for its plan and catalog write, not for the file reads.
// A read that a concurrent write overtakes is discarded by preloadEngine and
// the sweep's locked load reads the files instead, as before.
func (s *Store) preloadCitationSweep(stop <-chan struct{}) {
	s.mu.RLock()
	from := s.cite.sweepFrom
	names := make([]string, 0, len(s.catalog))
	for name := range s.catalog {
		names = append(names, name)
	}
	s.mu.RUnlock()
	if from.IsZero() {
		return
	}
	sort.Strings(names)
	started, loaded := time.Now(), 0
	for _, name := range names {
		select {
		case <-stop:
			return
		default:
		}
		if s.citationDatabaseTouchedSince(name, from) {
			s.preloadEngine(name)
			loaded++
		}
	}
	if s.log != nil {
		s.log.Info("palace citation edges sweep preloaded", "module", string(seam.ModulePalaceCitations), "operation", "citation_edges_sweep",
			"databases_touched", loaded, "duration_ms", time.Since(started).Milliseconds())
	}
}
