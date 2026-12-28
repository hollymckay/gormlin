package bridge

import (
	"encoding/json"
	"sync"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// onceCommands are the commands a page sends again, with the same command ID, when its connection dropped before the
// answer came (frontend/src/bridge/acrossDrops.ts).
var onceCommands = map[string]bool{
	SchemaConfigApply: true, SchemaProviderAccountUpdate: true, SchemaProviderAccountSignIn: true,
	seam.ProviderRouteEnrollmentSchema: true, seam.OnboardingAPIKeySchema: true, seam.SchemaDiscordAdminApply: true,
	SchemaStorage: true, SchemaRoutePools: true, SchemaSecureBrowsing: true, seam.HeartbeatControlSchema: true,
	SchemaPalaceMemoryMutate: true, SchemaPalaceDatabaseCreate: true,
}

// commandCalls runs each of onceCommands once. The same command sent again, on the page's next connection, gets the
// first one's answer: at once, or when it comes. A sign-in that still waits for the person so goes on in the browser
// page it already opened. The answers stay until the app ends, one for each thing a person pressed, and without the one
// large body they can have (withoutContent). It hangs on Lanes, which every page of the app shares.
type commandCalls struct {
	mu      sync.Mutex
	calls   map[commandKey]*commandCall
	running map[string]*commandCall // by the correlation ID of the request that runs it
}

type commandKey struct{ schema, id string }

type commandCall struct {
	answer any // the first reply; nil while it runs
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
func (r *Router) answerRepeat(env Envelope) bool {
	lanes, key := r.lanesNow(), onceKey(env)
	if lanes == nil || key.id == "" {
		return false
	}
	c := &lanes.commands
	c.mu.Lock()
	call := c.calls[key]
	if call == nil {
		if c.calls == nil {
			c.calls, c.running = map[commandKey]*commandCall{}, map[string]*commandCall{}
		}
		call = &commandCall{}
		c.calls[key], c.running[env.CorrelationID] = call, call
		c.mu.Unlock()
		return false
	}
	answer := call.answer
	if answer == nil {
		call.waiting = &waitingRequest{router: r, corr: env.CorrelationID}
	}
	c.mu.Unlock()
	if answer != nil {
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
	call.answer, call.waiting = withoutContent(payload), nil
	c.mu.Unlock()
	if waiting != nil {
		waiting.router.post(kind, answerFor(payload, waiting.corr), waiting.corr)
	}
}

// withoutContent is a reply without the text of the memory it saved: up to 8 MiB, which the page that sent it still has
// (frontend/src/bridge/palaceClient.ts puts it back).
func withoutContent(payload any) any {
	reply, ok := payload.(outboundPayload)
	if !ok {
		return payload
	}
	if receipt, ok := reply.Inner.(seam.PalaceMemoryReceipt); ok {
		receipt.Memory.Content = ""
		reply.Inner = receipt
	}
	return reply
}

// alreadyDone reports whether the command a cancel names had ended well before the cancel came.
func (l *Lanes) alreadyDone(id seam.OpaqueID) bool {
	c := &l.commands
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, schema := range []string{seam.ProviderRouteEnrollmentSchema, SchemaProviderAccountSignIn, seam.OnboardingAPIKeySchema} {
		if call := c.calls[commandKey{schema, string(id)}]; call != nil {
			reply, done := call.answer.(outboundPayload)
			if connect, ok := reply.Inner.(seam.APIKeyConnectReply); ok {
				return connect.Status == "connected" // a key the provider refused is an answer too
			}
			return done
		}
	}
	return false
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
