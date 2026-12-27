package cef

import (
	"context"
	"encoding/json"
	"regexp"
	"strconv"
	"sync"
	"time"
)

type webAuthnKey struct {
	h          *webAuthnHook
	unique, id string
}

type webAuthnPending struct {
	key    webAuthnKey
	ctx    context.Context
	cancel context.CancelCauseFunc
	done   chan struct{}
	stage  string
	loader string
}

type webAuthnNavigation struct {
	ParentID string `json:"parentId"`
	LoaderID string `json:"loaderId"`
}

// The frame-tree reply and a navigation can arrive in either order; mu protects the first loader seen.
func (p *webAuthnPending) track(loader string) {
	if p.loader != "" && p.loader != loader {
		p.cancel(webAuthnFault("document_lost"))
	}
	p.loader = loader
}

func (h *webAuthnHook) checkEntry(p *webAuthnPending, caller webAuthnContext, root webAuthnRoot) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	p.track(root.loaderID)
	if caller.origin != root.securityOrigin {
		return "origin_changed"
	}
	return ""
}

// Context events under mu cover queued requests as well as the slot owner.
func (h *webAuthnHook) lost(id *int, frame *webAuthnNavigation) {
	if frame != nil && (frame.ParentID != "" || frame.LoaderID == "") {
		return
	}
	webAuthnLive.Range(func(key, value any) bool {
		k := key.(webAuthnKey)
		if k.h == h && (id == nil || h.contexts[*id].uniqueID == k.unique) {
			p := value.(*webAuthnPending)
			if frame == nil {
				p.cancel(webAuthnFault("document_lost"))
			} else {
				p.track(frame.LoaderID)
			}
		}
		return true
	})
}

func (h *webAuthnHook) busyCause() string {
	if h.ctx.Err() != nil {
		return "helper_closed"
	}
	return "busy"
}

func webAuthnDelivered(raw json.RawMessage) bool {
	var reply struct{ Result struct{ Value bool } }
	return json.Unmarshal(raw, &reply) == nil && reply.Result.Value
}

// Each hook's mu orders registration, cancellation and release; different pages have independent locks.
var webAuthnLive, webAuthnOwners sync.Map
var webAuthnAbort = regexp.MustCompile(`^abort:[1-9][0-9]{0,15}$`)

func (h *webAuthnHook) abort(c *webAuthnContext, payload string) bool {
	if len(payload) > 22 || !webAuthnAbort.MatchString(payload) {
		return false
	}
	if c != nil && c.uniqueID != "" {
		if p, ok := webAuthnLive.Load(webAuthnKey{h, c.uniqueID, payload[6:]}); ok {
			p.(*webAuthnPending).cancel(webAuthnFault("page_aborted"))
		}
	}
	return true
}

func (h *webAuthnHook) register(c *webAuthnContext, payload string) *webAuthnPending {
	var head struct{ ID *int64 }
	ctx, cancel := context.WithCancelCause(h.ctx)
	p := &webAuthnPending{ctx: ctx, cancel: cancel, done: make(chan struct{}), stage: "entry"}
	if c != nil && c.uniqueID != "" && json.Unmarshal([]byte(payload), &head) == nil && head.ID != nil {
		p.key = webAuthnKey{h, c.uniqueID, strconv.FormatInt(*head.ID, 10)}
		if _, duplicate := webAuthnLive.LoadOrStore(p.key, p); duplicate {
			cancel(context.Canceled)
		}
	}
	return p
}

func (h *webAuthnHook) waitForAbort(p *webAuthnPending) {
	if owner, ok := webAuthnOwners.Load(h); ok && owner.(*webAuthnPending).ctx.Err() != nil {
		h.mu.Unlock()
		select {
		case <-owner.(*webAuthnPending).done:
		case <-p.ctx.Done():
		case <-time.After(webAuthnCallTimeout):
		}
		h.mu.Lock()
	}
}

func (h *webAuthnHook) finish(p *webAuthnPending, ceremony string) bool {
	h.mu.Lock()
	webAuthnLive.CompareAndDelete(p.key, p)
	if webAuthnOwners.CompareAndDelete(h, p) {
		h.busy = false
	}
	close(p.done)
	h.mu.Unlock()
	if cause, ok := context.Cause(p.ctx).(webAuthnFault); ok {
		h.observe(WebAuthnOutcome{Type: ceremony, Outcome: "refused", Stage: p.stage, Cause: string(cause)})
		return true
	}
	return false
}
