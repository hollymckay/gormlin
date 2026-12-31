package conversation

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// conversationChildAuthority is persisted with the root, before the new
// conversation is visible. A nil Grant is a known helper with no authority,
// never evidence that the conversation is an ordinary operator conversation.
type conversationChildAuthority struct {
	Grant *seam.OperatorGrantSnapshot `json:"grant,omitempty"`
}

// IsDelegatedConversation and operator-grant selection share the same
// authority. A helper stays a helper even when its grant is nil.
func (s *Store) IsDelegatedConversation(ctx context.Context, id seam.OpaqueID) (bool, error) {
	_, delegated, err := s.ReadDelegatedConversationGrant(ctx, id)
	return delegated, err
}

// New helpers and successors carry their grant at creation. Older successors
// only stored a pointer to the conversation holding the permission ceiling.
func (s *Store) ReadDelegatedConversationGrant(ctx context.Context, id seam.OpaqueID) (*seam.OperatorGrantSnapshot, bool, error) {
	seen := make(map[seam.OpaqueID]bool)
	for id != "" && !seen[id] {
		seen[id] = true
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		files, err := s.archiveTranscriptView(id)
		if err != nil {
			return nil, false, operatorGrantTranscriptUnavailable(err)
		}
		root, predecessor, err := files.readGrantRoot(id)
		if err != nil {
			return nil, false, operatorGrantTranscriptUnavailable(err)
		}
		switch {
		case root.ChildAuthority != nil:
			return root.ChildAuthority.Grant.Clone(), true, nil
		case root.RolloverPredecessor != "":
			id = root.RolloverPredecessor
			continue
		case root.OperatorGrantCoverage != 0:
			return nil, false, nil
		case predecessor != "":
			id = predecessor
			continue
		}
		if grant, known := s.legacyChildAssignmentGrant(id); known {
			return grant, true, nil
		}
		admissions, readErr := s.childChatAdmissions(id)
		if readErr != nil {
			return nil, false, operatorGrantTranscriptUnavailable(readErr)
		}
		if len(admissions) > 0 {
			return admissions[0].OperatorGrant.Clone(), true, nil
		}
		grant, known, predecessor, err := files.legacyDelegatedGrant(ctx, id)
		if err != nil || known || predecessor == "" {
			return grant, known, err
		}
		id = predecessor
	}
	return nil, false, operatorGrantTranscriptUnavailable(errors.New("conversation has no readable grant destination"))
}

// The first record carries the permission ceiling for either a fresh
// conversation or a successor. Only older rollovers need their previous home.
func (f *TranscriptFiles) readGrantRoot(id seam.OpaqueID) (ConversationRoot, seam.OpaqueID, error) {
	var root ConversationRoot
	path, transcriptID, err := f.path(string(id))
	if err != nil {
		return root, "", err
	}
	stream, _, err := openTranscriptScanStream(path)
	if err != nil {
		return root, "", err
	}
	defer stream.Close()
	reader := bufio.NewReaderSize(io.LimitReader(stream, windowHeadMaxBytes), 4096)
	head, _ := reader.Peek(512)
	if kind := lineKind(head); kind != "" && kind != factKinds {
		return root, "", nil
	}
	raw, err := reader.ReadBytes('\n')
	if err != nil {
		return root, "", err
	}
	line, err := decodeTranscriptLine(raw, 1, string(id), transcriptID)
	if err != nil {
		return root, "", err
	}
	switch line.Fact {
	case factRoot:
		err = json.Unmarshal(line.Value, &root)
	case factRollover:
		var fact rolloverFact
		if err = json.Unmarshal(line.Value, &fact); err != nil {
			return root, "", err
		}
		if fact.Authority == nil {
			return root, fact.View.Predecessor.ConversationID, nil
		}
		root.ChildAuthority = fact.Authority.Child
		root.OperatorGrantCoverage = 1
	}
	return root, "", err
}

// legacyChildAssignmentGrant is the grant of the child the boot-loaded child
// book names for this conversation.
func (s *Store) legacyChildAssignmentGrant(id seam.OpaqueID) (*seam.OperatorGrantSnapshot, bool) {
	st, err := s.childStateEntry()
	if err != nil {
		return nil, false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, records := range []map[seam.OpaqueID]childOriginRecord{st.origins, st.recoveredOrigins} {
		for _, record := range records {
			if record.Admission.Child.ConversationID == id {
				return record.Admission.OperatorGrant.Clone(), true
			}
		}
	}
	return nil, false
}

// legacyDelegatedGrant reads a helper's grant from the first lines of a
// transcript written before roots named helpers: its child admission, or the
// rollover it continues. It reads at most 128 KiB and stops at the first
// message or result line.
func (f *TranscriptFiles) legacyDelegatedGrant(ctx context.Context, id seam.OpaqueID) (*seam.OperatorGrantSnapshot, bool, seam.OpaqueID, error) {
	path, transcriptID, err := f.path(string(id))
	if err != nil {
		return nil, false, "", operatorGrantTranscriptUnavailable(err)
	}
	stream, _, err := openTranscriptScanStream(path)
	if err != nil {
		return nil, false, "", operatorGrantTranscriptUnavailable(err)
	}
	defer stream.Close()
	const prefixBound = 128 << 10
	bounded := &io.LimitedReader{R: stream, N: prefixBound}
	reader := bufio.NewReaderSize(bounded, 4096)
	var firstMeta, meta ConversationMeta
	childMeta := func() bool {
		return meta.ParentID != "" && (firstMeta.TitleSource == "pending" || firstMeta.TitleSource == "explicit")
	}
	for number := 1; number <= 32; number++ {
		if err := ctx.Err(); err != nil {
			return nil, false, "", err
		}
		head, _ := reader.Peek(512)
		if kind := lineKind(head); kind == "message" || kind == "result" {
			break
		}
		raw, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, false, "", operatorGrantTranscriptUnavailable(err)
		}
		line, err := decodeTranscriptLine(raw, number, string(id), transcriptID)
		if err != nil {
			continue
		}
		switch {
		case line.Kind == factKinds && line.Fact == factMeta:
			if json.Unmarshal(line.Value, &meta) == nil && firstMeta.Revision == 0 {
				firstMeta = meta
			}
		case line.Kind == factKinds && line.Fact == factRollover:
			var rollover rolloverFact
			if json.Unmarshal(line.Value, &rollover) == nil {
				return nil, false, rollover.View.Predecessor.ConversationID, nil
			}
		case line.Kind == "admission":
			if line.Origin != nil && line.Origin.Work != nil && (line.Origin.Work.OriginKind != "wake" || line.Origin.Work.Producer.Kind == seam.DAGRunWorkProducerKind) {
				return line.OperatorGrant.Clone(), true, "", nil
			}
		}
	}
	return nil, childMeta(), "", nil
}

func operatorGrantTranscriptUnavailable(err error) error {
	return operatorGrantReadUnavailable("conversation_grant_transcript_unavailable",
		"Gormlin couldn't read the saved conversation transcript. No message was sent. Try again.", err)
}

func operatorGrantReadUnavailable(kind, message string, err error) error {
	cause, _ := diag.RedactOperatorSummary(err.Error())
	return seam.TypedError{Code: seam.CodePolicyUnavailable, Phase: seam.PhaseValidation,
		Retryability: seam.RetryExplicitPolicyOnly, Fallback: seam.FallbackNever, Resumption: seam.ResumptionManual,
		Presentation: seam.PresentationOperatorAttention, Message: message,
		UnderlyingCause: seam.UnderlyingCause{Source: "conversation.operator_grant", Type: kind, Message: cause}}
}
