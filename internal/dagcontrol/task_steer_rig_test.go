package dagcontrol_test

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
	"github.com/jeffpierce/gormlin/internal/tools/daghold"
	"github.com/jeffpierce/gormlin/internal/tools/workercontrol"
)

// steer queues what someone types to the worker of a task.
func (r *turnRig) steer(key, text string) {
	r.t.Helper()
	if _, err := r.messages.SubmitInbox(r.ctx, seam.InboxSubmit{AttachmentCoordinate: r.worker(key), ItemID: seam.NewOpaqueID(), Content: seam.TextContent(text), Mode: "accumulate"}); err != nil {
		r.t.Fatal(err)
	}
}

// steerReply is what the steering agent's tool call returned.
type steerReply struct {
	CommandID   seam.OpaqueID `json:"command_id"`
	Disposition string        `json:"disposition"`
	Command     *struct {
		State         string              `json:"state"`
		Reason        string              `json:"reason"`
		WithdrawnHold *seam.WithdrawnHold `json:"withdrawn_hold"`
		MovedJobIDs   []seam.OpaqueID     `json:"moved_job_ids"`
		SteerDelivery *struct {
			Boundary string `json:"boundary"`
		} `json:"steer_delivery"`
	} `json:"command"`
	Error *struct {
		Message               string `json:"message"`
		Cause                 string `json:"cause"`
		PossibleControlEffect bool   `json:"possible_control_effect"`
	} `json:"error"`
}

// steerRig is a turnRig whose parent chat steers its workers with the real
// worker_control tool, and whose workers can run a command that never ends.
type steerRig struct {
	*turnRig
	mu      sync.Mutex
	replies map[string]steerReply
	running int
}

func openSteerRig(t testing.TB, root string, script map[string][]reply, options ...rigOption) *steerRig {
	t.Helper()
	s := &steerRig{replies: map[string]steerReply{}}
	object := json.RawMessage(`{"type":"object"}`)
	s.turnRig = openTurnRig(t, root, script, append(options, func(r *turnRig) {
		r.tier = seam.PermissionTierFull
		r.tools = append(r.tools, func(registry *tools.Registry) {
			registry.RegisterRich(tools.ToolDefinition{Name: "run_command", Description: "test tool", InputSchema: object}, func(ctx context.Context, _ tools.ToolCall) (tools.ToolResult, error) {
				s.mu.Lock()
				s.running++
				s.mu.Unlock()
				<-ctx.Done()
				return tools.ToolResult{}, ctx.Err()
			})
			registry.RegisterOperatorWait(daghold.Definition(), func(ctx context.Context, call tools.ToolCall) (tools.ToolResult, error) {
				return daghold.Handler(r.service)(ctx, call)
			})
			registry.RegisterRich(workercontrol.Definition(), func(ctx context.Context, call tools.ToolCall) (tools.ToolResult, error) {
				out, err := workercontrol.Handler(r.messages)(ctx, call)
				var asked struct{ Text, CommandID string }
				_ = json.Unmarshal(call.Arguments, &asked)
				var got steerReply
				if err == nil {
					err = json.Unmarshal([]byte(out.Content), &got)
				}
				if err != nil {
					t.Errorf("worker_control: %v", err)
				}
				s.mu.Lock()
				s.replies[asked.Text] = got
				s.mu.Unlock()
				return out, err
			})
		})
	})...)
	return s
}

func (s *steerRig) commandRuns() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running > 0
}

// operation is the worker operation the parent knows from the run.
func (s *steerRig) operation(id seam.OpaqueID, key string) seam.OpaqueID {
	s.t.Helper()
	s.until("an operation of "+key, func() bool {
		return s.store.Reconcile(s.ctx, id) == nil && len(s.task(id, key).Attempts) > 0 && s.task(id, key).Attempts[0].OperationID != ""
	})
	return s.task(id, key).Attempts[0].OperationID
}

func (s *steerRig) parentIdle() bool {
	return !s.conversations.OtherActiveDispatch(s.parent.ConversationID, "")
}

// agentSteers has the parent chat's agent steer an operation and returns what
// its tool call answered. The parent must be between two turns: a running one
// takes the message at a tool round and answers it with the reply that carries
// the call.
func (s *steerRig) agentSteers(operation seam.OpaqueID, text string) steerReply {
	s.t.Helper()
	s.until("the parent's last turn to end", s.parentIdle)
	args, _ := json.Marshal(map[string]string{"action": "steer", "operation_id": string(operation), "text": text})
	s.provider.mu.Lock()
	s.provider.script[""] = append(s.provider.script[""], reply{calls: []seam.ToolCall{call("worker_control", string(args))}}, reply{text: "Sent."})
	s.provider.mu.Unlock()
	if _, err := s.messages.SubmitInbox(s.ctx, seam.InboxSubmit{AttachmentCoordinate: s.parent, ItemID: seam.NewOpaqueID(), Content: seam.TextContent("Correct the worker."), Mode: "accumulate", RouteModel: &s.route.RouteModelIntent}); err != nil {
		s.t.Fatal(err)
	}
	var got steerReply
	s.until("the steer's reply", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		found := false
		got, found = s.replies[text]
		return found
	})
	return got
}

func (s *steerRig) wantCut(got steerReply) {
	s.t.Helper()
	if got.Error != nil || got.Command == nil || got.Disposition != seam.LiveDispositionCut || got.Command.SteerDelivery == nil || got.Command.SteerDelivery.Boundary != "next_turn" {
		s.t.Fatalf("receipt = %+v, command %+v, error %+v", got, got.Command, got.Error)
	}
}

// steers sends a steer without a model turn of its own, so the steering chat
// does not wait for the same account as the workers.
func (s *steerRig) steers(operation seam.OpaqueID, text string) seam.OpaqueID {
	s.t.Helper()
	command, err := s.messages.ControlLive(s.ctx, seam.LiveControlBegin{CommandID: seam.NewOpaqueID(), Action: seam.LiveControlSteer, Text: text,
		Actor: seam.LiveControlActor{PrincipalID: s.endpoint.PrincipalID, Endpoint: &s.endpoint}, Target: seam.LiveControlTarget{OperationID: operation}})
	if err != nil {
		s.t.Fatalf("steer %q: %v", text, err)
	}
	return command.CommandID
}

func (s *steerRig) chat(id seam.OpaqueID, key string) (conversation seam.OpaqueID) {
	s.t.Helper()
	s.until("a conversation of "+key, func() bool {
		if a := s.task(id, key).Attempts; len(a) > 0 {
			conversation = a[0].Child.ConversationID
		}
		return conversation != ""
	})
	s.provider.mu.Lock()
	s.provider.keys[conversation] = key // the brief may not be what it hears first
	s.provider.mu.Unlock()
	return conversation
}

// unsent waits until the task's turn after the given one waits to send its
// request, and returns its operation.
func (s *steerRig) unsent(id seam.OpaqueID, key string, after seam.OpaqueID) (operation seam.OpaqueID) {
	s.t.Helper()
	chat := s.chat(id, key)
	s.until("a turn of "+key+" that has not sent its request", func() bool {
		operation = s.usage.holds(chat)
		return operation != "" && operation != after
	})
	return operation
}

// wantDelivered checks the receipts of steers that reached the worker, also
// after the pass that settles what a turn left open.
func (s *steerRig) wantDelivered(conversation seam.OpaqueID, commands ...seam.OpaqueID) {
	s.t.Helper()
	if err := s.conversations.RecoverInbox(s.ctx, conversation, nil); err != nil {
		s.t.Fatal(err)
	}
	for _, id := range commands {
		command, err := s.messages.ReadLiveControl(s.ctx, seam.LiveControlActor{PrincipalID: s.endpoint.PrincipalID, Endpoint: &s.endpoint}, id)
		if err != nil || command.Result == nil || command.State != seam.LiveControlDelivered || !command.Result.RequestHandedOff || command.Result.NoEffect {
			s.t.Fatalf("the receipt of a delivered steer: %v, state %s, result %+v", err, command.State, command.Result)
		}
		if item, found := s.conversations.ReadInboxItem(id); !found || item.State != seam.InboxStateDelivered {
			s.t.Fatalf("the queue item of a delivered steer: found %v, %+v", found, item)
		}
	}
}

// stopAfterCut is the process that dies between the interrupted turn
// and the one that carries the steer.
func stopAfterCut(root string) {
	t := &processTB{}
	held := &heldTurns{}
	s := openSteerRig(t, root, map[string][]reply{"play": {{calls: []seam.ToolCall{call("run_command", `{}`)}}}}, func(r *turnRig) { r.turns = held })
	id := s.submit(seam.DAGTaskSpec{Key: "play"})
	s.until("the command", s.commandRuns)
	s.agentSteers(s.operation(id, "play"), "Do it the new way.")
	s.until("the gap between turns", func() bool {
		return held.wasAsked() && strings.Contains(s.logs.String(), "msg=conversation.child.wake_suppressed")
	})
	if err := s.homes.Jobs.FlushActiveSet(10 * time.Second); err != nil {
		t.Fatal(err)
	}
	os.Exit(0)
}
