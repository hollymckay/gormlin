package conversation

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

var _ seam.ConversationHistoryReader = (*Store)(nil)

func (s *Store) ReadConversationHistory(ctx context.Context, request seam.ConversationHistoryRequest) (seam.ConversationHistoryPage, error) {
	if request.ExpandEntryID != "" {
		return s.readHistoryEntry(ctx, request)
	}
	cursor, err := decodeHistoryCursor(request.OlderCursor)
	if err != nil {
		return seam.ConversationHistoryPage{}, err
	}
	attachment, err := historyAttachment(request.Endpoint, request.ConversationID, "")
	if err != nil {
		return seam.ConversationHistoryPage{}, err
	}
	files, err := settledFiles(s.transcriptFiles)
	if err != nil {
		return seam.ConversationHistoryPage{}, err
	}
	snapshot, err := files.captureHistory(ctx, attachment, cursor, nil, false)
	if err != nil {
		return seam.ConversationHistoryPage{}, err
	}
	return s.historyPage(attachment.ConversationID, snapshot)
}

// Resolve the registered endpoint and its open conversation attachment
// together. The cursor cannot be used through a different window or phone.
func historyAttachment(endpoint seam.SurfaceEndpoint, conversationID, attachmentID seam.OpaqueID) (seam.ConversationAttachment, error) {
	live.mu.Lock()
	defer live.mu.Unlock()
	if saved := live.endpoints[endpoint.EndpointID]; saved != nil && saved.endpoint == endpoint && !saved.closed && !saved.closing {
		if attachmentID != "" {
			if a := live.attachments[attachmentID]; a != nil && a.EndpointID == endpoint.EndpointID && a.ConversationID == conversationID && !a.Closed {
				return *a, nil
			}
		} else {
			for _, a := range live.attachments {
				if a.EndpointID == endpoint.EndpointID && a.ConversationID == conversationID && !a.Closed {
					return *a, nil
				}
			}
		}
	}
	return seam.ConversationAttachment{}, journalError(seam.CodeAttachmentStale, "history_attachment_closed", "Reopen this conversation to read its saved history.")
}

// historyPage projects the selected groups. A current page is bounded: groups
// are added newest first until the next would take it past historyPageBytes
// (the first is always kept), long tool results are shortened, and an entry
// drawn from its working turns drops its duplicate Response. A legacy read (an
// older phone's whole history) and an expand read keep every byte. The page
// says in one log line how it was read and what it cost.
func (s *Store) historyPage(conversationID seam.OpaqueID, snapshot historySnapshot) (seam.ConversationHistoryPage, error) {
	began := time.Now()
	groups := snapshot.groups
	page := seam.ConversationHistoryPage{Items: make([]seam.ConversationHistoryItem, 0, len(groups))}
	bounded := !snapshot.legacy
	var stats historyPageStats
	items := make([]seam.ConversationHistoryItem, len(groups))
	kept := 0
	for i := len(groups) - 1; i >= 0; i-- {
		item, err := s.historyItem(conversationID, groups[i], bounded, bounded && !snapshot.full, &stats)
		if err != nil {
			return page, err
		}
		if bounded {
			size, err := json.Marshal(item)
			if err != nil {
				return page, err
			}
			if kept > 0 && !snapshot.full && stats.bytes+len(size) > historyPageBytes {
				stats.shortened = true
				break
			}
			stats.bytes += len(size)
		}
		items[i] = item
		kept++
	}
	page.Items = append(page.Items, items[len(groups)-kept:]...)
	older := snapshot.older
	if stats.shortened {
		older = groups[len(groups)-kept].line.offset
	}
	var err error
	if page.OlderCursor, err = encodeHistoryCursor(snapshot.transcriptID, older); err != nil {
		return page, err
	}
	s.logHistoryPage(conversationID, snapshot, page, stats, time.Since(began))
	return page, nil
}

type historyPageStats struct {
	bytes, truncated, elided int
	shortened                bool
}

// historyItem is one group as the UI draws it.
func (s *Store) historyItem(conversationID seam.OpaqueID, group historyGroup, bounded, shorten bool, stats *historyPageStats) (seam.ConversationHistoryItem, error) {
	item := seam.ConversationHistoryItem{EntryID: group.line.EntryID}
	if group.pair[0].Message != nil {
		user, assistant := *group.pair[0].Message, *group.pair[1].Message // copies: the originals are shared with the parsed transcript
		elide := false
		if bounded {
			// The entry's working turns come from the user message alone; the
			// assistant message's copy is never read by the projection.
			if shorten {
				var cut int
				user.WorkingTurns, cut = trimWorkingTurns(user.WorkingTurns)
				stats.truncated += cut
			}
			assistant.WorkingTurns = nil
			if elide = rendersFromWorkingTurns(user.WorkingTurns); elide {
				assistant.Content = json.RawMessage("null")
			}
		}
		projected, err := transcriptToSeam(Transcript{ConversationID: string(conversationID),
			Messages: []Message{sharedMessage(&user), sharedMessage(&assistant)}})
		if err != nil {
			return item, err
		}
		s.declareLegacyChildResults(&projected)
		item.Entries = projected.Entries[:1]
		if elide {
			item.Entries[0].Response = nil
			stats.elided++
		}
	}
	if group.line.Kind == "result" && (len(item.Entries) == 0 || item.Entries[0].PartialCommitted) {
		var err error
		if item.TerminalFrames, err = historyTerminalFrames(conversationID, group.line, group.admission); err != nil {
			return item, err
		}
	}
	return item, nil
}

func (s *Store) logHistoryPage(conversationID seam.OpaqueID, snapshot historySnapshot, page seam.ConversationHistoryPage, stats historyPageStats, projectTook time.Duration) {
	read := snapshot.read
	conversationLogger(s.log).Info("conversation history page", "module", string(seam.ModuleConversation), "receipt", true,
		"conversation_id", conversationID, "source", read.source, "bounded", !snapshot.legacy,
		"bytes", stats.bytes, "items", len(page.Items), "groups_selected", len(snapshot.groups), "shortened_by_byte_cap", stats.shortened,
		"truncated_results", stats.truncated, "responses_elided", stats.elided, "has_older", page.OlderCursor != "",
		"read_ms", read.ms, "project_ms", projectTook.Milliseconds(),
		"file_bytes", read.fileBytes, "decoded_lines", read.decodedLines, "bytes_read", read.decodedBytes)
}
func historyTerminalFrames(conversationID seam.OpaqueID, line, admission transcriptFileLine) ([]seam.ConversationFrame, error) {
	var result seam.Result
	if err := json.Unmarshal(line.Result, &result); err != nil {
		return nil, fmt.Errorf("decode saved result %s: %w", line.EntryID, err)
	}
	result.Delivery = nil
	payload, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	var frames []seam.ConversationFrame
	if accepted, ok := acceptedFrameFromAdmission(AdmissionLine{EntryID: admission.EntryID, Accepted: admission.Accepted,
		OperationID: admission.OperationID, At: admission.At}, conversationID); ok {
		frames = append(frames, accepted)
	}
	frames = append(frames, seam.ConversationFrame{FrameCoordinate: seam.FrameCoordinate{FrameID: seam.OpaqueID(line.EntryID), ConversationID: conversationID},
		OperationID: seam.OpaqueID(line.OperationID), SchemaVersion: seam.SchemaResult, EventKey: "result", Payload: payload, CreatedAt: line.At})
	return frames, nil
}
