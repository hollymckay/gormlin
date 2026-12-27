// Package contextplan builds detached provider prompt views from durable
// transcript and working-turn state. It does not mutate canonical input.
//
// Compaction is a lossy summary by design (project lead, 2026-11-05). Do not add
// verbatim retention, envelopes, placeholders, or recall of exact text into
// requests; the exact history is the durable transcript. Ask the project lead before
// changing this.
package contextplan

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jeffpierce/gormlin/internal/childreport"
	"github.com/jeffpierce/gormlin/internal/contextsummary"
	"github.com/jeffpierce/gormlin/internal/provider"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Plan describes a detached prompt projection. Source is the canonical source
// text the summarizer reads, in SourceView. SourceDigest covers it.
type Plan struct {
	Request                seam.DispatchRequest
	Source                 string
	SourceView             string
	CoveredGeneration      int
	CoveredWorkingSequence uint64
	HandoffBoundary        uint64
	SourceDigest           string
	SummarizedTurns        []seam.ContextSummarizedTurn
	EstimatedTokensBefore  int64
	EstimatedTokensAfter   int64
}

// Project applies an already-created checkpoint to a detached provider view.
func Project(req seam.DispatchRequest, cp *seam.ContextCheckpoint) (seam.DispatchRequest, error) {
	out, _, err := ProjectWithCompatibility(req, cp)
	return out, err
}

// ProjectWithCompatibility reports why a checkpoint was usable or skipped.
// An unusable checkpoint never removes any source covered by that record.
func ProjectWithCompatibility(req seam.DispatchRequest, cp *seam.ContextCheckpoint) (seam.DispatchRequest, contextsummary.Result, error) {
	out := labelInputs(projectChildContent(req))
	if cp == nil {
		if !HistoryFloorCovered(req.History, nil) {
			return seam.DispatchRequest{}, contextsummary.Result{}, historyFloorError(req.History, nil)
		}
		return projectGoalControlHistory(out), contextsummary.Result{}, nil
	}
	compat := contextsummary.Read(cp.Method, cp.Summary)
	if !compat.Usable() {
		if !HistoryFloorCovered(req.History, nil) {
			return seam.DispatchRequest{}, compat, historyFloorError(req.History, cp)
		}
		return projectGoalControlHistory(out), compat, nil
	}
	if cp.CoveredGeneration < 0 || cp.CoveredGeneration > req.History.Conversation.Generation {
		return seam.DispatchRequest{}, compat, fmt.Errorf("checkpoint generation %d outside transcript generation %d", cp.CoveredGeneration, req.History.Conversation.Generation)
	}
	if cp.ConversationID != "" && req.Command.ConversationID != "" && cp.ConversationID != req.Command.ConversationID {
		return seam.DispatchRequest{}, compat, errors.New("checkpoint conversation does not match dispatch")
	}
	if !HistoryFloorCovered(req.History, cp) {
		return seam.DispatchRequest{}, compat, historyFloorError(req.History, cp)
	}
	out.ContextSummary = joinSummary(out.ContextSummary, compat.Narrative)
	out = applyCheckpointCoverage(out, cp)
	// Every turn left unread is the summary's now; the projected request is complete.
	out.History.HistoryFloor = 0
	return projectGoalControlHistory(out), compat, nil
}

func projectChildContent(r seam.DispatchRequest) seam.DispatchRequest {
	r.Command.Input = childreport.CompactProviderView(r.Command.Input)
	r.Command.InboxBatch = compactItems(r.Command.InboxBatch)
	r.History.Entries = append([]seam.TranscriptEntry(nil), r.History.Entries...)
	for i := range r.History.Entries {
		r.History.Entries[i] = compactEntry(r.History.Entries[i])
		r.History.Entries[i].InboxItems = compactItems(r.History.Entries[i].InboxItems)
	}
	if r.WorkingTurns != nil {
		s := compactSequence(*r.WorkingTurns)
		r.WorkingTurns = &s
	}
	return r
}

// compactItems and compactSequence put the author on each inbox block before the
// projection replaces blocks, so the final blocks carry it whatever their number.
func compactItems(items []seam.InboxItem) []seam.InboxItem {
	items = append([]seam.InboxItem(nil), items...)
	for i := range items {
		items[i].Content = childreport.CompactProviderView(items[i].Content)
		for j := range items[i].Content.Blocks {
			items[i].Content.Blocks[j].InboxOrigin = items[i].Origin
		}
	}
	return items
}

func compactEntry(e seam.TranscriptEntry) seam.TranscriptEntry {
	e.Input = childreport.CompactProviderView(e.Input)
	if e.Response != nil {
		c := childreport.CompactProviderView(*e.Response)
		e.Response = &c
	}
	if e.WorkingTurns != nil {
		s := compactSequence(*e.WorkingTurns)
		e.WorkingTurns = &s
	}
	return e
}
func compactSequence(s seam.WorkingTurnSequence) seam.WorkingTurnSequence {
	s.Turns = append([]seam.WorkingTurn(nil), s.Turns...)
	for i := range s.Turns {
		blocks := append([]seam.ContentBlock(nil), s.Turns[i].Content.Blocks...)
		for _, link := range s.Turns[i].ControlLinks {
			for j := link.InboxBlockStart; j < min(link.InboxBlockStart+link.InboxBlockCount, len(blocks)); j++ {
				blocks[j].InboxOrigin = link.InboxOrigin
			}
		}
		s.Turns[i].Content = childreport.CompactProviderView(seam.Content{Blocks: blocks})
	}
	return s
}
func projectSequence(s seam.WorkingTurnSequence, covered uint64) seam.WorkingTurnSequence {
	out := s
	out.Turns = make([]seam.WorkingTurn, 0, len(s.Turns))
	for _, t := range s.Turns {
		if t.Sequence == 0 || t.Sequence > covered {
			out.Turns = append(out.Turns, t)
		}
	}
	return out
}
func joinSummary(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	return a + "\n\n" + b
}

// Estimate returns a heuristic estimate from UTF-8 JSON bytes plus fixed
// structural overhead. This is an estimate, never provider-observed usage.
func Estimate(req seam.DispatchRequest) int64 {
	var b strings.Builder
	b.WriteString(req.ContextSummary)
	b.WriteString(req.Keyframe)
	for _, addition := range req.HostPromptAppends {
		b.WriteString(addition.Text)
	}
	if req.Binding.ExecutionMode == seam.ExecutionModeOrdinary {
		req.History = req.History.WithRetainedSentKeyframes()
	}
	if seam.SentGoalControlCount(req.HostPromptAppends) == 0 {
		b.WriteString(seam.HostGoalControlPrompt(req.Command.OperationID, req.HostGoalControlEvents))
	}
	b.WriteString(provider.HostContextInstructions(req))
	if req.History.Recovery != nil {
		b.WriteString(req.History.Recovery.Text)
	}
	writeJSON := func(v any) {
		raw, err := json.Marshal(v)
		if err == nil {
			b.Write(raw)
		}
	}
	if req.AgentDefinition != nil {
		b.WriteString(provider.ComposeStandingAgentInstructions(req.AgentDefinition.EffectiveInstructions()))
	}
	for _, e := range req.History.Entries {
		if e.WorkingTurns != nil {
			writeJSON(map[string]any{"generation": e.ConversationGeneration, "working_turns": e.WorkingTurns})
		} else {
			writeJSON(map[string]any{"generation": e.ConversationGeneration, "input": e.Input, "response": e.Response})
		}
	}
	hasAcceptedInput := false
	if req.WorkingTurns != nil {
		writeJSON(req.WorkingTurns)
		for _, t := range req.WorkingTurns.Turns {
			if t.Sequence == 0 {
				hasAcceptedInput = true
				break
			}
		}
	}
	// Include instructions/settings and provider-facing command framing, while
	// keeping credentials and host callbacks out of both payload and estimate.
	writeJSON(req.RequestSettings)
	if !hasAcceptedInput {
		writeJSON(req.Command.Input)
	}
	return EstimateBytes(b.Len()) + int64(24+len(req.History.Entries)*4)
}

// EstimateBytes is the one bytes-to-tokens rule: one token per three bytes
// (the same rule as seam.EstimateToolDefinitionTokens). Request estimates and
// the streamed-output estimate of a request the provider never counted use it.
func EstimateBytes(n int) int64 { return (int64(n) + 2) / 3 }

// Prepare projects any prior checkpoint, then removes oldest whole committed
// entries and closed current-operation tool cohorts until the requested tail
// budget is met (or no safe unit remains).
func Prepare(req seam.DispatchRequest, cp *seam.ContextCheckpoint, keepTailTokens int64, views ...string) (Plan, error) {
	view := SourceViewOnce
	if len(views) > 1 {
		return Plan{}, errors.New("multiple summary source views requested")
	}
	if len(views) == 1 {
		view = views[0]
	}
	if !ValidSourceView(view) {
		return Plan{}, fmt.Errorf("unknown summary source view %q", view)
	}
	projected, compat, err := ProjectWithCompatibility(req, cp)
	if err != nil {
		return Plan{}, err
	}
	if cp != nil && !compat.Usable() {
		cp = nil // skipped summaries cannot contribute coverage
	}
	before := Estimate(projected)
	coveredGen, coveredSeq := 0, uint64(0)
	if len(projected.History.Entries) == 0 {
		coveredGen = req.History.Conversation.Generation
	}
	if cp != nil {
		coveredGen = cp.CoveredGeneration
		if cp.WorkingOperationID != "" && cp.WorkingOperationID == req.Command.OperationID {
			coveredSeq = cp.CoveredWorkingSequence
		}
	}
	var source []any
	var summarized []seam.ContextSummarizedTurn
	rows := rowsFor(view)
	if len(projected.History.Entries) > 0 && Estimate(projected) > keepTailTokens {
		// Checkpoint persistence accepts the source at the transcript's latest
		// head. Keep that boundary simple: summarize every remaining committed
		// row in one source, then retain only the active operation tail.
		for _, e := range projected.History.Entries {
			source = append(source, rows.entry(e))
			summarized = append(summarized, summarizedEntry(e))
		}
		coveredGen = req.History.Conversation.Generation
		projected.History.Entries = nil
	}
	if projected.WorkingTurns != nil && Estimate(projected) > keepTailTokens {
		seq, units := closedCohorts(*projected.WorkingTurns)
		for i := 0; i < len(units); i++ {
			unit := units[i]
			if Estimate(projected) <= keepTailTokens {
				break
			}
			turns := seq.Turns[unit.start:unit.end]
			source = append(source, rows.turns(turns))
			summarized = append(summarized, summarizedWorkingTurns(req.Command.OperationID, turns))
			coveredSeq = max(coveredSeq, seq.Turns[unit.end-1].Sequence)
			seq.Turns = append(seq.Turns[:unit.start], seq.Turns[unit.end:]...)
			projected.WorkingTurns = &seq
			// Indices shift after removal; recalculate remaining cohorts.
			seq, units = closedCohorts(seq)
			i = -1
		}
		projected.WorkingTurns = &seq
	}
	canonical := ""
	if len(source) > 0 {
		canonical = marshalSource(projected.ContextSummary, source, summarized)
	}
	hash := sha256.Sum256([]byte(canonical))
	return Plan{Request: projected, Source: canonical, SourceView: view, CoveredGeneration: coveredGen,
		CoveredWorkingSequence: coveredSeq, SourceDigest: hex.EncodeToString(hash[:]), SummarizedTurns: summarized,
		EstimatedTokensBefore: before, EstimatedTokensAfter: Estimate(projected)}, nil
}
