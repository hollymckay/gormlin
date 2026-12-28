package bridge

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const (
	// keptAnswers bounds the answers kept for a page that sends an answered command again.
	keptAnswers = 64
	// maxCommands bounds the command IDs one run of the app remembers. Each stands for something a person pressed.
	maxCommands = 1 << 16
)

// onceCommands are the commands a page sends again, with the same command ID, when its connection dropped before the
// answer came (frontend/src/bridge/acrossDrops.ts).
var onceCommands = map[string]bool{
	SchemaConfigApply: true, SchemaProviderAccountUpdate: true, SchemaProviderAccountSignIn: true,
	seam.ProviderRouteEnrollmentSchema: true, seam.OnboardingAPIKeySchema: true, seam.SchemaDiscordAdminApply: true,
	SchemaStorage: true, SchemaRoutePools: true, SchemaSecureBrowsing: true, seam.HeartbeatControlSchema: true,
	SchemaPalaceMemoryMutate: true, SchemaPalaceDatabaseCreate: true,
}

// commandCalls runs each of onceCommands once in the life of the app. The same command sent again, on the page's next
// connection, gets the first one's answer: at once, or when it comes. A sign-in that still waits for the person so goes
// on in the browser page it already opened. An answer that is no longer kept is never replaced by a second run: the
// command is refused as too old. It hangs on Lanes, which every page of the app shares.
type commandCalls struct {
	mu       sync.Mutex
	calls    map[commandKey]*commandCall
	running  map[string]*commandCall // by the correlation ID of the request that runs it
	answered []*commandCall          // oldest first, at most keptAnswers
}

type commandKey struct{ schema, id string }

type commandCall struct {
	done   bool
	answer any // the first reply; nil while it runs, and once it is no longer kept
	// waiting is the last request that sent the command again while it ran. An earlier one came over a connection that
	// has ended since, so one is enough, and no goroutine waits.
	waiting *waitingRequest
}

type waitingRequest struct {
	router *Router
	corr   string
}

// onceKey names the command env carries, or is empty when env may run any number of times. A cancel names the command
// it cancels, not itself.
func onceKey(env Envelope) commandKey {
	if env.Kind != KindCommand || !onceCommands[env.SchemaVersion] {
		return commandKey{}
	}
	type identity struct {
		CommandID string `json:"command_id"`
	}
	var head struct {
		identity
		Action                          string
		Create, Update, Delete, Release identity // the heartbeat control keeps the ID in its body
	}
	_ = json.Unmarshal(env.Payload, &head) // a malformed payload has no ID; its route refuses it
	if head.Action == "cancel" {
		return commandKey{}
	}
	for _, id := range []string{head.CommandID, head.Create.CommandID, head.Update.CommandID, head.Delete.CommandID, head.Release.CommandID} {
		if id != "" {
			return commandKey{schema: env.SchemaVersion, id: id}
		}
	}
	return commandKey{}
}

// answerRepeat reports whether env is a command that came before; it then has its answer, or will get it. A new one is
// noted, and the caller runs it.
func (r *Router) answerRepeat(env Envelope, log *slog.Logger) bool {
	lanes, key := r.lanesNow(), onceKey(env)
	if lanes == nil || key.id == "" {
		return false
	}
	c := &lanes.commands
	c.mu.Lock()
	call := c.calls[key]
	if call == nil && len(c.calls) < maxCommands {
		if c.calls == nil {
			c.calls, c.running = map[commandKey]*commandCall{}, map[string]*commandCall{}
		}
		call = &commandCall{}
		c.calls[key], c.running[env.CorrelationID] = call, call
		c.mu.Unlock()
		return false
	}
	if call != nil && !call.done {
		call.waiting = &waitingRequest{router: r, corr: env.CorrelationID}
		c.mu.Unlock()
		log.Info("bridge: command sent again", "receipt", true, "command_id", key.id, "schema", key.schema, "outcome", "waits for the first answer")
		return true
	}
	var answer any
	if call != nil {
		answer = call.answer
	}
	c.mu.Unlock()
	switch {
	case call == nil:
		r.replyError(env, seam.CodeRouteUnavailable, fmt.Sprintf("Gormlin has taken %d commands since it was started and takes no more. Restart Gormlin.", maxCommands), log)
	case answer == nil:
		r.replyError(env, seam.CodeUnsafeRetry, "Gormlin no longer has the answer to this, and did not do it a second time. Look whether it is done before you try again.", log)
	default:
		log.Info("bridge: command sent again", "receipt", true, "command_id", key.id, "schema", key.schema, "outcome", "answered")
		r.post(string(KindReply), answerFor(answer, env.CorrelationID), env.CorrelationID)
	}
	return true
}

// keepAnswer keeps the reply to a running command and gives it to the request that waits for it.
func (r *Router) keepAnswer(kind string, payload any, corr string) {
	lanes := r.lanesNow()
	if lanes == nil || kind != string(KindReply) {
		return
	}
	c := &lanes.commands
	c.mu.Lock()
	call := c.running[corr]
	if call == nil {
		c.mu.Unlock()
		return
	}
	delete(c.running, corr)
	waiting := call.waiting
	call.done, call.answer, call.waiting = true, payload, nil
	c.answered = append(c.answered, call)
	if len(c.answered) > keptAnswers {
		c.answered[0].answer = nil
		c.answered = c.answered[1:]
	}
	c.mu.Unlock()
	if waiting != nil {
		waiting.router.post(kind, answerFor(payload, waiting.corr), waiting.corr)
	}
}

// answerFor is a kept reply addressed to another request.
func answerFor(payload any, corr string) any {
	switch reply := payload.(type) {
	case outboundPayload:
		reply.CorrelationID = corr
		return reply
	case errorPayload:
		reply.CorrelationID, reply.Payload.CorrelationID = corr, corr
		return reply
	}
	return payload
}
