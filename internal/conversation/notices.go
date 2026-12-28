package conversation

import (
	"context"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Conversation notices are kept as "notice" facts in their conversation's
// transcript (notice_durable.go); this book is their in-process view, filled
// per conversation on first use. Repeated occurrences of one condition share a
// notice while keeping their own event identity.
type noticeBook struct {
	mu       sync.Mutex
	byConv   map[seam.OpaqueID][]*seam.ConversationNotice
	byEvent  map[seam.OpaqueID]map[seam.OpaqueID]seam.OpaqueID           // conversation -> event -> notice
	pending  map[seam.OpaqueID]map[seam.OpaqueID]seam.ConversationNotice // attempted conditions awaiting recovery
	sequence float64
	loaded   map[seam.OpaqueID]bool
}

var notices = &noticeBook{byConv: map[seam.OpaqueID][]*seam.ConversationNotice{}, byEvent: map[seam.OpaqueID]map[seam.OpaqueID]seam.OpaqueID{}, pending: map[seam.OpaqueID]map[seam.OpaqueID]seam.ConversationNotice{}, loaded: map[seam.OpaqueID]bool{}}

func (s *Store) RecordConversationNotice(ctx context.Context, coord seam.AttachmentCoordinate, notice seam.ConversationNotice, eventID seam.OpaqueID) (seam.ConversationNotice, error) {
	if eventID == "" || notice.Code == "" || notice.Message == "" {
		return notice, admissionProtocol("notice_empty", "An error notice needs its event identity and cause.")
	}
	if notice.Generation == 0 {
		// A host notice belongs to the chat as it is now; the page folds a notice from before the last turn to "Earlier error".
		current, err := s.ReadConversationCoordinate(ctx, coord.ConversationID)
		if err != nil {
			return notice, err
		}
		notice.Generation = int64(current.Generation)
	}
	notices.mu.Lock()
	defer notices.mu.Unlock()
	if attempted, ok := notices.pending[coord.ConversationID][eventID]; ok && !sameNoticeCondition(attempted, notice) {
		return notice, admissionProtocol("notice_event_conflict", "This notice event already identifies a different condition.")
	}
	if err := s.loadNotices(ctx, coord.ConversationID); err != nil {
		return notice, err
	}
	if id, seen := notices.byEvent[coord.ConversationID][eventID]; seen {
		for _, n := range notices.byConv[coord.ConversationID] {
			if n.NoticeID == id {
				if !sameNoticeCondition(*n, notice) {
					return notice, admissionProtocol("notice_event_conflict", "This notice event already identifies a different condition.")
				}
				if _, pending := notices.pending[coord.ConversationID][eventID]; pending {
					delete(notices.pending[coord.ConversationID], eventID)
					notifyState(seam.StateTopicConversationNotices, string(coord.ConversationID), int64(len(n.Occurrences)))
				}
				return *n, nil
			}
		}
		return notice, admissionProtocol("notice_index_invalid", "The saved notice event could not be resolved.")
	}
	var target *seam.ConversationNotice
	for _, n := range notices.byConv[coord.ConversationID] {
		if sameNoticeCondition(*n, notice) {
			target = n
			break
		}
	}
	var next seam.ConversationNotice
	if target == nil {
		next = notice
		next.NoticeID, next.ConversationID, next.Occurrences = seam.NewOpaqueID(), coord.ConversationID, nil
		next.Sequence = notices.sequence + 1.5
	} else {
		next = *target
		next.Generation = notice.Generation
		next.Occurrences = append([]seam.ConversationNoticeOccurrence(nil), target.Occurrences...)
	}
	next.Occurrences = append(next.Occurrences, seam.ConversationNoticeOccurrence{EventID: eventID, ObservedAt: time.Now().UTC()})
	if err := s.keepNotice(ctx, next); err != nil {
		// An append can have reached disk even when its durable acknowledgement
		// failed. Invalidate the view so replay first syncs and reads the file.
		delete(notices.loaded, coord.ConversationID)
		delete(notices.byConv, coord.ConversationID)
		delete(notices.byEvent, coord.ConversationID)
		if notices.pending[coord.ConversationID] == nil {
			notices.pending[coord.ConversationID] = map[seam.OpaqueID]seam.ConversationNotice{}
		}
		notices.pending[coord.ConversationID][eventID] = seam.ConversationNotice{Code: notice.Code, Message: notice.Message, AnchorOperationID: notice.AnchorOperationID}
		return notice, err
	}
	if target == nil {
		notices.sequence++
		target = &next
		notices.byConv[coord.ConversationID] = append(notices.byConv[coord.ConversationID], target)
	} else {
		*target = next
	}
	if notices.byEvent[coord.ConversationID] == nil {
		notices.byEvent[coord.ConversationID] = map[seam.OpaqueID]seam.OpaqueID{}
	}
	notices.byEvent[coord.ConversationID][eventID] = target.NoticeID
	delete(notices.pending[coord.ConversationID], eventID)
	notifyState(seam.StateTopicConversationNotices, string(coord.ConversationID), int64(len(target.Occurrences)))
	s.log.Info("conversation.notice.recorded", "module", "conversation", "conversation_id", coord.ConversationID,
		"notice_id", target.NoticeID, "operation_id", target.AnchorOperationID, "code", target.Code, "occurrences", len(target.Occurrences))
	return *target, nil
}

// foldRefusalNotice makes the notice of a refused message a past one once the
// message is gone: it was sent again or deleted, so "it is back in the message
// box" is no longer true in any window.
func (s *Store) foldRefusalNotice(ctx context.Context, item seam.InboxItem) {
	notices.mu.Lock()
	defer notices.mu.Unlock()
	err := s.loadNotices(ctx, item.ConversationID)
	for _, n := range notices.byConv[item.ConversationID] {
		if err != nil {
			break
		}
		if n.AnchorOperationID != item.ItemID || n.Historical {
			continue
		}
		folded := *n
		folded.Historical = true
		if err = s.keepNotice(ctx, folded); err == nil {
			*n = folded
			notifyState(seam.StateTopicConversationNotices, string(item.ConversationID), int64(len(n.Occurrences)))
		}
	}
	if err != nil {
		s.log.Warn("conversation.notice.fold_failed", "module", "conversation", "conversation_id", item.ConversationID,
			"item_id", item.ItemID, "cause", err.Error(), "effect", "the chat still says that the message is back in the message box")
	}
}

func (s *Store) ListConversationNotices(ctx context.Context, coord seam.AttachmentCoordinate) ([]seam.ConversationNotice, error) {
	notices.mu.Lock()
	defer notices.mu.Unlock()
	if err := s.loadNotices(ctx, coord.ConversationID); err != nil {
		return nil, err
	}
	out := []seam.ConversationNotice{}
	for _, n := range notices.byConv[coord.ConversationID] {
		c := *n
		c.Occurrences = append([]seam.ConversationNoticeOccurrence(nil), n.Occurrences...)
		out = append(out, c)
	}
	return out, nil
}

// Generation and historical status can change as the frontend rehydrates a row;
// the condition fields are the stable identity used by the notice projection.
func sameNoticeCondition(a, b seam.ConversationNotice) bool {
	return a.Code == b.Code && a.Message == b.Message && a.AnchorOperationID == b.AnchorOperationID
}
