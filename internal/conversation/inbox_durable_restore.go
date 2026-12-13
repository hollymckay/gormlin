package conversation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// UnclaimedInboxItems reads every transcript whose summary names a queued
// message with no settlement and returns its restart disposition. Each item belongs to the
// conversation holding its file; one conversation's items keep the order of
// their writer's arrival order within a process, and transcript order between
// processes. scanned counts the transcripts known.
func (f *TranscriptFiles) UnclaimedInboxItems(ctx context.Context) (out []seam.InboxItem, scanned, failed int, err error) {
	rows, scanned, failed, err := f.scanInboxRestore(ctx, false)
	for _, row := range rows {
		out = append(out, row.item)
	}
	return out, scanned, failed, err
}

func (f *TranscriptFiles) scanInboxRestore(ctx context.Context, archived bool) (out []restoredInboxItem, scanned, failed int, err error) {
	entries, err := f.summaries(ctx)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("conversation: list transcripts for inbox restore: %w", err)
	}
	for _, entry := range entries {
		if err = ctx.Err(); err != nil {
			return nil, scanned, failed, err
		}
		scanned++
		var scanErr error
		switch {
		case entry.sum.Unreadable != "":
			scanErr = errors.New(entry.sum.Unreadable)
		case len(entry.sum.WaitingInbox) > 0 || entry.sum.InboxUnread != "":
			f.noteOpened(entry.id, "waiting_message")
			var items []restoredInboxItem
			var stats transcriptScanStats
			items, stats, scanErr = f.readInboxRestoreNewest(ctx, entry.id, archived, entry.sum)
			f.noteBootPassRead("inbox", stats.bytes, stats.lines)
			out = append(out, items...)
		}
		if scanErr != nil {
			failed++
			slog.Error("inbox restore failed for a transcript", "module", "conversation", "conversation_id", entry.id, "cause", scanErr.Error())
		}
	}
	return out, scanned, failed, nil
}

func (f *TranscriptFiles) unclaimedInConversation(ctx context.Context, conversationID string) ([]seam.InboxItem, error) {
	rows, err := f.readInboxRestore(ctx, conversationID, false)
	out := make([]seam.InboxItem, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.item)
	}
	return out, err
}

type restoredInboxItem struct {
	item   seam.InboxItem
	replay *inboxReplay
}

const inboxDeliveryUnknown = "host_interrupted_delivery_unknown"

func (f *TranscriptFiles) readInboxRestore(ctx context.Context, conversationID string, archived bool) ([]restoredInboxItem, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	defer f.lockConv(conversationID, "inbox_unclaimed")()
	state, _, _, err := f.state(conversationID)
	if err != nil {
		return nil, err
	}
	queued := map[seam.OpaqueID]inboxQueueLine{}
	claimed := map[seam.OpaqueID]inboxClaimFact{}
	aborted := map[seam.OpaqueID]bool{}
	arrivals := map[seam.OpaqueID]inboxArrival{}
	epochs := map[seam.OpaqueID]int{}
	var claimErr error
	rooted := false
	review := map[seam.OpaqueID]string{}
	projection, err := keptCommitted(state, conversationID)
	if err != nil {
		return nil, err
	}
	possible := map[seam.OpaqueID]seam.InboxItem{}
	var order []seam.OpaqueID
	gone := map[seam.OpaqueID]bool{}
	for _, line := range state.ordered {
		switch {
		case line.Kind == factKinds && line.Fact == factRoot:
			var root ConversationRoot
			rooted = json.Unmarshal(line.Value, &root) == nil && root.StandingAgentID != ""
		case line.Kind == factKinds && line.Fact == factInboxClaim:
			var claim inboxClaimFact
			if err := json.Unmarshal(line.Value, &claim); err != nil {
				claimErr = fmt.Errorf("decode inbox claim %s: %w", line.EntryID, err)
				continue
			}
			if claim.Phase == "claim_aborted" {
				aborted[claim.ClaimID] = true
			} else {
				for _, id := range claim.Items {
					claimed[id] = claim
				}
			}
		case line.Kind == factKinds && line.Fact == factInboxQueue:
			var q inboxQueueLine
			if err = json.Unmarshal(line.Value, &q); err != nil {
				return nil, fmt.Errorf("decode inbox_queue line %s: %w", line.EntryID, err)
			}
			if q.Op == inboxLineSettle {
				gone[q.ItemID] = true
			} else if q.Op == inboxLineReview {
				review[q.ItemID] = q.Cause
			} else if q.Item != nil {
				if queued[q.ItemID].Item == nil {
					arrivals[q.ItemID] = inboxRestoreArrival(q, epochs, len(order))
					order = append(order, q.ItemID)
				}
				queued[q.ItemID] = q
			}
		case line.Kind == "message" && line.Message != nil:
			committed := projection.entries[line.EntryID]
			for _, item := range line.Message.InboxItems {
				if committed {
					gone[item.ItemID] = true
				} else {
					item.OperationID = seam.OpaqueID(line.OperationID)
					possible[item.ItemID] = item
				}
			}
			if line.Message.WorkingTurns != nil {
				for _, turn := range line.Message.WorkingTurns.Turns {
					for _, link := range turn.ControlLinks {
						if committed {
							gone[link.InboxItemID] = true
						} else if link.InboxItemID != "" {
							possible[link.InboxItemID] = seam.InboxItem{OperationID: seam.OpaqueID(line.OperationID), Boundary: link.Boundary, Sequence: turn.Sequence}
						}
					}
				}
			}
		case line.Kind == "admission":
			var accepted seam.Accepted
			if err = json.Unmarshal(line.Accepted, &accepted); err != nil {
				return nil, fmt.Errorf("decode admission %s: %w", line.EntryID, err)
			}
			for _, item := range accepted.InboxItems {
				item.OperationID = seam.OpaqueID(line.OperationID)
				possible[item.ItemID] = item
			}
		}
	}

	sort.SliceStable(order, func(i, j int) bool {
		left, right := arrivals[order[i]], arrivals[order[j]]
		if left.epoch != right.epoch {
			return left.epoch < right.epoch
		}
		return left.sequence < right.sequence
	})
	var out []restoredInboxItem
	for _, id := range order {
		if gone[id] {
			continue
		}
		q := queued[id]
		item := *q.Item
		item.ConversationID, item.Send = seam.OpaqueID(conversationID), q.Send
		if item.Send != nil {
			item.Send.ExpectedCredentialReference = q.Credential
		}
		item.State, item.Cause = seam.InboxStateFailed, inboxDeliveryUnknown
		evidence, possibleHandoff := possible[id]
		claim, recordedClaim := claimed[id]
		switch {
		case archived:
			item.Cause = "conversation_archived"
		case review[id] != "":
			item.Cause = review[id]
		case q.Replay != nil && (!rooted || len(projection.heads) == 0):
			item.Cause = "conversation_missing"
		case possibleHandoff:
			item.OperationID, item.Boundary, item.Sequence = evidence.OperationID, evidence.Boundary, evidence.Sequence
		case recordedClaim && !(q.Replay != nil && aborted[claim.ClaimID]):
			item.OperationID, item.Boundary, item.Sequence = claim.Operation, claim.Boundary, claim.Sequence
		case q.Replay != nil && q.Replay.Kind != "" && q.ItemID != "" && q.ItemID == item.ItemID && claimErr == nil && q.Send != nil:
			item.State, item.Cause = seam.InboxStatePending, ""
		}
		out = append(out, restoredInboxItem{item: item, replay: q.Replay})
	}
	return out, claimErr
}

type inboxArrival struct {
	epoch    int
	sequence int64
}

func inboxRestoreArrival(q inboxQueueLine, epochs map[seam.OpaqueID]int, line int) inboxArrival {
	if q.Replay == nil || q.Replay.Epoch == "" {
		return inboxArrival{epoch: line}
	}
	epoch, found := epochs[q.Replay.Epoch]
	if !found {
		epoch = line
		epochs[q.Replay.Epoch] = epoch
	}
	return inboxArrival{epoch: epoch, sequence: q.Item.ArrivalSequence}
}
