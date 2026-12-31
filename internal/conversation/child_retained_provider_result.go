package conversation

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/resultview"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// A restarted child no longer has a live invocation. The caller already
// names the operation. Take its result and its invocation ID from the same
// window, including a turn that ran in a successor conversation.
func (s *Store) readColdChildProviderResult(ctx context.Context, origin seam.OpaqueID, source seam.ChildResultSource) (seam.Result, seam.OpaqueID, error) {
	owned, err := s.workOriginForRead(origin)
	if err != nil {
		return seam.Result{}, "", err
	}
	_, chain, err := s.retainedDecisionScope(ctx, owned.target)
	if err != nil {
		return seam.Result{}, "", err
	}
	id := owned.target.ConversationID
	for n := 0; n <= len(chain); n++ {
		if n > 0 {
			id = chain[n-1].Successor.ConversationID
		}
		lines, err := s.workReplayWindow(ctx, id)
		if err != nil {
			return seam.Result{}, "", err
		}
		var result *transcriptFileLine
		for i := len(lines) - 1; i >= 0; i-- {
			line := &lines[i]
			if line.OperationID != string(source.OperationID) {
				continue
			}
			switch line.Kind {
			case "result":
				if result == nil {
					result = line
				}
			case "admission":
				// An operation elsewhere in the chat is not this child's turn.
				if result != nil && line.Origin != nil && line.Origin.Work != nil && line.Origin.Work.WorkOriginID == origin {
					out, err := retainedChildResult(result)
					return out, line.Origin.Work.InvocationID, err
				}
			}
		}
	}
	return seam.Result{}, "", conversationMissing("child_result_provider_result_missing")
}

func retainedChildResult(line *transcriptFileLine) (seam.Result, error) {
	var result seam.Result
	if err := json.Unmarshal(line.Result, &result); err != nil {
		return seam.Result{}, fmt.Errorf("work result: decode result of operation %s: %w", line.OperationID, err)
	}
	// The same view the live result frame carries, under the same limit, so a
	// long turn's report reaches its parent after a restart too. Only tool
	// output is ever shortened: a result that is too large without it is refused
	// whole, never passed on as part of itself.
	result, _ = resultview.Result(result, resultview.Options{EntryID: line.EntryID})
	if len(line.Result) > seam.MaxJournalPayload {
		raw, err := json.Marshal(result)
		if err != nil {
			return seam.Result{}, fmt.Errorf("work result: encode result of operation %s: %w", line.OperationID, err)
		}
		if len(raw) > seam.MaxJournalPayload {
			return seam.Result{}, fmt.Errorf("work result: the result of operation %s is %d bytes with its tool output shortened, more than a journal payload carries (%d)", line.OperationID, len(raw), seam.MaxJournalPayload)
		}
	}
	if line.SentKeyframe != nil {
		result.SentKeyframe = line.SentKeyframe
	}
	if len(line.HostPromptAppends) > 0 {
		result.HostPromptAppends = line.HostPromptAppends
	}
	return result, nil
}
