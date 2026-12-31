package conversation

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// ReadSpawnParent names the conversation that spawned the given child
// conversation: the destination its child admission reports to. Both a spawned
// agent and a DAG worker are admitted children, so one record covers every
// parent chain. ok is false when the conversation is not a spawned child (a
// root such as Prime's own conversation). It is a read of the retained child
// admissions already held; it grants nothing.
func (s *Store) ReadSpawnParent(_ context.Context, child seam.OpaqueID) (parent seam.ConversationCoordinate, ok bool, err error) {
	if s == nil || child == "" {
		return seam.ConversationCoordinate{}, false, nil
	}
	admissions, err := s.childChatAdmissions(child)
	if err != nil {
		return parent, false, err
	}
	if len(admissions) > 0 {
		return admissions[0].Destination, true, nil
	}
	return seam.ConversationCoordinate{}, false, nil
}
