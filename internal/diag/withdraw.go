package diag

import (
	"log/slog"
	"sync"
	"sync/atomic"
)

// installed is the ring the page reads. Withdraw reaches it from any package,
// at any log level, because it does not travel as a log record.
var installed atomic.Pointer[Ring]

// Install makes ring the one Withdraw acts on.
func Install(ring *Ring) { installed.Store(ring) }

// Withdraw says the problem a sentence told the person about is over: the row
// with that sentence leaves the page and the count at once, and the page is
// pushed the same way a new row does. Build the sentence in one place and use
// it for the log call that adds the row and for this call that removes it.
// log gets one INFO line when a row was removed; the removal itself does not
// depend on that line reaching any sink.
func Withdraw(log *slog.Logger, sentence string) {
	ring := installed.Load()
	if ring == nil || sentence == "" || !ring.Withdraw(sentence) {
		return
	}
	if log != nil {
		log.Info("problem is over; its row was withdrawn", "module", "diag", "receipt", true, "withdrawn", sentence)
	}
}

// Withdraw removes every current row whose sentence is sentence and reports
// whether there was one.
func (r *Ring) Withdraw(sentence string) bool {
	r.mu.Lock()
	removed := r.dropSentence(sentence)
	r.mu.Unlock()
	if removed {
		r.changed()
	}
	return removed
}

// dropSentence removes the current rows carrying sentence; the caller holds mu.
func (r *Ring) dropSentence(sentence string) bool {
	kept, removed := r.current[:0], false
	for _, row := range r.current {
		if row.PersonCan == sentence {
			removed = true
			continue
		}
		kept = append(kept, row)
	}
	r.current = kept
	return removed
}

// crashEffect says a logged record reports a crash of the session before.
func crashEffect(effect string) bool {
	return effect == "previous_session_crashed" || effect == "previous_session_crashed_see_report"
}

// Told remembers, per key, the sentence a problem was last put on the page
// with, so the code that sees the problem over can withdraw it without
// building the sentence again. The zero value is ready.
type Told struct {
	mu        sync.Mutex
	sentences map[string]string
}

// Say records sentence for key and returns it, for the log call that adds the row.
func (t *Told) Say(key, sentence string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sentences == nil {
		t.sentences = map[string]string{}
	}
	t.sentences[key] = sentence
	return sentence
}

// Over withdraws what key was last told, if anything.
func (t *Told) Over(log *slog.Logger, key string) {
	t.mu.Lock()
	sentence, ok := t.sentences[key]
	delete(t.sentences, key)
	t.mu.Unlock()
	if ok {
		Withdraw(log, sentence)
	}
}
