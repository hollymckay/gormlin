package conversation

import (
	"github.com/jeffpierce/gormlin/internal/seam"
)

// dropDiscordMemory removes every Discord route, source, cursor, projection and
// delivery that points at id, so a reply to an old message cannot resolve to a
// conversation that has no transcript file. It returns how many it removed.
func dropDiscordMemory(id seam.OpaqueID) int {
	d := discordState
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for k := range d.cursors {
		if k.conversation == id {
			delete(d.cursors, k)
			n++
		}
	}
	for k := range d.projections {
		if k.conversation == id {
			delete(d.projections, k)
			n++
		}
	}
	for k, r := range d.deliveries {
		if r.delivery.ConversationID == id {
			delete(d.deliveries, k)
			n++
		}
	}
	for k, r := range d.threads {
		if r.conversation == id {
			delete(d.threads, k)
			n++
		}
	}
	for k, r := range d.messages {
		if r.conversation == id {
			delete(d.messages, k)
			n++
		}
	}
	for k, s := range d.sources {
		if s.conversation == id {
			delete(d.sources, k)
			n++
		}
	}
	return n
}

// dropFlightMemory removes the inbox items, recovery events and grants held for
// id. A running turn is refused before this runs, so live controls, wakes and
// provider attempts are already finished. It returns how many it removed and
// the inbox items among them. Archiving (not forever) keeps the saved queued
// messages instead, failed for review (archivedInboxLine); their new queue
// lines are returned for the caller to write. An unread run notice is neither:
// it goes back to its run (returnDAGNotices, which the caller owes).
func dropFlightMemory(id seam.OpaqueID, forever bool) (int, []seam.InboxItem, []inboxQueueLine) {
	f := processFlight
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	cause := inboxCauseArchived
	if forever {
		cause = inboxCauseDeleted
	}
	var items []seam.InboxItem
	var archived []inboxQueueLine
	for k, r := range f.inbox {
		if r.item.ConversationID == id {
			if r.item.AgentMessage != nil && r.item.State == seam.InboxStatePending {
				continue // returnDAGNotices moves it to the agent's Main
			}
			if f.takeUnreadNoticeLocked(r.item, cause) {
				delete(f.inbox, k)
				n++
				continue
			}
			if !forever {
				if line, keep := archivedInboxLine(r); keep {
					if line != nil {
						archived = append(archived, *line)
					}
					continue
				}
			}
			items = append(items, r.item)
			delete(f.inbox, k)
			n++
		}
	}
	for k, g := range f.grants {
		if g.conversation == id {
			delete(f.grants, k)
			n++
		}
	}
	kept := f.events[:0]
	for _, e := range f.events {
		if e.Conversation == id {
			n++
			continue
		}
		kept = append(kept, e)
	}
	f.events = kept
	return n, items, archived
}

// inboxCauseArchived marks a queued message of an archived conversation: it
// is held for review, not delivered, and comes back with the conversation.
const inboxCauseArchived = "conversation_archived"

// archivedInboxLine says whether archiving keeps the record: a saved message
// still waiting (or already held for review). A pending one turns failed for
// review and gets the queued line that says so; f.mu is held.
func archivedInboxLine(r *inboxRecord) (*inboxQueueLine, bool) {
	if !r.durable || (r.replay != nil && r.replay.SourceOwned) {
		return nil, false
	}
	switch r.item.State {
	case seam.InboxStateFailed:
		return nil, true
	case seam.InboxStatePending:
		r.item.State, r.item.Cause, r.item.Revision = seam.InboxStateFailed, inboxCauseArchived, r.item.Revision+1
		line := replayQueueLine(r.item, r.replay)
		line.Item.State, line.Item.Cause = seam.InboxStateFailed, inboxCauseArchived
		return &line, true
	}
	return nil, false
}
