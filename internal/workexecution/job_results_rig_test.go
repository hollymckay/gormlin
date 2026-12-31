package workexecution

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/jobs"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// recoveryRig is a real jobs.Store on a temp home, driven by an Executor without its loop: the test fires the
// recovery retry itself, so an hour of timers runs in moments. It counts what each pass reads.
type recoveryRig struct {
	t     *testing.T
	h     *homes.Homes
	store *jobs.Store
	e     *Executor
	logs  *recordLog

	mu         sync.Mutex
	archived   map[string]bool // parent conversations in the archive
	statusRead int             // parent-status reads
	published  map[seam.OpaqueID]int
	ended      map[string]bool // parent chats whose work ended
	statusErr  map[string]int  // parent chat: parent-status read failures left
}

func newRecoveryRig(t *testing.T) *recoveryRig {
	t.Helper()
	r := &recoveryRig{t: t, logs: &recordLog{}, archived: map[string]bool{},
		published: map[seam.OpaqueID]int{}, ended: map[string]bool{}, statusErr: map[string]int{}}
	log := slog.New(&recordHandler{root: r.logs})
	h, err := homes.Open(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	r.h = h
	r.restart()
	return r
}

// restart is a new process on the same files: a new store and a new executor.
func (r *recoveryRig) restart() {
	log := slog.New(&recordHandler{root: r.logs})
	r.store = jobs.NewStore(r.h, log)
	r.store.SetJobResultResolutionDependencies(rigParents{r}, nil)
	r.e = &Executor{jobResults: r.store, jobPublisher: rigPublisher{r}, log: log}
	r.e.wake.init()
}

func (r *recoveryRig) totalLookups() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.statusRead
}

// Kinds of retained job the rig writes.
const (
	plainJob     = iota // answered in line: no transferred waiter, owes nothing
	deliveredJob        // enrolled with its saved publication: delivered by an earlier run
	owedJob             // enrolled without its publication: an incomplete delivery owed across the restart
	finalHeldJob        // wake outcome unknown: held for the operator, parent chat active
	archivedJob         // finished while its parent chat was archived
)

func (r *recoveryRig) write(id string, kind int) {
	r.t.Helper()
	at := time.Now().UTC()
	target := seam.JobTarget{JobID: seam.OpaqueID(id), JobAttemptID: "attempt"}
	chat := seam.OpaqueID("chat-" + id)
	if kind == archivedJob {
		r.archived[string(chat)] = true
	}
	parent := seam.JobParent{Conversation: seam.ConversationCoordinate{ConversationID: chat, StandingAgentID: "agent"}, OperationID: "op-" + seam.OpaqueID(id)}
	rec := seam.JobRecord{JobTarget: target, ReceiptID: "receipt", State: seam.JobTerminal, Outcome: seam.JobSucceeded, CreatedAt: at, UpdatedAt: at}
	rec.Producer.PrincipalID, rec.Owner.MachineID = "principal", "machine"
	b := struct {
		Record   seam.JobRecord              `json:"record"`
		Waiter   *seam.JobWaiter             `json:"waiter,omitempty"`
		Delivery *seam.JobResultOutboxRecord `json:"result_delivery,omitempty"`
	}{Record: rec}
	if kind != plainJob {
		b.Waiter = &seam.JobWaiter{JobWaiterTarget: seam.JobWaiterTarget{JobWaiterIdentity: seam.JobWaiterIdentity{JobTarget: target, WaiterID: "waiter"}},
			JobForegroundIntent: seam.JobForegroundIntent{Parent: parent}, State: seam.JobWaiterTerminal, TransferCommandID: "detach", TransferReceiptID: "detach-receipt"}
	}
	result := seam.JobTerminalResult{SchemaVersion: seam.JobTerminalResultSchema, Source: target, SourceReceiptID: "receipt", WaiterID: "waiter", Parent: parent, Outcome: seam.JobSucceeded, ObservedAt: at}
	switch kind {
	case deliveredJob:
		b.Delivery = &seam.JobResultOutboxRecord{ResultID: seam.OpaqueID("job-result-" + id), Result: result, State: seam.JobResultEnrolled, Revision: 1, CreatedAt: at, UpdatedAt: at}
		b.Delivery.Publication = &seam.JobResultPublication{ResultID: b.Delivery.ResultID, ReceiptID: "publication-" + b.Delivery.ResultID}
	case owedJob:
		b.Delivery = &seam.JobResultOutboxRecord{ResultID: seam.OpaqueID("job-result-" + id), Result: result, State: seam.JobResultEnrolled, Revision: 1, CreatedAt: at, UpdatedAt: at}
	case finalHeldJob:
		b.Delivery = &seam.JobResultOutboxRecord{ResultID: seam.OpaqueID("job-result-" + id), Result: result, State: seam.JobResultHeld,
			ReasonCode: "job_result_delivery_unknown", Revision: 1, CreatedAt: at, UpdatedAt: at}
	}
	raw, err := json.Marshal(b)
	if err != nil {
		r.t.Fatal(err)
	}
	job := jobfiles.Job{ID: id, Kind: jobs.Kind, Title: id, State: jobfiles.StateDone, CreatedAt: at, UpdatedAt: at, Body: raw}
	job.RecoveryPending, err = jobs.LegacyRecoveryPending(job)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.h.Jobs.Write(job); err != nil {
		r.t.Fatal(err)
	}
}

// pass runs one recovery pass the way the loop does and returns what it read: jobs examined by the recovery
// scan, jobs listed by store-wide scans, and parent status lookups.
func (r *recoveryRig) pass() (examined, listed, lookups int) {
	mark, before := r.logs.len(), r.totalLookups()
	r.e.recoverJobResults(context.Background(), 1)
	for _, rec := range r.logs.since(mark) {
		switch {
		case rec.msg == "job result recovery pass" && rec.attrs["module"] == "jobs":
			examined += asInt(rec.attrs["examined"])
		case rec.msg == "retained jobs scan":
			listed += asInt(rec.attrs["listed"])
		}
	}
	return examined, listed, r.totalLookups() - before
}

// idleHour fires every recovery retry the executor arms for an hour of simulated time and returns how many
// passes ran and how many jobs they read.
func (r *recoveryRig) idleHour() (passes, read int) {
	var elapsed time.Duration
	for {
		at := r.e.retry.next()
		if at.IsZero() {
			return passes, read
		}
		r.e.retry.mu.Lock()
		delay := r.e.retry.recovery.delay
		r.e.retry.mu.Unlock()
		if elapsed += delay; elapsed > time.Hour {
			return passes, read
		}
		r.e.retry.due(at)
		examined, listed, _ := r.pass()
		passes, read = passes+1, read+examined+listed
	}
}

// rigParents reads a parent as active unless the test ended its work or makes the read fail.
type rigParents struct{ r *recoveryRig }

func (p rigParents) ReadJobResultParentStatus(_ context.Context, parent seam.JobParent) (seam.JobResultParentStatus, error) {
	chat := string(parent.Conversation.ConversationID)
	p.r.mu.Lock()
	defer p.r.mu.Unlock()
	p.r.statusRead++
	if p.r.statusErr[chat] > 0 {
		p.r.statusErr[chat]--
		return seam.JobResultParentStatus{State: seam.JobResultParentUnreadable, Cause: "conversation_lookup_failed"}, fmt.Errorf("catalog of %s is busy", chat)
	}
	if p.r.ended[chat] {
		return seam.JobResultParentStatus{State: seam.JobResultParentEnded, EvidenceSource: "dag_attempt_or_run_terminal"}, nil
	}
	return seam.JobResultParentStatus{State: seam.JobResultParentActive, EvidenceSource: "conversation_lookup", Cause: "primary_conversation_present"}, nil
}

// rigPublisher wakes the parent the way the conversation publisher does.
type rigPublisher struct{ r *recoveryRig }

func (p rigPublisher) PublishJobResult(ctx context.Context, id seam.OpaqueID, _ uint64) (seam.JobResultPublication, error) {
	row, _, err := p.r.store.ReadJobResultSource(ctx, id)
	if err != nil {
		return seam.JobResultPublication{}, err
	}
	p.r.mu.Lock()
	defer p.r.mu.Unlock()
	if p.r.archived[string(row.Result.Parent.Conversation.ConversationID)] {
		return seam.JobResultPublication{}, seam.TypedError{Code: seam.CodeConversationMissing, Phase: seam.PhaseValidation,
			Message: "The parent conversation is archived.", UnderlyingCause: seam.UnderlyingCause{Type: "conversation_archived"}}
	}
	p.r.published[id]++
	pub := seam.JobResultPublication{ResultID: id, ReceiptID: "publication-" + id, Wake: seam.WakeAdmission{SchemaVersion: seam.WakeAdmissionSchema,
		WorkOriginID: "wake", CommandID: "command", OperationID: "operation", TraceID: "trace", ReceiptID: "wake-receipt",
		ProducerRevision: 1, WakeSequence: 1, Frame: seam.FrameCoordinate{FrameID: "frame"}}}
	return pub, p.r.store.EnrollQueuedJobResult(ctx, row.Result.Source, pub)
}

// recordLog keeps every record, with its attributes, for the counts above.
type recordLog struct {
	mu   sync.Mutex
	recs []logRec
}

type logRec struct {
	level slog.Level
	msg   string
	attrs map[string]any
}

func (l *recordLog) len() int { l.mu.Lock(); defer l.mu.Unlock(); return len(l.recs) }

func (l *recordLog) since(mark int) []logRec {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]logRec(nil), l.recs[mark:]...)
}

func (l *recordLog) find(msg string) []logRec {
	var out []logRec
	for _, rec := range l.since(0) {
		if rec.msg == msg {
			out = append(out, rec)
		}
	}
	return out
}

type recordHandler struct {
	root *recordLog
	pre  []slog.Attr
}

func (h *recordHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *recordHandler) WithGroup(string) slog.Handler            { return h }
func (h *recordHandler) WithAttrs(as []slog.Attr) slog.Handler {
	return &recordHandler{root: h.root, pre: append(append([]slog.Attr(nil), h.pre...), as...)}
}
func (h *recordHandler) Handle(_ context.Context, rec slog.Record) error {
	attrs := map[string]any{}
	for _, a := range h.pre {
		attrs[a.Key] = a.Value.Any()
	}
	rec.Attrs(func(a slog.Attr) bool { attrs[a.Key] = a.Value.Any(); return true })
	h.root.mu.Lock()
	h.root.recs = append(h.root.recs, logRec{level: rec.Level, msg: rec.Message, attrs: attrs})
	h.root.mu.Unlock()
	return nil
}

func asInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case uint64:
		return int(n)
	}
	return 0
}
