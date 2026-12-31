package jobfiles

import (
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/jeffpierce/gormlin/internal/filestore"
)

const (
	activeSetFile = "jobs-index/active.json"
	// Version 3 could be published after a failed flat-layout move. Only
	// a fresh home or a complete offline preparation can establish version 4.
	activeSetVersion = 4
	legacyMarker     = "jobs-index/active.pending"
)

type recoveryMember struct {
	Kind string `json:"kind"`
	// An offline upgrade can identify work in a pre-flag envelope without
	// rewriting it. A later envelope carries its own owner's decision.
	LegacyAt *time.Time `json:"legacy_at,omitempty"`
}

type activeSetDoc struct {
	Version int                       `json:"version"`
	Members map[string]recoveryMember `json:"members"`
}

func (s *Store) saveMembersLocked() error {
	err := s.files.WriteJSON(activeSetFile, activeSetDoc{Version: activeSetVersion, Members: s.aset.members})
	s.aset.dirty = err != nil
	return err
}

func (s *Store) ensureActiveSetLocked() error {
	a := &s.aset
	if a.jobs == nil {
		if err := s.loadRecoveryLocked(); err != nil {
			return fmt.Errorf("jobs: recovery index: %w; close Gormlin and run gormlin --prepare-job-recovery for this profile", err)
		}
	}
	for id := range a.uncertain {
		job, err := s.memberHeader(id, a.members[id])
		if err != nil {
			return err
		}
		if job.ID == "" {
			s.asetRemoveLocked(id)
		} else {
			s.asetPutLocked(job)
		}
	}
	return nil
}

// readLayout never lists jobs/ or jobs/archive/: either could itself be a
// large legacy inventory. Even an absent jobs/ is not proof of a fresh home
// while an interrupted folder rename may have parked it beside the root.
func (s *Store) readLayout() error {
	if err := s.requireAbsent(legacyMarker, layoutPlanFile, activeBulk, archiveBulk); err != nil {
		return err
	}
	var doc activeSetDoc
	if err := s.files.ReadJSON(activeSetFile, &doc); IsMissing(err) {
		if err := s.requireAbsent(activeSetFile, Folder); err != nil {
			return fmt.Errorf("missing %s: %w", activeSetFile, err)
		}
	} else if err != nil {
		return err
	} else if doc.Version != activeSetVersion || doc.Members == nil {
		return fmt.Errorf("%s version %d, need version %d with members", activeSetFile, doc.Version, activeSetVersion)
	} else {
		s.aset.initial = &doc
	}
	return s.readArchiveMonthsAtOpen()
}

func (s *Store) loadRecoveryLocked() error {
	started := time.Now()
	if s.preparing {
		return fmt.Errorf("cannot start recovery during offline preparation")
	}
	if err := s.requireAbsent(legacyMarker, layoutPlanFile, activeBulk, archiveBulk); err != nil {
		return err
	}
	doc := s.aset.initial
	fresh := doc == nil
	if fresh {
		// Publish both indexes before the first job can be committed. Open
		// alone (including an independent reader) never initializes a profile.
		s.months.mu.Lock()
		err := s.files.WriteJSON(archiveCalendar, s.months.folders)
		s.months.mu.Unlock()
		if err != nil {
			return err
		}
		doc = &activeSetDoc{Version: activeSetVersion, Members: make(map[string]recoveryMember)}
	}
	candidates := len(doc.Members)
	jobs := make(map[string]Job, candidates)
	for id, m := range doc.Members {
		job, err := s.memberHeader(id, m)
		if err != nil {
			return err
		}
		if job.ID == "" {
			continue
		}
		jobs[id] = job
	}
	if fresh || len(jobs) != candidates {
		members := make(map[string]recoveryMember, len(jobs))
		for id := range jobs {
			members[id] = doc.Members[id]
		}
		doc = &activeSetDoc{Version: activeSetVersion, Members: members}
		if err := s.files.WriteJSON(activeSetFile, doc); err != nil {
			return err
		}
	}
	s.aset.jobs, s.aset.members, s.aset.initial = jobs, doc.Members, nil
	s.logAsync(slog.LevelInfo, "jobs recovery index loaded", "module", "jobs", "receipt", true, "candidates", candidates, "jobs", len(jobs), "elapsed_ms", time.Since(started).Milliseconds())
	return nil
}

// A membership reservation can precede creation, outlast removal, or name
// an envelope that has already reached its final state. Only the file decides.
func (s *Store) memberHeader(id string, m recoveryMember) (Job, error) {
	job, err := s.activeHeader(m.Kind, id)
	// A held command can still owe a parent check in the archive. Its owner
	// checks actual placement before acting and never requeues an archived wake.
	if IsMissing(err) && m.Kind == "command" {
		home, findErr := s.uniqueInKind(id, ".json", m.Kind)
		if findErr != nil {
			return Job{}, findErr
		}
		if homeArchived(home) {
			job, err = s.headerIn(home, m.Kind, id)
		}
	}
	if IsMissing(err) {
		return Job{}, nil
	}
	if err != nil {
		return Job{}, fmt.Errorf("read recovery candidate %s: %w", id, err)
	}
	if m.LegacyAt != nil && job.UpdatedAt.Equal(*m.LegacyAt) {
		job.RecoveryPending = true
	}
	if !keptInSet(job) {
		return Job{}, nil
	}
	return job, nil
}

func (s *Store) activeHeader(kind, id string) (Job, error) {
	if err := checkKind(kind); err != nil {
		return Job{}, err
	}
	if _, err := path(id); err != nil {
		return Job{}, err
	}
	return s.headerIn(KindFolder(kind), kind, id)
}
func (s *Store) headerIn(home, kind, id string) (Job, error) {
	abs, err := s.files.Path(home + "/" + id + ".json")
	if err != nil {
		return Job{}, err
	}
	file, err := openExactEnvelope(abs)
	if err != nil {
		return Job{}, err
	}
	defer file.Close()
	job, err := readEnvelopeHeader(io.LimitReader(file, filestore.ReadLimit()))
	if err != nil {
		return Job{}, err
	}
	if job.ID != id || job.Kind != kind || job.State == "" {
		return Job{}, fmt.Errorf("invalid job header in %s", abs)
	}
	return job, nil
}
