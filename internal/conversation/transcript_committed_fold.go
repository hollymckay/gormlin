package conversation

import (
	"encoding/json"
	"time"
)

// committedFold is projectCommitted taken one line at a time: a result line
// commits the message pair of its operation, and a head fact moves the head.
// It reads a window as readily as a whole file (transcript_window.go): the
// first pair it sees can be any generation, and a line it cannot use is
// passed over. Nothing it reads is refused, so err stays nil; the field is
// kept for the readers that still look at it.
type committedFold struct {
	conversationID string
	p              committedTranscript
	bodies         transcriptBodyIndex
	seen           int            // lines folded
	pairLines      []int          // publication line for each committed pair
	pairByOp       map[string]int // operation id to publication line
	// lastTurn is the newest turn line folded: a result, an admission, or a
	// message a result committed (Activity).
	lastTurn time.Time
	err      error
}

func newCommittedFold(conversationID string) *committedFold {
	return &committedFold{conversationID: conversationID, p: committedTranscript{entries: map[string]bool{}}, pairByOp: make(map[string]int),
		bodies: transcriptBodyIndex{assistants: map[string][]transcriptFileLine{}, users: map[int64][]transcriptFileLine{}, byMessageID: map[string][]transcriptFileLine{}}}
}

func (f *committedFold) add(line transcriptFileLine) error {
	f.seen++
	f.step(line)
	return nil
}

func (f *committedFold) noteTurn(at time.Time) {
	if at.After(f.lastTurn) {
		f.lastTurn = at
	}
}

// commit puts a pair at its generation. A pair for a generation already
// committed replaces it when it is the newest one (a retried turn); an older
// generation arriving late is passed over.
func (f *committedFold) commit(head Head, pair [2]transcriptFileLine) {
	p := &f.p
	if p.entries[pair[0].EntryID] && p.entries[pair[1].EntryID] {
		return
	}
	switch {
	case head.Generation > p.generation():
		p.heads = append(p.heads, head)
		p.lines = append(p.lines, pair[0], pair[1])
		f.pairLines = append(f.pairLines, f.seen)
	case head.Generation == p.generation() && len(p.lines) >= 2:
		last := len(p.lines) - 2
		delete(p.entries, p.lines[last].EntryID)
		delete(p.entries, p.lines[last+1].EntryID)
		p.heads[len(p.heads)-1] = head
		p.lines[last], p.lines[last+1] = pair[0], pair[1]
		f.pairLines[len(f.pairLines)-1] = f.seen
	default:
		return
	}
	p.entries[pair[0].EntryID], p.entries[pair[1].EntryID] = true, true
	if operation := pair[1].OperationID; operation != "" {
		f.pairByOp[operation] = f.seen
	}
	f.noteTurn(pair[0].At)
	f.noteTurn(pair[1].At)
}

func (f *committedFold) step(line transcriptFileLine) {
	conversationID, p, bodies := f.conversationID, &f.p, f.bodies
	switch {
	case line.Kind == "message":
		if line.Role == "assistant" {
			bodies.assistants[line.OperationID] = append(bodies.assistants[line.OperationID], line)
			bodies.byMessageID[line.Message.MessageID] = append(bodies.byMessageID[line.Message.MessageID], line)
		} else {
			bodies.users[line.ConversationGeneration] = append(bodies.users[line.ConversationGeneration], line)
		}
	case line.Kind == "admission":
		f.noteTurn(line.At)
	case line.Kind == "result":
		f.noteTurn(line.At)
		var r commitCoordinates
		if json.Unmarshal(line.Result, &r) != nil || r.HeadID == "" {
			return
		}
		if r.Generation == nil && line.ConversationGeneration != 0 {
			generation := line.ConversationGeneration
			r.Generation = &generation
		}
		if pair, found := resultPair(bodies, line, r); found {
			f.commit(makeHead(conversationID, r.HeadID, pair[1].ConversationGeneration, pair[1].Message.MessageID, line.At), pair)
		} else if len(p.heads) == 0 && (r.Generation == nil || *r.Generation == 0) {
			p.heads = append(p.heads, makeHead(conversationID, r.HeadID, 0, "", line.At))
		}
	case line.Kind == factKinds && line.Fact == factHead:
		var head Head
		if json.Unmarshal(line.Value, &head) != nil || head.HeadID == "" || head.Generation < 0 {
			return
		}
		if head.ConversationID == "" {
			head.ConversationID = conversationID
		}
		if head.Generation == 0 {
			if len(p.heads) == 0 {
				p.heads = append(p.heads, head)
			}
			return
		}
		// Result-derived heads win even when the trailing head fact was never
		// written. An old fact does not move a newer head backward.
		if head.Generation <= p.generation() {
			return
		}
		if pair, found := headPair(bodies, head); found {
			f.commit(head, pair)
			return
		}
		p.heads = append(p.heads, head) // its pair is older than the window
	}
}

// committedOf is the state's projection folded through its last line. The
// caller holds the transcript lock, under which lines are only appended.
func (s *transcriptFileState) committedOf(conversationID string) *committedFold {
	if s.committed == nil || s.committed.conversationID != conversationID || s.committed.seen > len(s.ordered) {
		s.committed = newCommittedFold(conversationID)
	}
	for s.committed.seen < len(s.ordered) {
		s.committed.add(s.ordered[s.committed.seen])
	}
	return s.committed
}

// keptCommitted is the state's kept projection; only lines appended since
// the last read are folded.
func keptCommitted(state *transcriptFileState, conversationID string) (committedTranscript, error) {
	fold := state.committedOf(conversationID)
	return fold.p, nil
}
