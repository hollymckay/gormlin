package seam

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Previous-turn sources: the last committed user/assistant pair, or the
// controlled-compaction handoff the conversation continues from.
const (
	PalacePreviousSourceTurn    = "previous_turn"
	PalacePreviousSourceHandoff = "handoff"
)

// PalacePreviousTurnMaxBytes bounds the previous-turn text a whiff adds to
// its query; palacePreviousAssistantMaxBytes is the assistant reply's share,
// and the user message gets what the reply leaves.
const (
	PalacePreviousTurnMaxBytes      = 4096
	palacePreviousAssistantMaxBytes = 3072
)

// PalacePreviousTurn is the turn before the current one, as plain text the
// message owner already holds (the loaded history, or the handoff after a
// compaction). Short follow-ups such as "I like Option C" carry no topic of
// their own; the whiff uses this as an extra query. It is never rendered to
// the model and never logged.
type PalacePreviousTurn struct {
	Source    string
	User      string
	Assistant string
	// Shape is a one-sentence description of the agent's own previous reply
	// shape (list lines, bold headers, a length drop); never the user's tone
	// or content. Appended last to QueryText when non-empty.
	Shape string
}

// QueryText is the bounded text the whiff searches with: the head of the
// user message, a newline, then the tail of the assistant reply (where
// options and questions usually sit), then the Shape line when there is one.
// It is at most PalacePreviousTurnMaxBytes, cut on rune boundaries; the reply
// takes at most palacePreviousAssistantMaxBytes less the shape line's cost,
// and the message the rest. Empty when there was no previous turn. (One
// query: tools/whiffeval found separate message and reply queries no better
// and twice the cost.)
func (p PalacePreviousTurn) QueryText() string {
	shapeCost := 0
	if p.Shape != "" {
		shapeCost = len(p.Shape) + 1 // the shape line's own newline
	}
	assistantLimit := palacePreviousAssistantMaxBytes - shapeCost
	if assistantLimit < 0 {
		assistantLimit = 0
	}
	assistant := tailRunes(strings.TrimSpace(p.Assistant), assistantLimit)
	room := PalacePreviousTurnMaxBytes - len(assistant) - shapeCost
	if assistant != "" {
		room-- // the joining newline
	}
	user := headRunes(strings.TrimSpace(p.User), room)
	var text string
	switch {
	case user == "":
		text = assistant
	case assistant == "":
		text = user
	default:
		text = user + "\n" + assistant
	}
	if p.Shape != "" {
		if text == "" {
			return p.Shape
		}
		return text + "\n" + p.Shape
	}
	return text
}

var (
	palaceListLinePattern = regexp.MustCompile(`(?m)^\s*(?:[-*]|\d+\.)\s`)
	palaceBoldPattern     = regexp.MustCompile(`\*\*[^*]+\*\*`)
)

// PalaceReplyShape describes the agent's own previous reply's shape when it
// gives the whiff a cue the lesson vocabulary cannot (the correction arrives
// after the failure; the reply that precedes it does not). It returns ""
// unless a signal fires: three or more bullet/numbered list lines, three or
// more bold spans, or a length collapse (reply under half of a previous
// reply of at least 1500 bytes; lengths are byte counts). It never reads the
// user's text or tone.
func PalaceReplyShape(reply string, priorChars int) string {
	listLines, bold := PalaceReplyShapeCounts(reply)
	var parts []string
	if listLines >= 3 {
		parts = append(parts, fmt.Sprintf("%d bullet or numbered list lines", listLines))
	}
	if bold >= 3 {
		parts = append(parts, fmt.Sprintf("%d bold headers", bold))
	}
	if priorChars >= 1500 && len(reply) < priorChars/2 {
		parts = append(parts, fmt.Sprintf("a length drop from %d to %d characters", priorChars, len(reply)))
	}
	if len(parts) == 0 {
		return ""
	}
	return "Shape of my previous reply: " + strings.Join(parts, ", ") + "."
}

// PalaceReplyShapeCounts is the signal counts PalaceReplyShape decides on, for
// the caller's log line (counts only, never the reply text).
func PalaceReplyShapeCounts(reply string) (listLines, bold int) {
	return len(palaceListLinePattern.FindAllStringIndex(reply, -1)), len(palaceBoldPattern.FindAllStringIndex(reply, -1))
}

func headRunes(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut]
}

func tailRunes(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	cut := len(text) - limit
	for cut < len(text) && !utf8.RuneStart(text[cut]) {
		cut++
	}
	return text[cut:]
}
