package conversation

import (
	"encoding/json"
	"sync"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// workCommandIndex says, for one transcript folder, which conversations hold
// an admission line or a work decision of a command id, or the result line of
// an operation id. It is learned from what this process reads and writes: the
// lines of every read window it loads (noteWindowLines) and every line it
// appends (noteWorkCommandLine). Nothing reads a transcript to build it, so a
// command or operation from before this start, in a conversation not opened
// since, is not in it, and a lookup reads it as new.
type workCommandIndex struct {
	mu    sync.Mutex
	byKey map[indexKey][]string // command or operation id -> conversations whose lines name it
}

// indexKey is a work command id (admission or decision) or, with operation
// set, an operation id (terminal result).
type indexKey struct {
	operation bool
	id        seam.OpaqueID
}

var workCommandIndexes sync.Map // summaryBookKey(active root) -> *workCommandIndex

func workCommandIndexFor(files *TranscriptFiles) *workCommandIndex {
	root := files.root
	if files.placementRoot != "" {
		root = files.placementRoot
	}
	key := summaryBookKey(root)
	if value, ok := workCommandIndexes.Load(key); ok {
		return value.(*workCommandIndex)
	}
	value, _ := workCommandIndexes.LoadOrStore(key, &workCommandIndex{byKey: map[indexKey][]string{}})
	return value.(*workCommandIndex)
}

// StartWorkCommandIndex is kept for the boot sequence; the index needs no
// build.
func (s *Store) StartWorkCommandIndex() {}

// names lists the conversations whose lines named key, oldest first.
func (x *workCommandIndex) names(key indexKey) []string {
	x.mu.Lock()
	defer x.mu.Unlock()
	return append([]string(nil), x.byKey[key]...)
}

func (x *workCommandIndex) add(key indexKey, conversation string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, known := range x.byKey[key] {
		if known == conversation {
			return
		}
	}
	x.byKey[key] = append(x.byKey[key], conversation)
}

// forget drops a deleted transcript. It is called after the file is gone.
func (x *workCommandIndex) forget(conversation string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	for key, conversations := range x.byKey {
		for i, known := range conversations {
			if known == conversation {
				conversations = append(conversations[:i:i], conversations[i+1:]...)
				break
			}
		}
		if len(conversations) == 0 {
			delete(x.byKey, key)
		} else {
			x.byKey[key] = conversations
		}
	}
}

// noteWorkCommandLine indexes a line appendLineLocked is writing and returns
// the command id it indexed ("" when the line names none).
func noteWorkCommandLine(f *TranscriptFiles, conversation string, line transcriptFileLine) seam.OpaqueID {
	key, ok := workCommandKey(line)
	if !ok {
		return ""
	}
	workCommandIndexFor(f).add(key, conversation)
	if key.operation {
		return ""
	}
	return key.id
}

// noteWindowLines indexes the lines of a read window just loaded.
func noteWindowLines(f *TranscriptFiles, conversation string, state *transcriptFileState) {
	x := workCommandIndexFor(f)
	for _, line := range state.ordered {
		if key, ok := workCommandKey(line); ok {
			x.add(key, conversation)
		}
	}
}

// workCommandKey is what a line names: the operation of a result line, the
// command of an admission line or of a work decision fact.
func workCommandKey(line transcriptFileLine) (indexKey, bool) {
	var command seam.OpaqueID
	switch {
	case line.Kind == "result":
		return indexKey{operation: true, id: seam.OpaqueID(line.OperationID)}, line.OperationID != ""
	case line.Kind == "admission":
		command, _ = admissionCommandID(line.Accepted)
	case line.Kind == factKinds && line.Fact == workDecisionFact:
		command, _ = decisionCommandID(line.Value)
	}
	return indexKey{id: command}, command != ""
}

// admissionCommandID is the command_id of an admission line's accepted payload.
func admissionCommandID(accepted json.RawMessage) (seam.OpaqueID, error) {
	var value struct {
		CommandID seam.OpaqueID `json:"command_id"`
	}
	err := json.Unmarshal(accepted, &value)
	return value.CommandID, err
}

// decisionCommandID is decision.command.command_id of a work decision fact.
func decisionCommandID(value json.RawMessage) (seam.OpaqueID, error) {
	var decision struct {
		Decision struct {
			Command struct {
				CommandID seam.OpaqueID `json:"command_id"`
			} `json:"command"`
		} `json:"decision"`
	}
	err := json.Unmarshal(value, &decision)
	return decision.Decision.Command.CommandID, err
}
