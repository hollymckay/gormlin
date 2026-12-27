package webmcp

import (
	"context"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// consentResult is how a call's consent was decided.
type consentResult struct {
	decision  seam.WebMCPConsentDecision
	source    seam.WebMCPConsentSource
	consentID seam.OpaqueID
	waitMS    int64
}

// pendingConsent is one open prompt. Its mutex orders an operator answer
// against the end of the operation: whichever settles first wins and the other
// sees settled.
type pendingConsent struct {
	view   seam.WebMCPPendingConsent
	call   *call
	fields map[string]string
	opened time.Time // the same instant as view.CreatedAt, keeping its monotonic reading

	mu       sync.Mutex
	settled  bool
	decision seam.WebMCPConsentDecision
	done     chan struct{}
}

// decideConsent applies the order of checks of design section 2.6. Annotations
// only tighten it: a page that claims consequential is asked every time, and no
// annotation ever turns a prompt into an allow.
//
//  1. a stored deny refuses without a prompt
//  2. consequential prompts every time and never offers Always allow
//  3. a stored allow with the same digest proceeds
//  4. a stored allow with another digest prompts, naming what changed
//  5. otherwise prompt
func (s *Service) decideConsent(ctx context.Context, c *call) (consentResult, *seam.WebMCPError) {
	p := c.prepared
	set, werr := s.readGrants()
	if werr != nil {
		return consentResult{}, werr
	}
	rec, stored := set[p.origin].Tools[p.tool.tool.Name]
	if stored && rec.Decision == seam.WebMCPGrantDeny {
		s.log.Info("webmcp.consent.decided", "receipt", true, "operation_id", c.caller.OperationID, "call_id", c.id,
			"decision", "deny", "source", "stored_deny", "cause", seam.WebMCPCauseStoredDeny)
		return consentResult{decision: seam.WebMCPConsentDeny, source: seam.WebMCPConsentStoredDeny},
			fail(seam.CodeWebMCPDenied, seam.WebMCPCauseStoredDeny, "")
	}
	consequential := p.tool.tool.Annotations.Consequential
	var changed []string
	if stored && rec.Decision == seam.WebMCPGrantAllow {
		if rec.Digest == p.tool.digest && !consequential {
			s.log.Info("webmcp.consent.decided", "receipt", true, "operation_id", c.caller.OperationID, "call_id", c.id,
				"decision", "allow", "source", "stored_allow")
			return consentResult{decision: seam.WebMCPConsentAllow, source: seam.WebMCPConsentStoredAllow}, nil
		}
		if rec.Digest != p.tool.digest {
			now, err := fieldHashes(p.tool.tool)
			if err != nil {
				return consentResult{}, fail(seam.CodeWebMCPInputInvalid, seam.WebMCPCauseArgumentInvalid+"tool", "")
			}
			changed = changedFields(rec.Fields, now)
		}
	}
	return s.promptConsent(ctx, c, changed, !consequential && !p.private)
}

// promptConsent opens the prompt and waits for the operator or the end of the
// operation. The prompt has no time limit.
func (s *Service) promptConsent(ctx context.Context, c *call, changed []string, alwaysOffered bool) (consentResult, *seam.WebMCPError) {
	pc, werr := s.openConsent(c, changed, alwaysOffered)
	if werr != nil {
		return consentResult{}, werr
	}
	started := time.Now()
	var end *seam.WebMCPError
	select {
	case <-pc.done:
	case <-ctx.Done():
		end = fail(seam.CodeWebMCPConsentInterrupted, seam.WebMCPCauseOperationCancelled, "")
	case end = <-c.term:
	}
	pc.mu.Lock()
	if !pc.settled {
		pc.settled = true
		close(pc.done)
	} else {
		end = nil // the operator answered first
	}
	decision := pc.decision
	pc.mu.Unlock()
	s.mu.Lock()
	delete(s.consents, pc.view.ConsentID)
	s.mu.Unlock()
	s.changed() // Close/Stop must retire the actual pushed prompt too.

	wait := time.Since(started).Milliseconds()
	result := consentResult{decision: decision, source: seam.WebMCPConsentOperator, consentID: pc.view.ConsentID, waitMS: wait}
	switch {
	case end != nil:
		s.log.Info("webmcp.consent.decided", "receipt", true, "operation_id", c.caller.OperationID, "call_id", c.id,
			"consent_id", pc.view.ConsentID, "wait_ms", wait, "decision", "none", "cause", end.Cause)
		result.decision = ""
		return result, end
	case decision == seam.WebMCPConsentDeny || decision == seam.WebMCPConsentDenyOnce:
		// Both refusals end the call the same way; deny also remembered itself.
		return result, fail(seam.CodeWebMCPDenied, seam.WebMCPCauseOperatorDeny, "")
	}
	return result, nil
}
