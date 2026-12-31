package jobfiles

import (
	"context"
	"fmt"
)

// PrepareRecovery is an offline upgrade, not a startup fallback. The old
// active set omitted terminal obligations. Only the kind owners can identify
// them. Do not rewrite the source records or publish a partial result.
func (s *Store) PrepareRecovery(ctx context.Context, classify func(RetainedEntry) (bool, error), finish func() error) (int, int, error) {
	if !s.preparing {
		return 0, 0, fmt.Errorf("job recovery preparation requires the offline store")
	}
	doc := activeSetDoc{Version: activeSetVersion, Members: make(map[string]recoveryMember)}
	inspected := 0
	_, counts, err := s.ScanRetainedKind(ctx, "", func(e RetainedEntry) error {
		if e.Problem != "" {
			return RetainedProblemError(e)
		}
		inspected++
		job := e.Job
		pending, err := classify(e)
		if err != nil {
			return fmt.Errorf("classify %s/%s: %w", job.Kind, e.ID, err)
		}
		if !pending && (e.Archived || !keptInSet(job)) {
			return nil
		}
		member := recoveryMember{Kind: job.Kind}
		if pending && !keptInSet(job) {
			member.LegacyAt = &job.UpdatedAt
		}
		doc.Members[e.ID] = member
		return nil
	})
	if err != nil {
		return inspected, 0, err
	}
	if counts.Gone != 0 || counts.Moved != 0 || counts.StampMoved {
		return inspected, 0, fmt.Errorf("jobs changed during offline preparation")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.aset.jobs != nil || len(s.writesInFlight) != 0 {
		return inspected, 0, fmt.Errorf("prepare job recovery before opening the active set or writing jobs")
	}
	if err := ctx.Err(); err != nil {
		return inspected, 0, err
	}
	if err := finish(); err != nil {
		return inspected, 0, err
	}
	if err := s.files.WriteJSON(activeSetFile, doc); err != nil {
		return inspected, 0, err
	}
	return inspected, len(doc.Members), s.files.Remove(legacyMarker)
}

// StartRecovery validates the profile before any runtime owner can write.
func (s *Store) StartRecovery(classify func(Job) (bool, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureActiveSetLocked(); err != nil {
		return err
	}
	s.aset.restore = classify
	return nil
}

func (s *Store) reserveRestoreLocked(job Job) error {
	if err := s.ensureActiveSetLocked(); err != nil {
		return err
	}
	member := recoveryMember{Kind: job.Kind}
	if s.aset.restore != nil {
		pending, err := s.aset.restore(job)
		if err != nil {
			return fmt.Errorf("classify restored job %s: %w", job.ID, err)
		}
		if pending && !keptInSet(job) {
			member.LegacyAt = &job.UpdatedAt
		}
	}
	if keptInSet(job) || member.LegacyAt != nil {
		return s.reserveMemberLocked(job.ID, member)
	}
	return nil
}
