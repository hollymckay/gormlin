package codex

import (
	"context"
	"encoding/json"
	"log/slog"

	"sync"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type capturedRecord struct {
	level slog.Level
	msg   string
	attrs map[string]string
}

type captureHandler struct {
	mu      *sync.Mutex
	records *[]capturedRecord
}

func (h captureHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h captureHandler) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h captureHandler) WithGroup(string) slog.Handler            { return h }
func (h captureHandler) Handle(_ context.Context, r slog.Record) error {
	rec := capturedRecord{level: r.Level, msg: r.Message, attrs: map[string]string{}}
	r.Attrs(func(a slog.Attr) bool { rec.attrs[a.Key] = a.Value.String(); return true })
	h.mu.Lock()
	*h.records = append(*h.records, rec)
	h.mu.Unlock()
	return nil
}

func safetyTurn(records *[]capturedRecord, evidence *[]seam.Evidence) turnEmitter {
	return turnEmitter{a: &Adapter{}, log: slog.New(captureHandler{mu: &sync.Mutex{}, records: records}),
		session:  &seam.ProviderSession{ProviderSessionID: "thread", ProviderTurnID: "turn"},
		evidence: evidence, signals: newTurnSignals()}
}

func sendSafety(t *testing.T, turn turnEmitter, params string) {
	t.Helper()
	handled, err := turn.observeExtra(InboundMessage{Method: "model/safetyBuffering/updated", Params: json.RawMessage(params)})
	if !handled || err != nil {
		t.Fatalf("handled=%v err=%v", handled, err)
	}
}

// One Sol review turn sent 55 model/safetyBuffering/updated notifications in
// about a second and each became an empty WARN in Diagnostics (op d12f697f,
// Mon 2026-11-30 14:12 PT). Through the real dispatch (observeExtra) the turn
// now logs no WARN, one INFO with the documented payload values, a second INFO
// only when the reasons change, and records the evidence once.
func TestSafetyBufferingIsNotAWarning(t *testing.T) {
	var records []capturedRecord
	evidence := []seam.Evidence{}
	turn := safetyTurn(&records, &evidence)
	first := `{"threadId":"thread","turnId":"turn","model":"gpt-6.2-sol","useCases":["coding"],"reasons":["cyber"],"showBufferingUi":true,"fasterModel":null}`
	for i := 0; i < 55; i++ {
		sendSafety(t, turn, first)
	}
	sendSafety(t, turn, `{"threadId":"thread","turnId":"turn","model":"gpt-6.2-sol","useCases":["coding"],"reasons":["cyber","bio"],"showBufferingUi":true,"fasterModel":"gpt-6-luna"}`)
	var infos []capturedRecord
	for _, rec := range records {
		if rec.level >= slog.LevelWarn {
			t.Fatalf("safety buffering logged at %s: %q %v", rec.level, rec.msg, rec.attrs)
		}
		if rec.level == slog.LevelInfo {
			infos = append(infos, rec)
		}
	}
	if len(infos) != 2 {
		t.Fatalf("INFO records = %d, want 2 (first + reasons changed)", len(infos))
	}
	if a := infos[0].attrs; a["model"] != "gpt-6.2-sol" || a["reasons"] != "cyber" || a["use_cases"] != "coding" ||
		a["show_buffering_ui"] != "true" || a["faster_model"] != "" || a["count"] != "1" || a["params_shape"] != "" {
		t.Fatalf("first INFO attrs = %v", a)
	}
	if a := infos[1].attrs; a["reasons"] != "cyber,bio" || a["faster_model"] != "gpt-6-luna" || a["count"] != "56" {
		t.Fatalf("changed INFO attrs = %v", a)
	}
	if len(evidence) != 1 {
		t.Fatalf("evidence entries = %d, want 1", len(evidence))
	}
}
