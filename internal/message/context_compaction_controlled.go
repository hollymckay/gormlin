package message

import (
	"context"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// The /compact (controlled) turn is an ordinary agent turn: the model writes
// its session summary and handoff, then calls introspect compact_controlled.
// Nothing about that is visible while the model composes the arguments, so the
// host opens a live card for the turn when the slash command is accepted, and
// closes it when the handoff is recorded or the turn ends without one.

func (a *Authority) openControlledCompactionCard(ctx context.Context, job *dispatchJob, sink *sequencedSink) {
	op := job.op
	a.mu.Lock()
	slash, recorded := op.contextCompactionTrigger == "slash", op.contextRolloverID != ""
	a.mu.Unlock()
	if (!slash && job.handoff != handoffRequested) || recorded || sink == nil {
		return
	}
	card := newCompactionCard(sink, job.cmd.MessageID, "Compacting context (agent handoff)",
		"the agent is writing its session summary and handoff")
	card.tick(3*time.Second, sink.streamedSoFar)
	a.mu.Lock()
	op.compaction = card
	a.mu.Unlock()
	if card != nil {
		// Stop takes the card away at once, whether or not the handoff was recorded.
		go func() {
			select {
			case <-ctx.Done():
				a.closeControlledCompactionCard(op, true)
			case <-card.stopped():
			}
		}()
	}
	a.log.Info("message: controlled compaction awaiting agent handoff", "module", "message", "receipt", true,
		"operation_id", op.operationID, seam.LogKeyTraceID, op.traceID, "conversation_id", job.cmd.ConversationID,
		"config_revision", op.configRevision.String(), "live_card", card != nil)
}

// noteControlledCompactionRecorded runs when compact_controlled was accepted.
// The receipt says which brief shape the handoff was asked for and which of
// its headings the agent wrote; a handoff missing some is kept and warned.
func (a *Authority) noteControlledCompactionRecorded(op *opState, commandID seam.OpaqueID, handoff string) {
	a.mu.Lock()
	card := op.compaction
	a.mu.Unlock()
	card.phase("handoff recorded; this chat continues from it as soon as this turn ends")
	brief := checkBrief(handoff, handoffBriefFormat)
	a.log.Info("message: controlled compaction handoff recorded", append([]any{"module", "message", "receipt", true,
		"operation_id", op.operationID, seam.LogKeyTraceID, op.traceID, "conversation_id", op.conversationID,
		"command_id", commandID, "handoff_bytes", len(handoff), "waited_ms", waitedMS(card)}, brief.attrs()...)...)
	a.warnIncompleteBrief(brief, "controlled_handoff", "operation_id", op.operationID, "conversation_id", op.conversationID,
		"command_id", commandID)
}

func (a *Authority) closeControlledCompactionCard(op *opState, stopped bool) {
	a.mu.Lock()
	card, recorded := op.compaction, op.contextRolloverID != ""
	a.mu.Unlock()
	if card == nil || !card.isOpen() {
		return
	}
	if stopped {
		card.finish("")
		a.log.Info("message: controlled compaction stopped", "module", "message", "receipt", true,
			"operation_id", op.operationID, seam.LogKeyTraceID, op.traceID, "conversation_id", op.conversationID,
			"handoff_recorded", recorded, "waited_ms", waitedMS(card))
	} else if recorded {
		card.finish("handoff recorded; this chat continues from it")
	} else {
		card.finish("the agent ended its turn without requesting the handoff; nothing was compacted")
		a.log.Info("message: controlled compaction ended without a handoff", "module", "message", "receipt", true,
			"operation_id", op.operationID, seam.LogKeyTraceID, op.traceID, "conversation_id", op.conversationID,
			"waited_ms", waitedMS(card))
	}
}

// replaceControlledCompactionCard closes the card of an automatic handoff that did not come
// about. The summary that follows has a card of its own, and the turn goes on.
func (a *Authority) replaceControlledCompactionCard(op *opState) {
	a.mu.Lock()
	card := op.compaction
	a.mu.Unlock()
	if !card.isOpen() {
		return
	}
	card.finish("no usable handoff; Gormlin summarizes the chat itself")
	a.log.Info("message: automatic handoff replaced by a summary", "module", "message", "receipt", true,
		"operation_id", op.operationID, seam.LogKeyTraceID, op.traceID, "conversation_id", op.conversationID, "waited_ms", waitedMS(card))
}

func waitedMS(card *compactionCard) int64 {
	if card == nil {
		return 0
	}
	return time.Since(card.started).Milliseconds()
}

// logControlledCompactionFinished is the receipt of the host's own handoff
// step, which runs after the operation ends: the chat continuing in place, or
// a work invocation's successor conversation.
func (a *Authority) logControlledCompactionFinished(op *opState, started time.Time, results []seam.ContextRollover, err error) {
	for _, r := range results {
		successor := ""
		if r.Successor != nil {
			successor = string(r.Successor.ConversationID)
		}
		// The brief that now stands in for the history: the agent's handoff,
		// else the committed bootstrap that embeds it; unchecked when neither
		// came back (null heading lists, never "none missing").
		brief, text := briefShape{format: handoffBriefFormat}, r.PreparedHandoff
		if text == "" {
			text = r.Bootstrap
		}
		if text != "" {
			brief = checkBrief(text, handoffBriefFormat)
		}
		a.log.Info("message: controlled compaction finished", append([]any{"module", "message", "receipt", true,
			"operation_id", op.operationID, seam.LogKeyTraceID, op.traceID, "conversation_id", op.conversationID,
			"command_id", r.CommandID, "phase", r.Phase, "in_place", successor == "", "successor_conversation_id", successor,
			"handoff_memory", r.HandoffMemoryRef, "outcome", fmt.Sprintf("%t", r.Phase == "committed"), "cause", r.Cause,
			"duration_ms", time.Since(started).Milliseconds()}, brief.attrs()...)...)
	}
	if len(results) == 0 && err == nil {
		a.log.Info("message: controlled compaction finished", "module", "message", "receipt", true,
			"operation_id", op.operationID, seam.LogKeyTraceID, op.traceID, "conversation_id", op.conversationID,
			"outcome", "false", "cause", "no rollover result returned", "duration_ms", time.Since(started).Milliseconds())
	}
}
