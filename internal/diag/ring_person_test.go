package diag

import (
	"log/slog"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// A row is a problem the person is told what to do about: the ring keeps a
// WARN or ERROR record only when it carries a person_can sentence, whether the
// record was just written or read back from the previous session's file. Of\n// the previous session only a crash report is read back.
func TestRingKeepsOnlyRowsForThePerson(t *testing.T) {
	const sentence = "Open the log and send it to support."
	previousTail := `{"time":"2024-01-01T00:00:00Z","level":"WARN","msg":"plain warning"}
{"time":"2024-01-01T00:00:01Z","level":"ERROR","msg":"saved file missing","person_can":"Free the disk."}
{"time":"2024-01-01T00:00:02Z","level":"WARN","msg":"previous session crashed","effect":"previous_session_crashed","person_can":"Open the log and send it to support."}
`
	cases := []struct {
		name     string
		previous bool
		write    func(t *testing.T, log *slog.Logger)
		want     []string // the kept rows' sentences, newest first
	}{
		{"warn_without_person_can", false, func(_ *testing.T, log *slog.Logger) {
			log.Warn("plain warning")
		}, nil},
		{"error_without_person_can", false, func(_ *testing.T, log *slog.Logger) {
			log.Error("failed without telling the person what to do")
		}, nil},
		{"warn_and_error_with_person_can", false, func(t *testing.T, log *slog.Logger) {
			log.Warn("file missing", PersonCan, sentence)
			log.Error("file still missing", PersonCan, sentence)
		}, []string{sentence, sentence}},
		{"person_can_added_with_the_logger", false, func(t *testing.T, log *slog.Logger) {
			log.With(PersonCan, sentence).Error("file missing")
		}, []string{sentence}},
		{"previous_session", true, func(t *testing.T, log *slog.Logger) {}, []string{sentence}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ring := NewRing()
			if c.previous {
				if err := ring.SeedPreviousBytes([]byte(previousTail), "json", time.Time{}); err != nil {
					t.Fatalf("seed previous: %v", err)
				}
			}
			log := slog.New(NewRingHandler(ring)).With("module", "test")
			c.write(t, log)
			entries, _, _, after, _ := ring.Snapshot(0, 10)
			if len(entries) != len(c.want) {
				t.Fatalf("rows = %d, want %d: %+v", len(entries), len(c.want), entries)
			}
			for i, entry := range entries {
				if entry.PersonCan != c.want[i] {
					t.Fatalf("row %d person_can = %q, want %q", i, entry.PersonCan, c.want[i])
				}
				if _, attribute := entry.Attrs[PersonCan]; attribute {
					t.Fatalf("row %d kept person_can as an attribute: %+v", i, entry.Attrs)
				}
			}
			// A previous-session row carries no current-session sequence, so only
			// the rows written now are counted after the cursor.
			wantCount := len(c.want)
			if c.previous {
				wantCount = 0
			}
			if after != wantCount {
				t.Fatalf("rows counted after the cursor = %d, want %d", after, wantCount)
			}
		})
	}
}

// One sentence is one row: a newer row with the same sentence replaces the
// older one, and withdrawing the sentence removes it, with the page pushed
// each time.
func TestRingKeepsOneRowPerSentenceAndWithdraws(t *testing.T) {
	const first, second = "Free port 1.", "Check connector x."
	ring := NewRing()
	pushes := 0
	ring.SetStateChangeSink(countingSink{&pushes})
	log := slog.New(NewRingHandler(ring)).With("module", "test")
	log.Warn("port taken", PersonCan, first)
	log.Warn("port taken again", PersonCan, first)
	log.Warn("connector failed", PersonCan, second)
	entries, _, _, after, _ := ring.Snapshot(0, 10)
	if len(entries) != 2 || after != 2 || entries[0].PersonCan != second || entries[1].PersonCan != first || entries[1].Message != "port taken again" {
		t.Fatalf("rows = %+v, counted %d", entries, after)
	}
	if !ring.Withdraw(first) || ring.Withdraw(first) {
		t.Fatalf("withdraw must remove the row once")
	}
	entries, _, _, after, _ = ring.Snapshot(0, 10)
	if len(entries) != 1 || after != 1 || entries[0].PersonCan != second {
		t.Fatalf("rows after withdraw = %+v, counted %d", entries, after)
	}
	if pushes != 4 {
		t.Fatalf("page pushes = %d, want 4 (three rows added, one withdrawn)", pushes)
	}
}

type countingSink struct{ n *int }

func (s countingSink) Changed(seam.StateTopic, string, int64) { *s.n++ }
