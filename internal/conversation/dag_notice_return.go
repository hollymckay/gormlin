package conversation

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// unreadNotice is a run notice whose conversation was archived or deleted, or
// was so already when the inbox came back after a start, before it was read.
type unreadNotice struct {
	item  seam.InboxItem
	cause string
}

// takeUnreadNoticeLocked says whether an item leaving with its conversation is
// a run notice nobody read, and keeps it for returnDAGNotices. One that an
// older build held for review in an archived conversation is such a notice
// too. The caller holds f.mu and drops the item from the inbox.
func (f *flightMemory) takeUnreadNoticeLocked(item seam.InboxItem, cause string) bool {
	if item.DAGHold == nil || (item.State != seam.InboxStatePending && item.Cause != inboxCauseArchived) {
		return false
	}
	if f.unreadNotices == nil {
		f.unreadNotices = map[seam.OpaqueID]unreadNotice{}
	}
	f.unreadNotices[item.ItemID] = unreadNotice{item: item, cause: cause}
	return true
}

// returnDAGNotices moves the agent messages that waited there to the agent's
// new Main, and hands the unread notices back to their runs, which owe them
// to the agent's new Main. The queue log keeps a notice until its run has it:
// one that could not be handed back is tried again whenever the inbox is next
// activated, and after a restart. The caller holds no catalog or inbox lock.
func (s *Store) returnDAGNotices(ctx context.Context) {
	if err := s.followMain(ctx, ""); err != nil {
		s.log.Warn("conversation.inbox.agent_message_refused", "module", "conversation", "cause", err.Error(), "effect", "it stays queued; the next inbox pass moves it to the agent's Main")
	}
	f := s.flight()
	f.mu.Lock()
	unread := f.unreadNotices
	f.unreadNotices = nil
	f.mu.Unlock()
	for id, notice := range unread {
		if s.dagNoticeUnread(ctx, notice.item) {
			dagHoldLog(s.log, *notice.item.DAGHold, notice.item.ConversationID, id).Info("DAG hold notice handed back to its run",
				"cause", notice.cause, "effect", "the run owes it again, to the agent's current Main")
			s.settleInboxQueued([]seam.InboxItem{notice.item}, notice.cause)
			continue
		}
		f.mu.Lock()
		f.takeUnreadNoticeLocked(notice.item, notice.cause)
		f.mu.Unlock()
	}
}
