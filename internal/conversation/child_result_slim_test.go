package conversation

import (
	"context"
	"encoding/json"
	"fmt"

	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// slimRun is a long worker run: 60 tool calls with their results and a line of
// commentary between them, then the final answer.
func slimRun() seam.Content {
	var blocks []seam.ContentBlock
	for i := 0; i < 60; i++ {
		blocks = append(blocks,
			seam.ContentBlock{Type: seam.ContentBlockText, Text: fmt.Sprintf("step %d: %s", i, strings.Repeat("thinking ", 40))},
			seam.ContentBlock{Type: seam.ContentBlockToolUse, Text: strings.Repeat("c", 200)},
			seam.ContentBlock{Type: seam.ContentBlockToolResult, Text: strings.Repeat("r", 600)})
	}
	return seam.Content{Blocks: append(blocks, seam.ContentBlock{Type: seam.ContentBlockText, Text: "All done: the change is in."})}
}

type slimChild struct {
	restartChild
	run, brief seam.Content
}

// admitSlimChild admits a child whose brief is big and whose transcript holds
// the committed pair of its one operation: the brief and the long run.
func (p *restartProfile) admitSlimChild(t *testing.T, ctx context.Context, producer seam.WorkProducerIdentity, withTranscript bool) slimChild {
	t.Helper()
	brief := seam.TextContent(strings.Repeat("the brief of this task. ", 800))
	child := p.admitChild(t, ctx, producer, "long run", false)
	op, conv := string(child.accepted.OperationID), string(child.admission.Child.ConversationID)
	if err := p.s.updateChildJobBody(child.admission.WorkOriginID, func(rec *childOriginRecord) { rec.Command.Input = brief }); err != nil {
		t.Fatal(err)
	}
	run := slimRun()
	generation := int64(child.admission.Child.Generation) + 1
	result := seam.Result{Envelope: seam.Envelope{SchemaVersion: seam.SchemaResult, OperationID: child.accepted.OperationID, Causal: seam.Causal{CommandID: child.command.CommandID}, CreatedAt: time.Now().UTC()},
		ConversationID: child.admission.Child.ConversationID, StandingAgentID: child.admission.Child.StandingAgentID, MessageID: child.accepted.MessageID, MessageGeneration: 1,
		ConversationHeadID: seam.OpaqueID("head-" + op), ConversationGeneration: int(generation),
		ReceiptID: child.accepted.ReceiptID, Outcome: seam.OutcomeCompleted, Response: &run}
	if !withTranscript {
		// A terminal-only observation: the result exists, the transcript never held the pair.
		result.ConversationHeadID, result.ConversationGeneration, generation = "", 0, int64(child.admission.Child.Generation)
	}
	raw, _ := json.Marshal(result)
	if withTranscript {
		for _, body := range []struct {
			role string
			c    seam.Content
		}{{"user", brief}, {"assistant", run}} {
			content, _ := encodeContent(&body.c)
			if _, _, err := p.s.transcriptFiles.AppendMessage(ctx, Message{MessageID: messageIDFor(body.role, child, op), ConversationID: conv, Content: content}, generation, body.role, op); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := p.s.transcriptFiles.AppendResult(ctx, conv, op, generation, raw, nil, nil); err != nil {
		t.Fatal(err)
	}
	return slimChild{restartChild: child, run: run, brief: brief}
}

func (p *restartProfile) childJobBody(t *testing.T, origin seam.OpaqueID) (jobfiles.Job, childOriginRecord) {
	t.Helper()
	job, _, err := p.h.Jobs.ReadRetained(string(origin))
	if err != nil {
		t.Fatal(err)
	}
	var rec childOriginRecord
	if err = json.Unmarshal(job.Body, &rec); err != nil {
		t.Fatal(err)
	}
	return job, rec
}

func messageIDFor(role string, c restartChild, op string) string {
	if role == "user" {
		return string(c.accepted.MessageID)
	}
	return "assistant-" + op
}
