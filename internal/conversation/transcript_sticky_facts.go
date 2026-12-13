package conversation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// stickyFacts are the facts whose last value is part of what a conversation
// is now: its title, its model choice, its native session, its plan, its wake
// sequence. A read stops at the context floor (transcript_window.go), so a
// compaction boundary carries their last values past itself: right after the
// floor is written, each one is written again with the value it has, and
// factStickyCarried says the floor is covered.
var stickyFacts = []string{factMeta, modelChoiceFactName, factNativeSession, FactPlan, FactPlanReturn, wakeSequenceFact}

// factStickyCarried marks that the sticky facts written before a context
// floor were written again after it.
const factStickyCarried = "sticky_facts_carried"

type stickyCarriedFact struct {
	CoveredGeneration int64     `json:"covered_generation"`
	At                time.Time `json:"at"`
}

// carryStickyFacts writes, after a context floor covering covered, the last
// value of each sticky fact in the read window, then the marker.
func (f *TranscriptFiles) carryStickyFacts(ctx context.Context, conversationID string, covered int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	defer f.lockConv(conversationID, "carry_sticky_facts")()
	state, _, _, err := f.state(conversationID)
	if err != nil {
		return err
	}
	values := map[string]json.RawMessage{}
	for i := len(state.ordered) - 1; i >= 0; i-- {
		line := state.ordered[i]
		if line.Kind != factKinds || !isStickyFact(line.Fact) {
			continue
		}
		if _, seen := values[line.Fact]; !seen {
			values[line.Fact] = line.Value
		}
	}
	return f.writeCarriedFactsHeld(conversationID, state, values, covered, "floor")
}

// writeCarriedFactsHeld appends the carried values and the marker. The caller
// holds the conversation's lock.
func (f *TranscriptFiles) writeCarriedFactsHeld(conversationID string, state *transcriptFileState, values map[string]json.RawMessage, covered int64, why string) error {
	now := time.Now().UTC()
	for _, name := range stickyFacts {
		raw, ok := values[name]
		if !ok {
			continue
		}
		if _, err := f.appendLineHeld(conversationID, transcriptFileLine{EntryID: newUUID(), Kind: factKinds, Fact: name, At: now,
			Value: append(json.RawMessage(nil), raw...)}, state); err != nil {
			return err
		}
	}
	marker, err := json.Marshal(stickyCarriedFact{CoveredGeneration: covered, At: now})
	if err != nil {
		return err
	}
	if _, err := f.appendLineHeld(conversationID, transcriptFileLine{EntryID: newUUID(), Kind: factKinds, Fact: factStickyCarried, At: now, Value: marker}, state); err != nil {
		return err
	}
	slog.Default().Info("conversation sticky facts carried past the context floor", "module", string(seam.ModuleConversation),
		"conversation_id", conversationID, "covered_generation", covered, "facts", len(values), "why", why)
	return nil
}

func isStickyFact(name string) bool {
	for _, sticky := range stickyFacts {
		if name == sticky {
			return true
		}
	}
	return false
}

// olderFloorFacts are the sticky facts the one-time step looks for: the
// title and the model choice, the two a chat shows and sends with.
var olderFloorFacts = []string{factMeta, modelChoiceFactName}

// olderFloorReadBytes bounds the one-time read-back; a value written further
// back than this before the floor is not carried.
const olderFloorReadBytes = 64 << 20

// carryOlderStickyFactsHeld is the one-time step for a conversation whose
// context floor was written before floors carried the sticky facts: it reads
// back from before (the oldest line of the read window), at most
// olderFloorReadBytes, for the newest title and model choice the window does
// not hold, writes them after the floor, and writes the marker so it never
// runs again for this floor. Only fact lines are decoded. The caller holds
// the conversation's lock.
func (f *TranscriptFiles) carryOlderStickyFactsHeld(conversationID, path string, state *transcriptFileState, floor, before int64) error {
	began := time.Now()
	need := map[string]bool{}
	for _, name := range olderFloorFacts {
		need[name] = true
	}
	for _, line := range state.ordered {
		if line.Kind == factKinds {
			delete(need, line.Fact)
		}
	}
	values := map[string]json.RawMessage{}
	var read int64
	if len(need) > 0 {
		var err error
		read, err = scanFactsBackward(path, before, olderFloorReadBytes, func(name string, value json.RawMessage) bool {
			if need[name] {
				values[name] = value
				delete(need, name)
			}
			return len(need) > 0
		})
		if err != nil {
			return err
		}
	}
	slog.Default().Info("conversation sticky facts read back once past the context floor", "module", string(seam.ModuleConversation),
		"conversation_id", conversationID, "covered_generation", floor, "found", len(values), "not_found", len(need), "bytes_read", read,
		"read_limit", olderFloorReadBytes, "elapsed_ms", time.Since(began).Milliseconds(),
		"effect", "what was found is written after the floor with a marker, so this read is not repeated")
	return f.writeCarriedFactsHeld(conversationID, state, values, floor, "one_time_older_floor")
}

var factKindMarker = []byte(`"kind":"fact"`)

// scanFactsBackward reads the plain file at path backward from before, at
// most limit bytes, and calls found with the name and value of each fact line,
// newest first, until found returns false. Lines that are not facts are
// recognised from their first bytes and not decoded.
func scanFactsBackward(path string, before, limit int64, found func(name string, value json.RawMessage) bool) (int64, error) {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer file.Close()
	var read int64
	var carry []byte
	for cursor := before; cursor > 0 && read < limit; {
		start := max(cursor-historyChunkBytes, 0)
		buf := make([]byte, cursor-start)
		n, readErr := file.ReadAt(buf, start)
		read += int64(n)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return read, readErr
		}
		cursor = start
		data := append(buf, carry...)
		carry = nil
		for e := len(data); e > 0; {
			i := bytes.LastIndexByte(data[:e-1], '\n')
			if i < 0 && start > 0 {
				carry = append([]byte(nil), data[:e]...)
				break
			}
			raw := data[i+1 : e]
			e = i + 1
			head := raw[:min(len(raw), 512)]
			if !bytes.Contains(head, factKindMarker) {
				continue
			}
			var line struct {
				Kind  string          `json:"kind"`
				Fact  string          `json:"fact"`
				Value json.RawMessage `json:"value"`
			}
			if json.Unmarshal(bytes.TrimSpace(raw), &line) != nil || line.Kind != factKinds {
				continue
			}
			if !found(line.Fact, line.Value) {
				return read, nil
			}
		}
	}
	return read, nil
}
