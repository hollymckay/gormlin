package message

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// compactionCard is the chat's live account of one compaction, from the host's
// own state: the phase, the wall-clock start and the elapsed time at each
// phase change, then the outcome. It rides the provider status card lifecycle
// (tool.started/progress/completed with status=true), so the existing wire and
// page render it; it is never a tool that ran and transcripts never keep it.
// Every method is nil-safe: a run without a live stream still logs its receipts.
type compactionCard struct {
	mu      sync.Mutex
	card    providerRetryCard
	started time.Time
	title   string
	done    bool
	current string
	// received, when set, reports the stream bytes received so far so a long
	// silent phase (the model writing a handoff) shows its progress.
	received func() int64
	stop     chan struct{}
}

// newCompactionCard opens the card on the operation's stream. A nil sink (no
// live stream, e.g. a restored request) yields nil, which the methods accept.
func newCompactionCard(sink *sequencedSink, messageID seam.OpaqueID, title, phase string) *compactionCard {
	if sink == nil {
		return nil
	}
	c := &compactionCard{card: providerRetryCard{sink: sink, messageID: messageID}, started: time.Now(), title: title}
	c.card.id = seam.NewOpaqueID()
	c.card.name = title
	args, _ := json.Marshal(map[string]any{"started_at": c.started.UTC().Format(time.RFC3339Nano), "phase": phase})
	_ = c.card.emit(seam.StreamToolStarted, statusCardBlock(map[string]any{
		"tool_call_id": c.card.id, "name": title, "arguments": json.RawMessage(args),
	}), &seam.ToolStreamPayload{ToolCallID: c.card.id, Name: title, Arguments: args, Status: true})
	c.phaseLocked(phase)
	return c
}

// phase publishes the current phase with the host's elapsed time.
func (c *compactionCard) phase(text string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.phaseLocked(text)
}

func (c *compactionCard) phaseLocked(text string) {
	if c.done {
		return
	}
	c.current = text
	c.emitCurrentLocked()
}

func (c *compactionCard) emitCurrentLocked() {
	note := compactionElapsed(time.Since(c.started)) + " elapsed"
	if c.received != nil {
		note += " · " + approxBytes(int(c.received())) + " received"
	}
	_ = c.card.progress(fmt.Sprintf("%s · %s · started %s", note, c.current, c.started.Format("15:04:05")))
}

// tick re-publishes the current phase every interval until the card finishes,
// so the elapsed time and received bytes keep moving through a silent phase.
func (c *compactionCard) tick(every time.Duration, received func() int64) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.received, c.stop = received, make(chan struct{})
	stop := c.stop
	c.mu.Unlock()
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				c.mu.Lock()
				if !c.done {
					c.emitCurrentLocked()
				}
				c.mu.Unlock()
			}
		}
	}()
}

// finish closes the card with the outcome. Only the first call acts. With no
// outcome (a stopped turn) the card closes without text and the page drops it.
func (c *compactionCard) finish(outcome string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.done {
		return
	}
	c.done = true
	if c.stop != nil {
		close(c.stop)
	}
	if outcome != "" {
		outcome = fmt.Sprintf("%s: %s · took %s", c.title, outcome, compactionElapsed(time.Since(c.started)))
	}
	_ = c.card.close(outcome)
}

func (c *compactionCard) isOpen() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.done
}

func compactionElapsed(d time.Duration) string {
	if d < time.Second {
		return d.Round(time.Millisecond).String()
	}
	return d.Round(time.Second).String()
}

// estimatedChunks is the number of summary requests still ahead (this one
// included) if the rest of the source splits like this chunk did. The next
// chunk also carries the summary so far, so the real count can differ by one.
func estimatedChunks(remainingBytes, consumedBytes int) int {
	if consumedBytes <= 0 {
		return 1
	}
	return max(1, (remainingBytes+consumedBytes-1)/consumedBytes)
}

func compactionKindLabel(manual, nativeThreadSeed, overflow bool) string {
	switch {
	case manual:
		return "manual"
	case nativeThreadSeed:
		return "native_thread_start"
	case overflow:
		return "overflow_recovery"
	default:
		return "automatic"
	}
}

func compactionTitle(kind string) string {
	switch kind {
	case "manual":
		return "Compacting context"
	case "overflow_recovery":
		return "Compacting context (the provider rejected the request as too long)"
	case "native_thread_start":
		return "Summarizing the conversation for a new Codex thread"
	default:
		return "Compacting context (the conversation outgrew its window)"
	}
}

func approxBytes(n int) string {
	if n >= 1<<10 {
		return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(n)/1024), ".0") + " KiB"
	}
	return fmt.Sprintf("%d B", n)
}

func truncateCause(cause string, limit int) string {
	if len(cause) <= limit {
		return cause
	}
	return cause[:limit] + "..."
}

// stopped is closed when the card finishes (or has been told to tick no more).
func (c *compactionCard) stopped() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stop == nil {
		c.stop = make(chan struct{})
	}
	return c.stop
}
