package conversation

import (
	"context"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// This is progress of one result in its existing child assignment, not a
// restartable work queue. Only prepared (no runnable effect) can be resumed.
type childPublicationProgress struct {
	Publication seam.ChildResultPublication `json:"publication"`
	Command     seam.WakeCreateCommand      `json:"command"`
	Phase       string                      `json:"phase"`
	Decision    childWakeDecision           `json:"decision"`
	Folded      []seam.OpaqueID             `json:"folded,omitempty"`
	HookPending bool                        `json:"hook_pending,omitempty"`
}

func (s *Store) saveChildPublicationProgress(ctx context.Context, st *childState, origin seam.OpaqueID, p childPublicationProgress) error {
	if err := s.updateChildJobBodyCheckedContext(ctx, origin, func(rec *childOriginRecord) error {
		found := false
		for i := range rec.Results {
			if rec.Results[i].ResultID == p.Publication.ResultID {
				found = true
				break
			}
		}
		if !found {
			return admissionConflict("child_publication_result_missing", "There is no captured child result with this id for this child.")
		}
		for i := range rec.PublicationProgress {
			if rec.PublicationProgress[i].Publication.ResultID == p.Publication.ResultID {
				if p.Command.CommandID == "" {
					p.Command = rec.PublicationProgress[i].Command
				}
				rec.PublicationProgress[i] = p
				return nil
			}
		}
		rec.PublicationProgress = append(rec.PublicationProgress, p)
		return nil
	}); err != nil {
		return err
	}
	st.mu.Lock()
	st.progress[p.Publication.ResultID] = p.header()
	st.mu.Unlock()
	return nil
}

// finishChildPublicationProgress retries local persistence only. Once the
// inbox was exposed, neither a disk error nor hook failure undoes that effect.
func (s *Store) finishChildPublicationProgress(ctx context.Context, st *childState, p childPublicationProgress) error {
	if p.Phase == "settled" {
		return nil
	}
	origin, ok := childPublicationOrigin(p)
	if !ok {
		return admissionProtocol("child_publication_origin", "The retained publication records no parent work origin, so there is no child assignment to save its progress to.")
	}
	p.Phase = "queued"
	if err := s.recordChildPublicationDurable(ctx, origin, p.Publication); err != nil {
		return err
	}
	return s.saveChildPublicationProgress(ctx, st, origin, p)
}

func (s *Store) publishChildWake(ctx context.Context, producer *WorkProducer, st *childState, cmd seam.ChildResultPublishCommand, obs seam.ChildResultObservation, wakeCmd seam.WakeCreateCommand, decision childWakeDecision, folded []seam.OpaqueID, hookRequired bool) (seam.ChildResultPublication, error) {
	st.mu.Lock()
	p, exists := st.progress[obs.ResultID]
	st.mu.Unlock()
	if !exists {
		destination, moved, _, err := childResultDestination(ctx, wakeCmd.Source)
		if err != nil {
			return seam.ChildResultPublication{}, err
		}
		wakeCmd.Destination = destination
		canonical, err := canonicalizeWakeCommand(wakeCmd)
		if err != nil {
			return seam.ChildResultPublication{}, err
		}
		wake, err := s.prepareWakeWithSource(ctx, producer, canonical, moved, seam.WakeAdmission{})
		if err != nil {
			return seam.ChildResultPublication{}, err
		}
		p = childPublicationProgress{Phase: "prepared", Command: canonical, Decision: decision, Folded: folded, HookPending: hookRequired, Publication: seam.ChildResultPublication{
			SchemaVersion: seam.ChildResultPublicationSchema, CommandID: cmd.CommandID, ReceiptID: seam.NewOpaqueID(),
			ResultID: obs.ResultID, ResultReceiptID: obs.ReceiptID, Wake: wake, CreatedAt: time.Now().UTC()}}
		// Retain even a failed local write in memory; no wake has been admitted and
		// retries use these exact identities instead of minting another publication.
		st.mu.Lock()
		st.progress[obs.ResultID] = p
		st.mu.Unlock()
	}
	if p.Command.CommandID == "" {
		rec, err := s.readChildRecord(obs.ChildWorkOriginID)
		if err != nil {
			return p.Publication, err
		}
		for _, saved := range rec.PublicationProgress {
			if saved.Publication.ResultID == obs.ResultID {
				p.Command = saved.Command
				break
			}
		}
	}
	if p.Phase == "activating" {
		f := s.flight()
		f.mu.Lock()
		_, active := f.wakes[p.Publication.Wake.WorkOriginID]
		f.mu.Unlock()
		if active {
			st.mu.Lock()
			st.published[obs.ResultID] = p.Publication
			st.mu.Unlock()
			return p.Publication, s.finishChildPublicationProgress(ctx, st, p)
		}
	}
	// Recreate only process-local frames with the retained operation, before
	// the activation intent and before the inbox becomes executable.
	wake, err := s.prepareWakeWithSource(ctx, producer, p.Command, p.Command.Source.ConversationID != p.Command.Destination.ConversationID, p.Publication.Wake)
	if err != nil {
		return p.Publication, err
	}
	p.Publication.Wake = wake
	frame, err := s.appendChildResultFrame(ctx, producer, p.Publication)
	if err != nil {
		return p.Publication, err
	}
	p.Publication.ResultFrame = frame.FrameCoordinate
	p.Phase = "prepared"
	if err := s.saveChildPublicationProgress(ctx, st, obs.ChildWorkOriginID, p); err != nil {
		return p.Publication, err
	}
	p.Phase = "activating"
	if err := s.saveChildPublicationProgress(ctx, st, obs.ChildWorkOriginID, p); err != nil {
		return p.Publication, err
	}
	if err := s.activatePreparedWake(ctx, producer, p.Command, p.Publication.Wake); err != nil {
		// The common inbox queue record is written before the row becomes live.
		// An activation intent by itself carries no inbox replay authority.
		return p.Publication, err
	}
	st.mu.Lock()
	st.published[obs.ResultID] = p.Publication
	st.mu.Unlock()
	if err := s.finishChildPublicationProgress(ctx, st, p); err != nil {
		return p.Publication, fmt.Errorf("parent wake admitted; local publication settlement incomplete: %w", err)
	}
	return p.Publication, nil
}

func (s *Store) setChildPublicationPhase(ctx context.Context, st *childState, result seam.OpaqueID, phase string) error {
	st.mu.Lock()
	p, found := st.progress[result]
	st.mu.Unlock()
	if !found || p.Phase == phase {
		return nil
	}
	origin, ok := childPublicationOrigin(p)
	if !ok {
		return admissionProtocol("child_publication_origin", "The retained publication records no parent work origin, so there is no child assignment to save its progress to.")
	}
	p.Phase = phase
	if phase == "settled" || phase == "review" {
		p.HookPending = false
	}
	return s.saveChildPublicationProgress(ctx, st, origin, p)
}

// childPublicationSettled reports a result whose delivery to its parent this
// process does not owe: its publication settled; a publication receipt an
// earlier version wrote without progress, read as the delivery it records; or
// a result of an earlier process, which stays available on its child and is
// never sent at or after a start (child_start_settle.go). The caller holds st.mu.
func childPublicationSettled(st *childState, result seam.OpaqueID) bool {
	p, progressing := st.progress[result]
	if progressing && (p.Phase == "settled" || p.Phase == "review") {
		return true
	}
	if _, earlier := st.earlier[result]; earlier {
		return true
	}
	_, published := st.published[result]
	return published && !progressing
}

func (d childWakeDecision) disposition() seam.ChildResultDisposition {
	return seam.ChildResultDisposition{Reason: d.Reason, Quiet: !d.Wake, Outstanding: d.Outstanding.total(), Children: d.Outstanding.Children + d.Outstanding.QuietChildren, Jobs: d.Outstanding.Jobs}
}

// childPublicationOrigin is the key of the child assignment this publication
// belongs to: the jobs/<origin>.json its progress is written to. The
// publication's wake and the command it was prepared from each recorded it
// from the observation, so either copy routes the write.
func childPublicationOrigin(p childPublicationProgress) (seam.OpaqueID, bool) {
	if o := p.Publication.Wake.ParentWorkOriginID; o != nil && *o != "" {
		return *o, true
	}
	if o := p.Command.ParentWorkOriginID; o != nil && *o != "" {
		return *o, true
	}
	return "", false
}
