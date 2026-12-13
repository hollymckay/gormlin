package conversation

import (
	"context"
	"errors"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// errLineageStillWriting says work began writing into the lineage between the
// wait and the lifecycle lease; the caller releases everything and waits again.
var errLineageStillWriting = errors.New("conversation work lineage began writing again")

// lockArchiveLineage takes the lifecycle lease of the conversation's work
// lineage and confirms, under the lease, that nothing is writing into it. Its
// caller holds hub.action and the target choice shard. errLineageStillWriting
// returns the lease released, so the action waits for that work and then
// applies.
func (s *Store) lockArchiveLineage(ctx context.Context, id seam.OpaqueID, lineage []seam.OpaqueID, action string) (func(), error) {
	ids := make([]string, len(lineage))
	for i, owner := range lineage {
		ids[i] = string(owner)
	}
	lease, err := s.homes.ConversationLifecycle().Acquire(ctx, ids...)
	if err != nil {
		return nil, err
	}
	cause, err := s.lineageWriting(ctx, id, lineage)
	if err != nil {
		lease.Release()
		return nil, err
	}
	if cause != "" {
		lease.Release()
		s.log.Info("conversation: "+action+" waits again", "module", "conversation", "conversation_id", id,
			"decision", "wait_then_apply", "cause", cause)
		return nil, errLineageStillWriting
	}
	if err := ctx.Err(); err != nil {
		lease.Release()
		return nil, err
	}
	return lease.Release, nil
}
