package goals

import (
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// goalCache holds only unfinished goals. Terminal jobs leave it on save.
type goalCache struct {
	mu      sync.Mutex
	jobs    map[string]jobfiles.Job // nil until built, and after a change this store did not make
	gen     uint64                  // bumped by every put and drop, so a build that raced one is retried
	build   sync.Mutex              // one build at a time
	writing sync.Map                // IDs being saved by this store, under their respective goal locks
}

func (c *goalCache) put(job jobfiles.Job) {
	c.mu.Lock()
	if c.jobs != nil {
		if job.State == jobfiles.StateDone || job.State == jobfiles.StateCancelled {
			delete(c.jobs, job.ID)
		} else {
			c.jobs[job.ID] = job
		}
	}
	c.gen++
	c.mu.Unlock()
}

// goalJobs returns every unfinished goal file envelope with its body, from memory once built.
func (s *Store) goalJobs() ([]jobfiles.Job, error) {
	c := &s.cache
	for attempt := 0; ; attempt++ {
		c.mu.Lock()
		if c.jobs != nil {
			out := make([]jobfiles.Job, 0, len(c.jobs))
			for _, job := range c.jobs {
				out = append(out, job)
			}
			c.mu.Unlock()
			return out, nil
		}
		gen := c.gen
		c.mu.Unlock()
		c.build.Lock()
		jobs, err := s.jobs()
		if err != nil {
			c.build.Unlock()
			return nil, err
		}
		started := time.Now()
		list, err := jobs.ListUnfinished(KindGoal)
		if err != nil {
			c.build.Unlock()
			return nil, err
		}
		c.mu.Lock()
		if c.gen == gen || attempt >= 2 {
			if c.gen == gen {
				c.jobs = make(map[string]jobfiles.Job, len(list))
				bytes := 0
				for _, job := range list {
					c.jobs[job.ID] = job
					bytes += len(job.Body)
				}
				s.logEvent("goal cache built", "goals", len(list), "bytes", bytes, "elapsed_ms", time.Since(started).Milliseconds())
			}
			c.mu.Unlock()
			c.build.Unlock()
			return list, nil
		}
		c.mu.Unlock()
		c.build.Unlock()
	}
}

// observeGoalChanges drops the cache when a goal job changes behind this store's back.
func (s *Store) observeGoalChanges() {
	if s.homes == nil || s.homes.Jobs == nil {
		return
	}
	s.homes.Jobs.ObserveJobChanges(func(kind, id string) {
		if kind != "" && kind != KindGoal {
			return
		}
		if _, own := s.cache.writing.Load(id); own {
			return
		}
		s.cache.mu.Lock()
		s.cache.jobs = nil
		s.cache.gen++
		s.cache.mu.Unlock()
		s.hist.mu.Lock()
		if id == "" {
			clear(s.hist.byGoal)
		} else {
			delete(s.hist.byGoal, id)
		}
		s.hist.mu.Unlock()
		a := &s.attr
		a.mu.Lock()
		defer a.mu.Unlock()
		a.built = false
		a.dirty = true
		for key, r := range a.loading {
			if id == "" || string(key) == id {
				r.stale = true
			}
		}
		a.dropChanged(seam.OpaqueID(id), a.pending[seam.OpaqueID(id)])
	})
}
