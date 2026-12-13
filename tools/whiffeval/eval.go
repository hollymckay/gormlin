package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	palacestore "github.com/jeffpierce/gormlin/internal/palace"
	"github.com/jeffpierce/gormlin/internal/palacecontext"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type evalCase struct {
	ID     string   `json:"id"`
	Source string   `json:"source"`
	Prompt string   `json:"prompt"`
	Expect []string `json:"expect"`
	Good   bool     `json:"good,omitempty"`
	// Kind is "paraphrase" for round 2's cases written as Jeff talks; empty
	// marks round 1's set (mostly quotes of the expected memory).
	Kind string `json:"kind,omitempty"`
	// Previous is the turn before Prompt (whiffs round 2: a short follow-up
	// finds its topic there). Ignored on -bootstrap runs: a session's first
	// turn has no previous turn.
	Previous *previousTurn `json:"previous,omitempty"`
}

// previousTurn is the turn before the case's prompt. Synthetic marks one
// written from the Palace memory that records it, not read from a transcript.
// Source defaults to previous_turn; "handoff" is a compaction handoff.
type previousTurn struct {
	Synthetic bool   `json:"synthetic"`
	Source    string `json:"source,omitempty"`
	User      string `json:"user"`
	Assistant string `json:"assistant"`
	// ReplyFull is the whole assistant reply when a case exercises the reply
	// shape cue (seam.PalaceReplyShape); PriorChars is the reply length of
	// the turn before it, for the length-drop signal.
	ReplyFull  string `json:"reply_full,omitempty"`
	PriorChars int    `json:"prior_chars,omitempty"`
}

// shape is the cue this case's previous turn contributes; empty when the
// case gives no ReplyFull, so it behaves exactly as before.
func (p previousTurn) shape() string {
	if p.ReplyFull == "" {
		return ""
	}
	return seam.PalaceReplyShape(p.ReplyFull, p.PriorChars)
}

// caseResult is one case's outcome, written with -out so two builds' runs
// can be compared hit by hit.
type caseResult struct {
	ID       string   `json:"id"`
	Kind     string   `json:"kind"`
	Injected []string `json:"injected"`
	// FromPrevious is how many of Injected (the last ones) are
	// previous_turn_whiffs.
	FromPrevious int      `json:"from_previous"`
	Hits         []string `json:"hits"`
	Expected     int      `json:"expected"`
	Millis       int64    `json:"ms"`
	// Bytes is the whole context the model receives; Handoff says whether
	// the bootstrap handoff is in it (-bootstrap runs).
	Bytes   int  `json:"bytes"`
	Handoff bool `json:"handoff"`
}

// bootstrapTurns makes every case a session's first turn (-bootstrap).
var bootstrapTurns bool

// tally counts expected-id recall for one kind of case.
type tally struct{ expected, hit, cases, casesHit int }

func kindOf(c evalCase) string {
	if c.Kind == "" {
		return "round1"
	}
	return c.Kind
}

type injectedWhiff struct {
	Database string
	MemoryID int64
	Subject  string
	Snippet  string
	// MatchedVia names the occurrences this ur-memory was shown for
	// (whiff_occurrence.go); empty when it matched on its own.
	MatchedVia string `json:"MatchedVia"`
}

// runCases sends every case through palacecontext's turn preparation as the
// prime standing agent with no workspace route, so routing comes from the
// agent's Palace profile exactly as it does for Prime's chat. Each case uses
// its own conversation so session habituation never carries between cases.
func runCases(ctx context.Context, out io.Writer, service *palacecontext.Service, cases []evalCase, workspace string, check func(string) bool) []caseResult {
	tallies := map[string]*tally{}
	var results []caseResult
	var totalMS, maxMS int64
	fmt.Fprintf(out, "| case | ms | injected (rank:db:id) | expected hit (rank) | miss |\n|---|---|---|---|---|\n")
	for _, c := range cases {
		started := time.Now()
		req := seam.PalaceTurnContextRequest{
			ConversationID: seam.OpaqueID("whiffeval-" + c.ID), StandingAgentID: "agent:prime:main",
			Database: "prime", WorkspaceRoot: workspace, Prompt: c.Prompt, Bootstrap: bootstrapTurns,
		}
		if c.Previous != nil && !bootstrapTurns {
			source := c.Previous.Source
			if source == "" {
				source = seam.PalacePreviousSourceTurn
			}
			req.Previous = seam.PalacePreviousTurn{Source: source, User: c.Previous.User, Assistant: c.Previous.Assistant, Shape: c.Previous.shape()}
		}
		res, err := service.PreparePalaceTurnContext(ctx, req)
		ms := time.Since(started).Milliseconds()
		totalMS += ms
		maxMS = max(maxMS, ms)
		t := tallies[kindOf(c)]
		if t == nil {
			t = &tally{}
			tallies[kindOf(c)] = t
		}
		t.cases++
		result := caseResult{ID: c.ID, Kind: kindOf(c), Expected: len(c.Expect), Millis: ms, Bytes: len(res.Text)}
		whiffs, fromPrevious, handoff := parseWhiffs(res.Text)
		result.Handoff, result.FromPrevious = handoff, fromPrevious
		rank := map[string]int{}
		var injected []string
		for i, w := range whiffs {
			ref := w.Database + ":" + strconv.FormatInt(w.MemoryID, 10)
			rank[ref] = i + 1
			shown := ref
			if w.MatchedVia != "" {
				shown += "(via " + w.MatchedVia + ")"
			}
			injected = append(injected, fmt.Sprintf("%d:%s", i+1, shown))
			result.Injected = append(result.Injected, ref)
		}
		var hits, misses []string
		for _, want := range c.Expect {
			t.expected++
			if !check(want) {
				misses = append(misses, want+"(absent-in-snapshot)")
				continue
			}
			if r, ok := rank[want]; ok {
				t.hit++
				result.Hits = append(result.Hits, want)
				hits = append(hits, fmt.Sprintf("%s(%d)", want, r))
			} else {
				misses = append(misses, want)
			}
		}
		if len(hits) > 0 {
			t.casesHit++
		}
		results = append(results, result)
		label := c.ID
		if c.Good {
			label += " [GOOD]"
		}
		if err != nil {
			label += " ERR=" + err.Error()
		}
		if bootstrapTurns {
			label += fmt.Sprintf(" bytes=%d handoff=%v %s", result.Bytes, result.Handoff, bootstrapSummary(res.Text))
		}
		fmt.Fprintf(out, "| %s | %d | %s | %s | %s |\n", label, ms, strings.Join(injected, " "), strings.Join(hits, " "), strings.Join(misses, " "))
	}
	all := tally{}
	for _, kind := range []string{"round1", "paraphrase", "w2fix", "w2fix-a2", "w2fix-a3", "conversation", "w2ctx2"} {
		if t := tallies[kind]; t != nil {
			fmt.Fprintf(out, "\n%s: expected-id recall %d/%d = %.1f%%; cases with >=1 expected hit: %d/%d",
				kind, t.hit, t.expected, 100*float64(t.hit)/float64(max(1, t.expected)), t.casesHit, t.cases)
			all.hit, all.expected, all.casesHit, all.cases = all.hit+t.hit, all.expected+t.expected, all.casesHit+t.casesHit, all.cases+t.cases
		}
	}
	fmt.Fprintf(out, "\nall: expected-id recall %d/%d = %.1f%%; cases with >=1 expected hit: %d/%d\n",
		all.hit, all.expected, 100*float64(all.hit)/float64(max(1, all.expected)), all.casesHit, all.cases)
	fmt.Fprintf(out, "turn-context time: avg %d ms, max %d ms over %d cases\n", totalMS/int64(max(1, len(cases))), maxMS, len(cases))
	return results
}

// parseWhiffs is the injected whiffs in the order the model reads them (the
// message's own, then previous_turn_whiffs), how many of them came from the
// previous turn, and whether the bootstrap handoff is present.
func parseWhiffs(text string) ([]injectedWhiff, int, bool) {
	var envelope struct {
		Whiffs    []injectedWhiff `json:"whiffs"`
		Previous  []injectedWhiff `json:"previous_turn_whiffs"`
		Bootstrap *struct {
			Handoff *struct{ ID int64 } `json:"handoff"`
		} `json:"bootstrap"`
	}
	if text == "" || json.Unmarshal([]byte(text), &envelope) != nil {
		return nil, 0, false
	}
	return append(envelope.Whiffs, envelope.Previous...), len(envelope.Previous), envelope.Bootstrap != nil && envelope.Bootstrap.Handoff != nil
}

func loadCases(path string) ([]evalCase, error) {
	raw, err := readCases(path)
	if err != nil {
		return nil, err
	}
	var cases []evalCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		return nil, fmt.Errorf("labeled cases %s: %w", path, err)
	}
	return cases, nil
}

// memoryExists reports whether db:id is present and not archived in the copy.
func memoryExists(ctx context.Context, store *palacestore.Store) func(string) bool {
	return func(ref string) bool {
		db, idText, ok := strings.Cut(ref, ":")
		id, err := strconv.ParseInt(idText, 10, 64)
		if !ok || err != nil {
			return false
		}
		view, err := store.AcquireView(ctx, db)
		if err != nil {
			return false
		}
		defer view.Release()
		memory, found := view.Memory(id)
		return found && !memory.IsArchived
	}
}
