package conversation

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Retained work results of a child, read from its conversations' windows
// (work_replay_window.go).

type retainedWorkResultSource struct {
	Source    seam.ChildOutcomeSource
	CommandID seam.OpaqueID
}

type retainedWorkResultPage struct {
	Sources []retainedWorkResultSource
	HasMore bool
}

// scanRetainedWorkResults pages the finished admissions of a child work
// origin, read from the child's conversation and the conversations it rolled
// over into, in source key order after `after`.
func (s *Store) scanRetainedWorkResults(ctx context.Context, origin seam.OpaqueID, producer seam.WorkProducerIdentity, after string, limit int) (retainedWorkResultPage, error) {
	var out retainedWorkResultPage
	if limit < 1 {
		return out, fmt.Errorf("work result: page limit must be at least 1")
	}
	owned, err := loadOriginForIdentity(ctx, producer, origin)
	if err != nil {
		return out, err
	}
	scope, _, err := s.retainedDecisionScope(ctx, owned.target)
	if err != nil {
		return out, err
	}
	var candidates []retainedWorkResultSource
	for conversation := range scope {
		lines, err := s.workReplayWindow(ctx, conversation)
		if err != nil {
			return out, err
		}
		for i, line := range lines {
			if line.Kind != "admission" || line.WorkReplay == nil || line.Origin == nil || line.Origin.Work == nil || line.Origin.Work.WorkOriginID != origin {
				continue
			}
			if _, finished := resultOutcomeAfter(lines[i+1:], line.OperationID); !finished {
				continue
			}
			var accepted seam.Accepted
			if json.Unmarshal(line.Accepted, &accepted) != nil {
				continue
			}
			key := childSourceProvider + ":" + string(accepted.ReceiptID)
			if key <= after {
				continue
			}
			candidates = append(candidates, retainedWorkResultSource{CommandID: line.WorkReplay.Command.CommandID,
				Source: seam.ChildOutcomeSource{Key: key, Source: seam.ChildResultSource{Kind: childSourceProvider, OperationID: accepted.OperationID, ReceiptID: accepted.ReceiptID}}})
		}
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].Source.Key < candidates[j].Source.Key })
	if out.HasMore = len(candidates) > limit; out.HasMore {
		candidates = candidates[:limit]
	}
	out.Sources = candidates
	return out, nil
}

// readRetainedWorkFullResult is the result line of a retained work admission.
func (s *Store) readRetainedWorkFullResult(ctx context.Context, _ *WorkProducer, expected seam.WorkDispatchCommand, operation, _ seam.OpaqueID) (seam.Result, error) {
	var result seam.Result
	occurrence, err := s.scanRetainedWorkCommand(ctx, expected.CommandID, expected.Target.ConversationID)
	if err != nil {
		return result, err
	}
	if !occurrence.Found || occurrence.Admission == nil {
		return result, fmt.Errorf("work result: command %s has no admission in its conversation's read window", expected.CommandID)
	}
	lines, err := s.workReplayWindow(ctx, occurrence.ConversationID)
	if err != nil {
		return result, err
	}
	for i := len(lines) - 1; i >= 0; i-- {
		line := lines[i]
		if line.Kind != "result" || line.OperationID != string(operation) {
			continue
		}
		// The journal cannot carry a larger payload; it is not cut short.
		if len(line.Result) > seam.MaxJournalPayload {
			return result, fmt.Errorf("work result: the result of operation %s is %d bytes, more than a journal payload carries (%d)", operation, len(line.Result), seam.MaxJournalPayload)
		}
		if err := json.Unmarshal(line.Result, &result); err != nil {
			return result, fmt.Errorf("work result: decode result of operation %s: %w", operation, err)
		}
		if line.SentKeyframe != nil {
			result.SentKeyframe = line.SentKeyframe
		}
		if len(line.HostPromptAppends) > 0 {
			result.HostPromptAppends = line.HostPromptAppends
		}
		return result, nil
	}
	return result, fmt.Errorf("work result: operation %s has no result line in its conversation's read window", operation)
}
