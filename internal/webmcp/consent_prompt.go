package webmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// openConsent registers the call's prompt. One per tab holds because a tab has
// one call in flight; eight host-wide is the cap.
func (s *Service) openConsent(c *call, changed []string, alwaysOffered bool) (*pendingConsent, *seam.WebMCPError) {
	p := c.prepared
	fields, err := fieldHashes(p.tool.tool)
	if err != nil {
		return nil, fail(seam.CodeWebMCPInputInvalid, seam.WebMCPCauseArgumentInvalid+"tool", "")
	}
	title := ""
	if tab, ok := s.cfg.Tabs.Lookup(p.handle); ok {
		title, _ = clipUnits(tab.Title, maxPageTitle)
	}
	description, descClipped := clipUnits(p.tool.tool.Description, maxConsentDescr)
	preview, previewClipped := inputPreview(p.input)
	if changed == nil {
		changed = []string{}
	}
	// opened keeps the monotonic reading, so wait_ms cannot go negative when the
	// wall clock steps back; CreatedAt is the same instant in UTC for the wire.
	now := time.Now()
	pc := &pendingConsent{call: c, fields: fields, done: make(chan struct{}), opened: now}
	pc.view = seam.WebMCPPendingConsent{
		ConsentID: seam.NewOpaqueID(), OperationID: c.caller.OperationID, ConversationID: c.caller.ConversationID,
		ToolCallID: c.caller.ToolCallID, TabID: p.tabID, Origin: p.origin, URL: p.url, PageTitle: title,
		Tool: seam.WebMCPConsentTool{Name: p.tool.tool.Name, Title: p.tool.tool.Title, Description: description,
			DescriptionClipped: descClipped, Kind: p.tool.tool.Kind, Annotations: p.tool.tool.Annotations,
			Autosubmit: p.tool.tool.Autosubmit, Digest: p.tool.digest},
		InputPreview: preview, InputPreviewClipped: previewClipped, InputBytes: len(p.input),
		// No time limit: the prompt waits until it is answered or the call is stopped.
		ChangedFields: changed, AlwaysOffered: alwaysOffered, CreatedAt: now.UTC(),
	}
	s.mu.Lock()
	if s.closing || c.postCtx.Err() != nil || s.calls[c.id] != c {
		s.mu.Unlock()
		return nil, failClosing()
	}
	if len(s.consents) >= maxConsentsHost {
		s.mu.Unlock()
		return nil, fail(seam.CodeWebMCPBusy, seam.WebMCPCauseConsentsFull, "")
	}
	s.consents[pc.view.ConsentID] = pc
	s.mu.Unlock()
	s.changed()
	s.log.Info("webmcp.consent.prompted", "receipt", true, "operation_id", c.caller.OperationID, "call_id", c.id,
		"consent_id", pc.view.ConsentID, "origin", privateLogField(p.private, p.origin), "tool_digest", p.tool.digest, "changed_fields", changed, "always_offered", alwaysOffered)
	return pc, nil
}

// inputPreview pretty-prints the agent's input, cut at 2048 bytes.
func inputPreview(input json.RawMessage) (string, bool) {
	var buf bytes.Buffer
	if err := json.Indent(&buf, input, "", "  "); err != nil {
		buf.Reset()
		buf.Write(input)
	}
	return clipBytes(buf.String(), maxPreviewBytes)
}

// AnswerConsent settles one open prompt. allow_always and deny write their
// grant first; when that fails the answer is refused and the prompt stays open.
func (s *Service) AnswerConsent(_ context.Context, a seam.WebMCPConsentAnswer) (seam.WebMCPConsentReply, error) {
	if werr := checkIDs(map[string]seam.OpaqueID{"consent_id": a.ConsentID, "command_id": a.CommandID}); werr != nil {
		return seam.WebMCPConsentReply{}, werr
	}
	switch a.Decision {
	case seam.WebMCPConsentAllowOnce, seam.WebMCPConsentAllowAlways, seam.WebMCPConsentDenyOnce, seam.WebMCPConsentDeny:
	default:
		return seam.WebMCPConsentReply{}, s.refuseAnswer(a.CommandID, seam.WebMCPCauseDecisionInvalid)
	}
	s.mu.Lock()
	if prior, hit, conflict := s.lookupLocked(a.CommandID, answerConsent, string(a.ConsentID)); hit {
		s.mu.Unlock()
		return prior.(seam.WebMCPConsentReply), nil
	} else if conflict {
		s.mu.Unlock()
		return seam.WebMCPConsentReply{}, s.refuseAnswer(a.CommandID, seam.WebMCPCauseCommandConflict)
	}
	pc := s.consents[a.ConsentID]
	s.mu.Unlock()
	if pc == nil {
		return seam.WebMCPConsentReply{}, s.refuseAnswer(a.CommandID, seam.WebMCPCauseConsentClosed)
	}

	pc.mu.Lock()
	defer pc.mu.Unlock()
	if pc.settled {
		return s.settledConsentReply(a)
	}
	if a.Decision == seam.WebMCPConsentAllowAlways && !pc.view.AlwaysOffered {
		return seam.WebMCPConsentReply{}, s.refuseAnswer(a.CommandID, seam.WebMCPCauseAlwaysNotOffered)
	}
	// This is the grant-write claim, serialized against Close removing the
	// exact prompt. No file I/O runs under the service lock. A claimed write
	// keeps pc.mu and its call owner until settlement; Close cannot abandon it.
	s.mu.Lock()
	live := !s.closing && s.consents[a.ConsentID] == pc && pc.call.postCtx.Err() == nil
	s.mu.Unlock()
	if !live {
		return seam.WebMCPConsentReply{}, s.refuseAnswer(a.CommandID, seam.WebMCPCauseConsentClosed)
	}
	written, werr := s.writeConsentGrant(pc, a)
	if werr != nil {
		s.log.Warn("webmcp.consent.decided", "receipt", true, "consent_id", a.ConsentID, "command_id", a.CommandID,
			"decision", string(a.Decision), "grant_written", false, "cause", werr.Cause)
		return seam.WebMCPConsentReply{}, werr
	}
	pc.settled, pc.decision = true, a.Decision
	close(pc.done)
	reply := seam.WebMCPConsentReply{ConsentID: a.ConsentID, CommandID: a.CommandID, Decision: a.Decision, GrantWritten: written}
	s.mu.Lock()
	delete(s.consents, a.ConsentID)
	s.recordLocked(a.CommandID, answerConsent, string(a.ConsentID), reply)
	s.mu.Unlock()
	s.changed()
	s.log.Info("webmcp.consent.decided", "receipt", true, "operation_id", pc.view.OperationID, "consent_id", a.ConsentID,
		"command_id", a.CommandID, "decision", string(a.Decision), "grant_written", written, "wait_ms", time.Since(pc.opened).Milliseconds())
	return reply, nil
}

// settledConsentReply answers a retry that lost the race with the first answer.
func (s *Service) settledConsentReply(a seam.WebMCPConsentAnswer) (seam.WebMCPConsentReply, error) {
	s.mu.Lock()
	prior, hit, _ := s.lookupLocked(a.CommandID, answerConsent, string(a.ConsentID))
	s.mu.Unlock()
	if hit {
		return prior.(seam.WebMCPConsentReply), nil
	}
	return seam.WebMCPConsentReply{}, s.refuseAnswer(a.CommandID, seam.WebMCPCauseConsentClosed)
}

// refuseAnswer is the one way an operator answer is refused.
func (s *Service) refuseAnswer(command seam.OpaqueID, cause string) *seam.WebMCPError {
	s.log.Info("webmcp.answer.refused", "command_id", command, "cause", cause)
	return fail(seam.CodeWebMCPAnswerRefused, cause, "")
}

// writeConsentGrant stores the grant allow_always or deny asks for.
func (s *Service) writeConsentGrant(pc *pendingConsent, a seam.WebMCPConsentAnswer) (bool, *seam.WebMCPError) {
	if pc.call.prepared.private {
		return false, nil
	}
	var decision seam.WebMCPGrant
	var change string
	switch a.Decision {
	case seam.WebMCPConsentAllowAlways:
		decision, change = seam.WebMCPGrantAllow, seam.WebMCPGrantChangeAllow
	case seam.WebMCPConsentDeny:
		decision, change = seam.WebMCPGrantDeny, seam.WebMCPGrantChangeDeny
	default:
		return false, nil
	}
	rec := grantRec{Decision: decision, Digest: pc.view.Tool.Digest, DecidedAt: time.Now().UTC(), ConsentID: pc.view.ConsentID, Fields: pc.fields}
	if werr := s.writeGrant(pc.view.Origin, pc.view.Tool.Name, rec); werr != nil {
		return false, werr
	}
	s.log.Info("webmcp.grant.changed", "receipt", true, "operation_id", pc.view.OperationID, "consent_id", pc.view.ConsentID,
		"origin", pc.view.Origin, "tool", cleanName(pc.view.Tool.Name, maxAuditTool), "change", change, "digest", pc.view.Tool.Digest,
		"decision", string(a.Decision), "wait_ms", time.Since(pc.opened).Milliseconds())
	return true, nil
}
