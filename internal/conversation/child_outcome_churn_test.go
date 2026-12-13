package conversation

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// busyConversation appends turns to its own conversation, as other agents do while a child's result is read,
// and holds its second append inside the transcript fsync, with that conversation's state lock taken, until
// release is called: held closes once that append is in flight, so a read made before release is certain to
// overlap an unrelated write instead of hoping the scheduler runs one. stop releases the hold, ends the writer
// and reports its error.
func busyConversation(t *testing.T, ctx context.Context, s *Store, writes *atomic.Uint64) (stop func() error, held <-chan struct{}, release func()) {
	t.Helper()
	other, err := createRootWithTitleSource(ctx, "agent", "Busy", "manual")
	if err != nil {
		t.Fatal(err)
	}
	path, _, err := s.transcriptFiles.path(string(other.ConversationID))
	if err != nil {
		t.Fatal(err)
	}
	inSync, released := make(chan struct{}), make(chan struct{})
	var holdOnce, releaseOnce sync.Once
	release = func() { releaseOnce.Do(func() { close(released) }) }
	previous := transcriptFileSync // replaced before the writer starts and restored after it ends
	transcriptFileSync = func(file *os.File) error {
		if file.Name() == path && writes.Load() >= 1 {
			holdOnce.Do(func() {
				close(inSync)
				<-released
			})
		}
		return previous(file)
	}
	quit, done := make(chan struct{}), make(chan error, 1)
	go func() {
		for generation := int64(1 << 30); ; generation++ {
			select {
			case <-quit:
				done <- nil
				return
			default:
			}
			if err := appendParentTurn(ctx, s, other.ConversationID, generation); err != nil {
				done <- err
				return
			}
			writes.Add(1)
		}
	}()
	var stopOnce sync.Once
	var stopErr error
	stop = func() error {
		stopOnce.Do(func() {
			release()
			close(quit)
			stopErr = <-done
			transcriptFileSync = previous
		})
		return stopErr
	}
	t.Cleanup(func() { _ = stop() })
	return stop, inSync, release
}

// An enrolled child's outcome is read, captured and published while another
// conversation is written continuously, and the read opens no transcript, so
// its cost does not grow with unrelated history.
func TestChildOutcomeDeliveredWhileOthersWrite(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	h, err := homes.Open(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(h, nil)
	if err = s.EnableTranscriptFiles(filepath.Join(root, "transcripts")); err != nil {
		t.Fatal(err)
	}
	manifest := writeColdWorkFixture(t, ctx, s)
	appendHistory(t, ctx, s, manifest.Parent.ConversationID, 20<<20)
	entry := manifest.Entries[0]
	origin := entry.Admission.WorkOriginID
	// The decision is recorded the way a dispatch of this process records it:
	// in its transcript and in the process's work state.
	d := appendRefusedRedispatch(t, ctx, s, manifest)
	work.mu.Lock()
	work.decisions[workDecisionKey{origin, d.Command.CommandID}] = d
	work.decided[d.Command.CommandID] = origin
	work.mu.Unlock()
	t.Cleanup(func() {
		work.mu.Lock()
		delete(work.decisions, workDecisionKey{origin, d.Command.CommandID})
		delete(work.decided, d.Command.CommandID)
		work.mu.Unlock()
	})
	producer, err := s.NewWorkProducer(ctx, entry.Admission.Producer, func(context.Context, seam.WorkProducerIdentity, int64) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	var writes atomic.Uint64
	stop, held, release := busyConversation(t, ctx, s, &writes)
	select {
	case <-held:
	case <-time.After(5 * time.Second):
		t.Fatal("the other conversation's second write did not reach its fsync")
	}
	before := writes.Load()
	start := time.Now()
	page, err := s.ReadChildOutcomeSources(ctx, producer, origin, "", 25)
	readTook := time.Since(start)
	if err != nil || len(page.Sources) != 1 || page.Sources[0].Source.Kind != childSourceAdmission || page.Sources[0].Source.ReceiptID != d.ReceiptID {
		t.Fatalf("outcome read while others write: %+v %v", page, err)
	}
	obs, err := s.CaptureChildResult(ctx, producer, seam.ChildResultCaptureCommand{CommandID: seam.NewOpaqueID(), ProducerRevision: 1,
		ChildWorkOriginID: origin, Source: page.Sources[0].Source})
	if err != nil {
		t.Fatalf("capture while others write: %v", err)
	}
	pub, err := s.PublishChildResult(ctx, producer, seam.ChildResultPublishCommand{CommandID: seam.NewOpaqueID(), ProducerRevision: 1,
		ResultID: obs.ResultID, Parent: manifest.Parent, ExpectedConfigRevision: 1,
		Binding: seam.WorkBindingIntent{ModelBindingID: "binding", AccountID: "account", RouteInstanceID: "route", RouteTypeID: "route-type", VendorModelID: "model",
			ExecutionMode: seam.ExecutionModeOrdinary, CredentialReferenceID: "credential", CredentialSourceID: "credential-source", BillingLaneID: "lane"}})
	during := writes.Load()
	release()
	if stopErr := stop(); stopErr != nil {
		t.Fatal(stopErr)
	}
	if err != nil || pub.ResultID != obs.ResultID {
		t.Fatalf("publication while others write: %+v %v", pub, err)
	}
	if during != before {
		t.Fatalf("%d writes of the other conversation finished while one was held in its fsync", during-before)
	}
	if after := writes.Load(); after == before {
		t.Fatal("the other conversation's held write did not land once released")
	}
	t.Logf("outcome read %v; read, capture and publication finished while another conversation's write was held in its fsync", readTook)
}

// TestWorkerRosterReadsWhileJobsChange holds each roster read inside its first producer open, completes a real
// job write while it is held, then releases it: the read must still answer with its own three rows, not a loading
// page or an error. The hold is the existing producer-opener hook, which then opens the producer exactly as the
// store does without it, so the read takes its usual path; the write is checked to have changed the retained jobs
// before the read is let go.
//
// Every exit, a failed one included, releases the read and joins what it started: the job write, the public call
// and the store's own read (which goes on after a caller is answered "loading"). Each wait, the write and the
// retained-jobs stamps around it included, is bounded by rosterChurnWatchdog. The fixture folder is the test's own,
// not t.TempDir: it is removed only once every one of those has ended, and left in place, with the test failed and
// the stranded work named, if any has not.
func TestWorkerRosterReadsWhileJobsChange(t *testing.T) {
	ctx := context.Background()
	root, err := os.MkdirTemp("", "roster-churn-")
	if err != nil {
		t.Fatal(err)
	}
	var work rosterChurnWork
	t.Cleanup(func() { work.removeWhenJoined(t, root) }) // registered first, so it runs after every other cleanup
	s, h := rosterPrincipalFixtureIn(t, root, []seam.WorkProducerIdentity{rosterOwner("p", "a", "parent-a"), rosterOwner("p", "b", "parent-b"), rosterOwner("p", "c", "parent-c")})
	var gate atomic.Pointer[rosterReadGate]
	s.SetWorkerRosterProducerOpener(func(ctx, lifetime context.Context, wanted seam.WorkProducerIdentity) (*WorkProducer, error) {
		if g := gate.Swap(nil); g != nil { // the first producer this read opens
			close(g.held)
			<-g.released
		}
		producer, _, _, err := s.OpenMessageWorkProducer(ctx, lifetime, wanted.ResourceID)
		return producer, err
	})
	for i := 0; i < rosterChurnReads; i++ {
		heldRosterReadAcrossWrite(t, ctx, s, h, &gate, &work, i)
	}
}

func heldRosterReadAcrossWrite(t *testing.T, ctx context.Context, s *Store, h *homes.Homes, gate *atomic.Pointer[rosterReadGate], work *rosterChurnWork, i int) {
	t.Helper()
	g := newRosterReadGate()
	gate.Store(g)
	var page seam.WorkerRosterPage
	var readErr, writeErr error
	var changed bool
	answered, wrote := make(chan struct{}), closedChannel()
	defer func() { // every exit: let the read go, then join the write, this call and the store's read
		gate.CompareAndSwap(g, nil)
		g.release()
		work.join(t, wrote, fmt.Sprintf("the job write of read %d", i))
		if work.join(t, answered, fmt.Sprintf("the roster call of read %d", i)) {
			for _, done := range activeRosterReads(s) { // registered before the call can answer
				work.join(t, done, fmt.Sprintf("the store's roster read behind read %d", i))
			}
		}
	}()
	go func() {
		defer close(answered)
		page, readErr = s.ReadWorkerRoster(ctx, "p", "", "", 10)
	}()
	select {
	case <-g.held:
	case <-answered:
		t.Fatalf("roster read %d answered without opening a producer: %d rows, loading %v, %v", i, len(page.Rows), page.Loading, readErr)
	case <-time.After(rosterChurnWatchdog):
		t.Fatalf("roster read %d neither opened a producer nor answered within %v", i, rosterChurnWatchdog)
	}
	wrote = make(chan struct{})
	go func() { // the stamps take the jobs lock too, so they run under the watchdog with the write
		defer close(wrote)
		before := h.Jobs.RetainedStamp()
		writeErr = h.Jobs.Write(jobfiles.Job{ID: "busy-command", Kind: "command", State: jobfiles.StateRunning, Title: string(rune('a' + i%26))})
		changed = h.Jobs.RetainedStamp() != before
	}()
	select {
	case <-wrote:
	case <-time.After(rosterChurnWatchdog):
		t.Fatalf("job write during roster read %d did not finish within %v while the read was held: the write waits on the read", i, rosterChurnWatchdog)
	}
	if writeErr != nil {
		t.Fatalf("job write during roster read %d: %v", i, writeErr)
	}
	if !changed {
		t.Fatalf("job write during roster read %d did not change the retained jobs", i)
	}
	g.release()
	select { // ReadWorkerRoster answers within rosterAnswerBudget, "loading" if its read is not done by then
	case <-answered:
	case <-time.After(rosterChurnWatchdog):
		t.Fatalf("roster read %d did not answer within %v of its release", i, rosterChurnWatchdog)
	}
	if readErr != nil || page.Loading || len(page.Rows) != 3 {
		t.Fatalf("roster read %d held across a job write: %d rows, loading %v, %v", i, len(page.Rows), page.Loading, readErr)
	}
}

// rosterChurnWork records work a held read started that did not end within rosterChurnWatchdog, so the fixture
// folder it may still be using is not removed under it.
type rosterChurnWork struct {
	mu       sync.Mutex
	stranded []string
}

// join waits for what closes done. If it has not closed after rosterChurnWatchdog, the test fails naming what, and
// what is kept as stranded.
func (w *rosterChurnWork) join(t *testing.T, done <-chan struct{}, what string) bool {
	t.Helper()
	select {
	case <-done:
		return true
	case <-time.After(rosterChurnWatchdog):
		w.mu.Lock()
		w.stranded = append(w.stranded, what)
		w.mu.Unlock()
		t.Errorf("%s had not ended %v after the roster read was released", what, rosterChurnWatchdog)
		return false
	}
}

// removeWhenJoined removes root once nothing is stranded, retrying while Windows still holds a file in it, and
// leaves it in place otherwise.
func (w *rosterChurnWork) removeWhenJoined(t *testing.T, root string) {
	t.Helper()
	w.mu.Lock()
	stranded := append([]string(nil), w.stranded...)
	w.mu.Unlock()
	if len(stranded) > 0 {
		t.Errorf("left %s in place: %d piece(s) of work did not end: %v", root, len(stranded), stranded)
		return
	}
	var err error
	for wait := 10 * time.Millisecond; ; wait *= 2 {
		if err = os.RemoveAll(root); err == nil || wait > 2*time.Second {
			break
		}
		time.Sleep(wait)
	}
	if err != nil {
		t.Errorf("removing the roster churn fixture %s: %v", root, err)
	}
}

// activeRosterReads is the done channel of each roster read the store is still running, including one whose
// callers were already answered "loading".
func activeRosterReads(s *Store) []chan struct{} {
	s.rosterFlights.mu.Lock()
	defer s.rosterFlights.mu.Unlock()
	var done []chan struct{}
	for _, f := range s.rosterFlights.active {
		done = append(done, f.done)
	}
	return done
}

func closedChannel() chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}

// rosterReadGate holds one roster read inside its first producer open: held closes once the read is there, and the
// read goes on when release is called.
type rosterReadGate struct {
	held, released chan struct{}
	once           sync.Once
}

func newRosterReadGate() *rosterReadGate {
	return &rosterReadGate{held: make(chan struct{}), released: make(chan struct{})}
}

func (g *rosterReadGate) release() { g.once.Do(func() { close(g.released) }) }

const (
	// rosterChurnReads is how many held reads the test makes, each with its own job write.
	rosterChurnReads = 20
	// rosterChurnWatchdog bounds the job write while a read is held, and each wait for work a held read started.
	rosterChurnWatchdog = 10 * time.Second
)
