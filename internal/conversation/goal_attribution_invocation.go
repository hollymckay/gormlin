package conversation

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// goalChildInvocation is the operation of the first admission in the child
// conversation's read window whose work origin is the child admission's.
func (f *TranscriptFiles) goalChildInvocation(ctx context.Context, child seam.ChildAdmission) (seam.OpaqueID, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	conversationID := string(child.Child.ConversationID)
	defer f.lockConv(conversationID, "goal_child_invocation")()
	state, _, _, err := f.state(conversationID)
	if err != nil {
		return "", err
	}
	for _, line := range state.ordered {
		if line.Kind != "admission" || line.Origin == nil || line.Origin.Work == nil || line.Origin.Work.WorkOriginID != child.WorkOriginID {
			continue
		}
		var accepted seam.Accepted
		if json.Unmarshal(line.Accepted, &accepted) == nil && accepted.OperationID != "" {
			return accepted.OperationID, nil
		}
	}
	return "", producerUnavailable("goal_child_invocation_not_retained")
}

// lineKind is the "kind" an encoded transcript line states in its envelope,
// read without decoding the line: the envelope is written before any body, so
// the key is in the first few hundred bytes. "" means it was not found there.
func lineKind(line []byte) string {
	head := line[:min(len(line), 512)]
	const key = `"kind":"`
	at := bytes.Index(head, []byte(key))
	if at < 0 {
		return ""
	}
	rest := head[at+len(key):]
	end := bytes.IndexByte(rest, '"')
	if end < 0 {
		return ""
	}
	return string(rest[:end])
}
