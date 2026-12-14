package jobs

import (
	"context"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// PendingResultsForConversation checks durable active and archived jobs, not
// the bounded delivery queue. Transcript evidence is the delivery authority.
func (s *Store) PendingResultsForConversation(ctx context.Context, parent seam.OpaqueID) ([]string, error) {
	s.observerMu.RLock()
	committed := s.committed
	s.observerMu.RUnlock()
	retained, err := s.jobs.ListRetainedStrict(Kind)
	if err != nil {
		return nil, err
	}
	if committed == nil {
		return nil, fmt.Errorf("job result transcript observer is unavailable")
	}
	var pending []string
	for _, file := range retained {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if file.Kind != Kind {
			continue
		}
		b, err := decodeBody(file, seam.JobTarget{})
		if err != nil {
			return nil, fmt.Errorf("read retained command job %s: %w", file.ID, err)
		}
		w := b.Waiter
		if b.Record.State != seam.JobTerminal || w == nil || w.State != seam.JobWaiterTerminal || w.TransferCommandID == "" || w.Parent.Conversation.ConversationID != parent {
			continue
		}
		// Enrollment queues a wake; only the transcript proves the parent
		// consumed the result. It can race the archive's inbox snapshot.
		done, err := committed(ctx, parent, JobResultSourceRef(b.Record.JobID), resultCommittedSince(b))
		if err != nil {
			return nil, fmt.Errorf("check delivery of job %s: %w", b.Record.JobID, err)
		}
		if !done {
			pending = append(pending, string(b.Record.JobID))
		}
	}
	return pending, nil
}
