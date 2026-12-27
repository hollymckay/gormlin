package actionlog

import (
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Retained frames are in-process only: they end when Gormlin exits. The
// bounds keep a long session from growing without limit.
const (
	maxFramesPerConversation = 2000
	maxConversations         = 64
)

type frame struct {
	seq     int64
	op      string
	created time.Time
	event   seam.StreamEvent // without the result it completed with
	result  *heldResult      // a completion's result; nil when it had none
}

type conversationFrames struct {
	base   int64 // The first sequence of this generation survives frame trimming.
	frames []frame
}

// Recorder retains each conversation's recent tool.started and tool.completed
// stream frames, with the state of the operation that produced them.
type Recorder struct {
	mu      sync.Mutex
	last    int64
	convs   map[string]*conversationFrames
	order   []string // conversations, oldest first
	opConv  map[string]string
	opState map[string]string
}

func NewRecorder() *Recorder {
	return &Recorder{convs: map[string]*conversationFrames{}, opConv: map[string]string{}, opState: map[string]string{}}
}

// Default is the recorder the recent_actions tool reads. The stream path that
// publishes tool frames feeds it through Record and EndOperation.
var Default = NewRecorder()

// Record retains one stream frame of an operation. Frames other than tool
// start/completion are ignored.
func (r *Recorder) Record(conversationID, operationID string, event seam.StreamEvent) {
	if conversationID == "" || operationID == "" {
		return
	}
	if event.EventType != seam.StreamToolStarted && event.EventType != seam.StreamToolCompleted {
		return
	}
	if event.ToolEvent != nil && event.ToolEvent.Status {
		if event.EventType == seam.StreamToolStarted {
			slog.Debug("actionlog: host status excluded", "module", "actionlog", "conversation_id", conversationID,
				"operation_id", operationID, "tool_call_id", event.ToolEvent.ToolCallID, "effect", "status_not_a_tool_action")
		}
		return
	}
	held, result := holdEvent(event)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.last == math.MaxInt64 {
		return // Never wrap into a previously issued reference.
	}
	r.last++
	c := r.convs[conversationID]
	if c == nil {
		if len(r.order) >= maxConversations {
			evicted := r.order[0]
			r.order = r.order[1:]
			delete(r.convs, evicted)
			for op, conv := range r.opConv {
				if conv == evicted {
					delete(r.opConv, op)
					delete(r.opState, op)
				}
			}
			slog.Debug("action frames evicted", "module", "actionlog", "conversation_id", evicted, "decision", "conversation_bound")
		}
		c = &conversationFrames{base: r.last}
		r.convs[conversationID] = c
		r.order = append(r.order, conversationID)
	}
	c.frames = append(c.frames, frame{seq: r.last, op: operationID, created: time.Now().UTC(), event: held, result: result})
	if len(c.frames) > maxFramesPerConversation {
		c.frames = append([]frame(nil), c.frames[len(c.frames)-maxFramesPerConversation:]...)
	}
	r.opConv[operationID] = conversationID
	if _, ok := r.opState[operationID]; !ok {
		r.opState[operationID] = "running"
	}
}

// EndOperation records how the operation's turn ended (completed, failed,
// cancelled), so a call without a completion frame can be read in context.
func (r *Recorder) EndOperation(operationID, state string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.opConv[operationID]; ok {
		r.opState[operationID] = state
	}
}

// conversationOf names the conversation the calling operation belongs to.
func (r *Recorder) conversationOf(operationID string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.opConv[operationID]
	return c, ok
}

// snapshot copies frames and operation states with their generation's first sequence.
func (r *Recorder) snapshot(conversationID string) ([]frame, map[string]string, int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.convs[conversationID]
	if c == nil {
		return nil, nil, 0
	}
	states := map[string]string{}
	for _, f := range c.frames {
		states[f.op] = r.opState[f.op]
	}
	return append([]frame(nil), c.frames...), states, c.base
}
