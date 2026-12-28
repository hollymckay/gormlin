package conversation

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/resultview"
	"github.com/jeffpierce/gormlin/internal/seam"
)

var _ seam.ConversationHistoryReader = (*Store)(nil)

func (s *Store) ReadConversationHistory(ctx context.Context, request seam.ConversationHistoryRequest) (seam.ConversationHistoryPage, error) {
	if request.ExpandEntryID != "" {
		return s.readHistoryEntry(ctx, request)
	}
	var cursor historyCursor // none: the newest page
	if request.OlderCursor != "" {
		var err error
		if cursor, err = decodeHistoryCursor(request.OlderCursor); err != nil {
			return seam.ConversationHistoryPage{}, err
		}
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
// (the first is always kept, and resultview bounds what it weighs), long tool
// results are shortened, and an entry drawn from its working turns drops its
// duplicate Response. A legacy read (an older phone's whole history) keeps
// every byte; an expand read keeps the one result it names, or every byte when
// it names none. The page says in one log line how it was read and what it
// cost.
func (s *Store) historyPage(conversationID seam.OpaqueID, snapshot historySnapshot) (seam.ConversationHistoryPage, error) {
	began := time.Now()
	groups := snapshot.groups
	page := seam.ConversationHistoryPage{Items: make([]seam.ConversationHistoryItem, 0, len(groups))}
	bounded := !snapshot.legacy
	var stats historyPageStats
	items := make([]seam.ConversationHistoryItem, len(groups))
	kept := 0
	for i := len(groups) - 1; i >= 0; i-- {
		shorten := bounded && (!snapshot.full || snapshot.whole != "")
		item, err := s.historyItem(conversationID, groups[i], bounded, shorten, snapshot.whole, &stats)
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
	// The older cursor is the line of this page's oldest group (the snapshot's
	// oldest, or the oldest kept), with that group's operation.
	older, oldest := snapshot.older, 0
	if stats.shortened {
		oldest = len(groups) - kept
		older = groups[oldest].line.offset
	}
	op := ""
	if older > 0 && oldest < len(groups) {
		op = groups[oldest].line.OperationID
	}
	var err error
	if page.OlderCursor, err = encodeHistoryCursor(snapshot.transcriptID, older, op); err != nil {
		return page, err
	}
	s.logHistoryPage(conversationID, snapshot, page, stats, time.Since(began))
	return page, nil
}

type historyPageStats struct {
	bytes, truncated, elided int
	inputs, hardest          int // tool inputs cut, and the hardest level any item needed
	shortened                bool
}

func (s *historyPageStats) note(cut resultview.Cut) {
	s.truncated += cut.Results
	s.inputs += cut.Inputs
	s.hardest = max(s.hardest, cut.Level)
}

// historyItem is one group as the UI draws it. whole is the tool call an
// expand read asked for.
func (s *Store) historyItem(conversationID seam.OpaqueID, group historyGroup, bounded, shorten bool, whole seam.OpaqueID, stats *historyPageStats) (seam.ConversationHistoryItem, error) {
	item := seam.ConversationHistoryItem{EntryID: group.line.EntryID}
	if group.pair[0].Message != nil {
		user, assistant := *group.pair[0].Message, *group.pair[1].Message // copies: the originals are shared with the parsed transcript
		elide := false
		if bounded {
			// The entry's working turns come from the user message alone; the
			// assistant message's copy is never read by the projection.
			assistant.WorkingTurns = nil
			if elide = resultview.RendersFromWorkingTurns(user.WorkingTurns); elide {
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
		if shorten {
			// A native agent's turn has no working turns: its tool calls are
			// in the Response, so both are shortened.
			entry := &item.Entries[0]
			var cut resultview.Cut
			entry.Response, entry.WorkingTurns, cut = resultview.Turn(entry.Response, entry.WorkingTurns, resultview.Options{Whole: whole})
			stats.note(cut)
		}
	}
	if group.line.Kind == "result" && (len(item.Entries) == 0 || item.Entries[0].PartialCommitted) {
		var err error
		view := func(result seam.Result) seam.Result {
			if !bounded {
				return result
			}
			if len(item.Entries) != 0 {
				// The entry beside it carries the turn; the frame adds only
				// how it ended (joinCommittedEvidence).
				result.Response, result.WorkingTurns = nil, nil
			} else if shorten {
				var cut resultview.Cut
				result, cut = resultview.Result(result, resultview.Options{Whole: whole})
				stats.note(cut)
			}
			return result
		}
		if item.TerminalFrames, err = historyTerminalFrames(conversationID, group.line, group.admission, view); err != nil {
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
		"truncated_results", stats.truncated, "truncated_inputs", stats.inputs, "cut_level", stats.hardest, "responses_elided", stats.elided, "has_older", page.OlderCursor != "",
		"read_ms", read.ms, "project_ms", projectTook.Milliseconds(),
		"file_bytes", read.fileBytes, "decoded_lines", read.decodedLines, "bytes_read", read.decodedBytes)
}

func historyTerminalFrames(conversationID seam.OpaqueID, line, admission transcriptFileLine, view func(seam.Result) seam.Result) ([]seam.ConversationFrame, error) {
	var result seam.Result
	if err := json.Unmarshal(line.Result, &result); err != nil {
		return nil, fmt.Errorf("decode saved result %s: %w", line.EntryID, err)
	}
	result.Delivery = nil
	payload, err := json.Marshal(view(result))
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
