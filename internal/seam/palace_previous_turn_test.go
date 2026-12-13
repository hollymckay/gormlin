package seam

import (
	"fmt"
	"strings"
	"testing"
)

// The shape cue fires only on the agent's own reply signals: three or more
// list lines, three or more bold spans, or a length collapse against a prior
// reply of at least 1500 bytes.
func TestPalaceReplyShapeSignals(t *testing.T) {
	cases := []struct {
		name  string
		reply string
		prior int
		want  string // "" means no cue
	}{
		{"two bullets", "intro\n- one\n- two", 0, ""},
		{"three bullets", "intro\n- one\n- two\n- three", 0, "3 bullet or numbered list lines"},
		{"three numbered", "1. one\n2. two\n3. three", 0, "3 bullet or numbered list lines"},
		{"nested bullets count", "  - one\n\t- two\n* three", 0, "3 bullet or numbered list lines"},
		{"two bold", "**A** and **B**", 0, ""},
		{"three bold", "**A** and **B** and **C**", 0, "3 bold headers"},
		{"short drop under prior", strings.Repeat("x", 100), 1499, ""},
		{"drop from 1500", strings.Repeat("x", 100), 1500, "a length drop from 1500 to 100 characters"},
		{"no drop when over half", strings.Repeat("x", 800), 1500, ""},
	}
	for _, c := range cases {
		got := PalaceReplyShape(c.reply, c.prior)
		if c.want == "" {
			if got != "" {
				t.Errorf("%s: shape = %q, want no cue", c.name, got)
			}
			continue
		}
		if !strings.Contains(got, c.want) {
			t.Errorf("%s: shape = %q, want it to contain %q", c.name, got, c.want)
		}
	}
}

// Fired parts appear in a fixed order, joined by commas.
func TestPalaceReplyShapeCombinedOrder(t *testing.T) {
	reply := "- one\n- two\n- three\n\n**A** **B** **C**"
	want := fmt.Sprintf("Shape of my previous reply: 3 bullet or numbered list lines, 3 bold headers, a length drop from 1500 to %d characters.", len(reply))
	if got := PalaceReplyShape(reply, 1500); got != want {
		t.Fatalf("shape = %q, want %q", got, want)
	}
}

// Without a Shape, QueryText keeps exactly the bytes it produced before the
// shape cue existed.
func TestPalacePreviousTurnQueryTextUnchangedWithoutShape(t *testing.T) {
	p := PalacePreviousTurn{Source: PalacePreviousSourceTurn,
		User: strings.Repeat("U", 5000), Assistant: strings.Repeat("A", 5000)}
	want := strings.Repeat("U", 1023) + "\n" + strings.Repeat("A", 3072)
	if got := p.QueryText(); got != want || len(got) != PalacePreviousTurnMaxBytes {
		t.Fatalf("query text len = %d, equal = %v; want the pre-shape bytes (%d)", len(got), got == want, len(want))
	}
}

// With a Shape, QueryText stays within PalacePreviousTurnMaxBytes and ends
// with the shape line on its own line.
func TestPalacePreviousTurnQueryTextBoundedWithShape(t *testing.T) {
	shape := "Shape of my previous reply: 3 bold headers."
	p := PalacePreviousTurn{Source: PalacePreviousSourceTurn,
		User: strings.Repeat("U", 5000), Assistant: strings.Repeat("A", 5000), Shape: shape}
	got := p.QueryText()
	if len(got) > PalacePreviousTurnMaxBytes {
		t.Fatalf("query text len = %d, over limit %d", len(got), PalacePreviousTurnMaxBytes)
	}
	if !strings.HasSuffix(got, "\n"+shape) {
		t.Fatalf("query text does not end with the shape line: %q", got)
	}
	if short := (PalacePreviousTurn{User: "hi", Assistant: "done", Shape: "short shape"}).QueryText(); short != "hi\ndone\nshort shape" {
		t.Fatalf("short query text = %q", short)
	}
}
