package conversation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Work replay reads a conversation's read window (transcript_window.go), the
// same lines every other reader of that conversation uses: an admission line
// or a work decision of a command, and the result line of its operation. It
// opens no file of its own, walks no transcript folder, and proves nothing
// about lines older than the window: a command it does not find there is new.

type workReplayCommandRead struct {
	Found          bool
	Legacy         bool
	ConversationID seam.OpaqueID
	Admission      *workReplayRead
	Decision       *workReplayDecision
}

// workReplayRead is a retained work admission and, when its operation has
// ended, the outcome of its result line.
type workReplayRead struct {
	Found    bool
	Legacy   bool
	Command  seam.WorkDispatchCommand
	Sequence uint64
	Accepted seam.Accepted
	Origin   seam.AcceptedOrigin
	Result   *workReplayOutcome
}

// workReplayOutcome is the identity and outcome of a result line, not its body.
type workReplayOutcome struct {
	SchemaVersion     string
	OperationID       seam.OpaqueID
	CommandID         seam.OpaqueID
	ConversationID    seam.OpaqueID
	StandingAgentID   seam.OpaqueID
	MessageID         seam.OpaqueID
	MessageGeneration int
	ReceiptID         seam.OpaqueID
	Outcome           seam.Outcome
}

// windowLines is the conversation's read window, from its active home or,
// when it is archived, from the archive.
func (f *TranscriptFiles) windowLines(ctx context.Context, conversation string) ([]transcriptFileLine, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	files := f
	path, _, err := f.path(conversation)
	if err != nil {
		return nil, err
	}
	if _, statErr := statTranscript(path); errors.Is(statErr, os.ErrNotExist) && !f.quiet {
		archived, archiveErr := f.archiveView()
		if archiveErr != nil {
			return nil, archiveErr
		}
		files = archived
	}
	defer files.lockConv(conversation, "work_replay")()
	state, _, _, err := files.state(conversation)
	if err != nil {
		return nil, err
	}
	return state.ordered[:len(state.ordered):len(state.ordered)], nil
}

func (s *Store) workReplayWindow(ctx context.Context, conversation seam.OpaqueID) ([]transcriptFileLine, error) {
	files, err := s.archiveFiles()
	if err != nil {
		return nil, err
	}
	return files.windowLines(ctx, string(conversation))
}

// scanRetainedWorkCommand finds a command's admission or decision in the
// conversations whose lines named it in this process (work_command_index.go),
// newest first. in names the conversations the command was sent to, when the
// caller knows them: their read windows are loaded first, so a command sent
// before this start is found after a restart.
func (s *Store) scanRetainedWorkCommand(ctx context.Context, command seam.OpaqueID, in ...seam.OpaqueID) (workReplayCommandRead, error) {
	var out workReplayCommandRead
	if command == "" {
		return out, nil
	}
	files, err := s.archiveFiles()
	if err != nil {
		return out, err
	}
	for _, conversation := range in {
		if conversation == "" {
			continue
		}
		if _, err := s.workReplayWindow(ctx, conversation); err != nil {
			return out, err
		}
	}
	names := workCommandIndexFor(files).names(indexKey{id: command})
	for i := len(names) - 1; i >= 0; i-- {
		found, err := s.readRetainedWorkCommand(ctx, seam.OpaqueID(names[i]), command)
		if err != nil {
			return out, err
		}
		if found.Found {
			return found, nil
		}
	}
	return out, nil
}

// readRetainedWorkCommand is the newest admission or decision of command in
// one conversation's read window.
func (s *Store) readRetainedWorkCommand(ctx context.Context, conversation, command seam.OpaqueID) (workReplayCommandRead, error) {
	out := workReplayCommandRead{ConversationID: conversation}
	lines, err := s.workReplayWindow(ctx, conversation)
	if err != nil {
		return out, err
	}
	for i := len(lines) - 1; i >= 0; i-- {
		line := lines[i]
		switch {
		case line.Kind == factKinds && line.Fact == workDecisionFact:
			var value workReplayDecision
			if json.Unmarshal(line.Value, &value) != nil || value.Decision.Command.CommandID != command {
				continue
			}
			out.Found, out.Decision = true, &value
			return out, nil
		case line.Kind == "admission":
			var accepted seam.Accepted
			if json.Unmarshal(line.Accepted, &accepted) != nil || accepted.CommandID != command {
				continue
			}
			out.Found, out.Legacy = true, line.WorkReplay == nil
			if line.WorkReplay != nil {
				admission := admissionFromWindow(lines, i, accepted)
				out.Admission = &admission
			}
			return out, nil
		}
	}
	return out, nil
}

// readRetainedWorkAdmission is the admission of one work origin's sequence in
// one conversation's read window.
func (s *Store) readRetainedWorkAdmission(ctx context.Context, conversation, origin, command seam.OpaqueID, sequence uint64) (workReplayRead, error) {
	lines, err := s.workReplayWindow(ctx, conversation)
	if err != nil {
		return workReplayRead{}, err
	}
	for i, line := range lines {
		if line.Kind != "admission" || line.WorkReplay == nil || line.Origin == nil || line.Origin.Work == nil ||
			line.Origin.Work.WorkOriginID != origin || line.WorkReplay.Sequence != sequence || line.WorkReplay.Command.CommandID != command {
			continue
		}
		var accepted seam.Accepted
		if json.Unmarshal(line.Accepted, &accepted) != nil {
			continue
		}
		return admissionFromWindow(lines, i, accepted), nil
	}
	return workReplayRead{}, nil
}

// admissionFromWindow is the admission at lines[i] with the outcome of its
// operation's result line, when one follows it.
func admissionFromWindow(lines []transcriptFileLine, i int, accepted seam.Accepted) workReplayRead {
	line := lines[i]
	out := workReplayRead{Found: true, Command: line.WorkReplay.Command, Sequence: line.WorkReplay.Sequence}
	accepted.OperatorGrant = line.OperatorGrant.Clone()
	out.Accepted = accepted
	if line.Origin != nil {
		out.Origin = *line.Origin
	}
	if result, ok := resultOutcomeAfter(lines[i+1:], line.OperationID); ok {
		out.Result = &result
	}
	return out
}

// resultOutcomeAfter is the outcome of the first result line of operation.
func resultOutcomeAfter(lines []transcriptFileLine, operation string) (workReplayOutcome, bool) {
	for _, line := range lines {
		if line.Kind != "result" || line.OperationID != operation {
			continue
		}
		var r struct {
			SchemaVersion string        `json:"schema_version"`
			OperationID   seam.OpaqueID `json:"operation_id"`
			Causal        struct {
				CommandID seam.OpaqueID `json:"command_id"`
			} `json:"causal"`
			ConversationID    seam.OpaqueID `json:"conversation_id"`
			StandingAgentID   seam.OpaqueID `json:"standing_agent_id"`
			MessageID         seam.OpaqueID `json:"message_id"`
			MessageGeneration int           `json:"message_generation"`
			ReceiptID         seam.OpaqueID `json:"receipt_id"`
			Outcome           seam.Outcome  `json:"outcome"`
		}
		if json.Unmarshal(line.Result, &r) != nil {
			return workReplayOutcome{}, false
		}
		return workReplayOutcome{SchemaVersion: r.SchemaVersion, OperationID: r.OperationID, CommandID: r.Causal.CommandID,
			ConversationID: r.ConversationID, StandingAgentID: r.StandingAgentID, MessageID: r.MessageID,
			MessageGeneration: r.MessageGeneration, ReceiptID: r.ReceiptID, Outcome: r.Outcome}, true
	}
	return workReplayOutcome{}, false
}

// scanDecisionPageConversation reads one conversation's admissions and work
// decisions of a work origin.
func (s *Store) scanDecisionPageConversation(ctx context.Context, conversation, origin seam.OpaqueID, _ seam.WorkProducerIdentity, _ bool, out *workReplayDecisionPage, visit func(seam.ChildOutcomeSource) error) error {
	lines, err := s.workReplayWindow(ctx, conversation)
	if err != nil {
		return err
	}
	for i, line := range lines {
		switch {
		case line.Kind == "admission":
			if line.Origin == nil || line.Origin.Work == nil || line.Origin.Work.WorkOriginID != origin {
				continue
			}
			if line.WorkReplay == nil {
				out.AdmissionUnknown = true
				continue
			}
			_, finished := resultOutcomeAfter(lines[i+1:], line.OperationID)
			out.HasAdmission = true
			out.HasFinishedAdmission = out.HasFinishedAdmission || finished
			out.HasUnfinishedAdmission = out.HasUnfinishedAdmission || !finished
		case line.Kind == factKinds && line.Fact == workDecisionFact:
			var value workReplayDecision
			if json.Unmarshal(line.Value, &value) != nil || value.Decision.WorkOriginID != origin {
				continue
			}
			d := value.Decision
			source := seam.ChildOutcomeSource{Key: childSourceAdmission + ":" + string(d.ReceiptID),
				Source: seam.ChildResultSource{Kind: childSourceAdmission, OperationID: d.Observation.OperationID, ReceiptID: d.ReceiptID, DecisionCommandID: d.Command.CommandID}}
			if err := visit(source); err != nil {
				return err
			}
		}
	}
	return nil
}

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
