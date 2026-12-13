package conversation

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// lockTestConversation gives files a small conversation of its own: root and
// an empty head, so turns can be committed to it.
func lockTestConversation(t *testing.T, files *TranscriptFiles, id string) {
	t.Helper()
	ctx, now := context.Background(), time.Now().UTC()
	if err := files.AppendFact(ctx, id, factRoot, ConversationRoot{StandingAgentID: "agent:prime:main", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := files.AppendFact(ctx, id, factHead, makeHead(id, "head-0-"+id, 0, "", now)); err != nil {
		t.Fatal(err)
	}
}

// finishWithin fails the test when fn does not return in time, which is how a
// lock-order deadlock shows. On a timeout it calls unblock (if any) and waits
// for fn to return before failing, so the test's cleanup never runs under a
// worker that is still appending or logging. A worker that will not come back
// even then is stuck for good: it panics from its own goroutine, which ends the
// test binary at once instead of tearing down files and hooks beneath it.
func finishWithin(t *testing.T, limit time.Duration, what string, fn func(), unblock ...func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	select {
	case <-done:
		return
	case <-time.After(limit):
	}
	for _, u := range unblock {
		u()
	}
	joinOrAbort(done, what)
	t.Fatalf("%s did not finish within %s", what, limit)
}

// workerJoinGrace is how long a timed-out worker gets to return once it has
// been unblocked before the binary is aborted.
const workerJoinGrace = 2 * time.Minute

// joinOrAbort waits for done; if it does not close within workerJoinGrace, it
// panics from a fresh goroutine, which skips every cleanup.
func joinOrAbort(done <-chan struct{}, what string) {
	select {
	case <-done:
	case <-time.After(workerJoinGrace):
		stuck := make(chan struct{})
		go func() {
			panic(fmt.Sprintf("%s: worker still running %s after it was unblocked; aborting before teardown", what, workerJoinGrace))
		}()
		<-stuck
	}
}

// A cold parse of a 30+ MB transcript holds only that conversation's lock: an
// append and a ReadFact in another conversation finish while it runs.
// GORMLIN_COLD_LOAD_TURNS (default 700, about 31 MB) sizes the fixture.
//
// The overlap is made, not hoped for: the cold ReadFact is parked in the middle
// of its parse, with the file open and every lock the parse takes still held
// (parkColdParse), the test checks the conversation's lock is held, and the
// other conversation must finish its appends and reads before the cold call is
// let go. A shared lock, whether held for the whole call or only while parsing,
// would hang them, which the watchdog reports; disk speed decides nothing. Both
// workers are joined before teardown. The rounds' times, split into fsync and
// the rest, are logged for diagnosis.
func TestColdLoadOfOneConversationDoesNotDelayAnother(t *testing.T) {
	turns := 700
	if v := os.Getenv("GORMLIN_COLD_LOAD_TURNS"); v != "" {
		turns, _ = strconv.Atoi(v)
	}
	dir := t.TempDir()
	size := writeProfileTranscript(t, dir, 0, turns, time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC))
	t.Logf("cold transcript: %.1f MB", float64(size)/(1<<20))
	if turns >= 700 && size < 25<<20 {
		t.Fatalf("fixture is %d bytes, want at least 25 MB", size)
	}
	files, err := NewTranscriptFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cold, other := context.Background(), profileConversationID(0), "warm-conversation"
	lockTestConversation(t, files, other)
	var head Head
	if _, err := files.ReadFact(ctx, other, factHead, &head); err != nil {
		t.Fatal(err)
	}
	loadsBefore := files.loads.Load()
	syncs := timeTranscriptSyncs(t)
	parked, release := parkColdParse(t, cold)

	type loaded struct {
		took time.Duration
		err  error
	}
	// Looked up before the cold call starts: convEntry takes the store's lock
	// registry mutex, and a regression that held it while parsing would block
	// the test here, ahead of the watchdog and with the gate still shut.
	// Entries are never removed, so this is the lock the cold call takes.
	coldLock := &files.convEntry(cold).state
	finished := make(chan loaded, 1)
	coldDone := make(chan struct{})
	// Registered after the sync clock and the park, so it runs before either
	// is undone and before the temp dir goes: the cold worker is let go and
	// joined first.
	t.Cleanup(func() { release(); joinOrAbort(coldDone, "cold ReadFact") })
	go func() {
		defer close(coldDone)
		began := time.Now()
		var h Head
		_, err := files.ReadFact(ctx, cold, factHead, &h)
		finished <- loaded{time.Since(began), err}
	}()
	select {
	case <-parked:
	case result := <-finished:
		t.Fatalf("cold ReadFact returned (%v after %s) without parsing; the parse never reached its parked point", result.err, result.took)
	case <-time.After(2 * time.Minute):
		t.Fatal("cold parse did not reach its parked point within 2m")
	}
	if coldLock.TryLock() {
		coldLock.Unlock()
		t.Fatal("cold parse is parked but does not hold its conversation's lock; the test would prove nothing")
	}

	const rounds = 3
	finishWithin(t, 30*time.Second, "append and read in another conversation while the cold parse holds its lock", func() {
		for generation := int64(1); generation <= rounds; generation++ {
			began, before := time.Now(), syncs.read()
			if err := appendProfileTurn(files, other, generation); err != nil {
				t.Error(err)
				return
			}
			if _, err := files.ReadFact(ctx, other, factHead, &head); err != nil {
				t.Error(err)
				return
			}
			took, synced := time.Since(began), syncs.since(before)
			t.Logf("round %d while the cold parse was held: %s, %s of it in %d fsyncs", generation, took, synced.total, synced.count)
		}
	}, release)
	if t.Failed() {
		return
	}
	select {
	case result := <-finished:
		t.Fatalf("cold ReadFact finished while parked (%v)", result.err)
	default:
	}
	release()
	var result loaded
	finishWithin(t, 2*time.Minute, "cold ReadFact after release", func() { result = <-finished })
	if result.err != nil {
		t.Fatal(result.err)
	}
	if got := files.loads.Load() - loadsBefore; got != 1 {
		t.Fatalf("cold conversation parsed %d times, want once", got)
	}
	t.Logf("cold ReadFact %s including the park; %d append+read rounds in the other conversation finished while it held its lock", result.took, rounds)
}

// parkColdParse stops the first parse of conversation id part-way through its
// file (after the first line, through transcriptParseHook), while it still
// holds the conversation's lock and whatever the parse itself takes. parked
// closes when it stops there; release lets it go. The hook is restored on
// cleanup; the caller releases and joins its worker before that.
func parkColdParse(t *testing.T, id string) (parked <-chan struct{}, release func()) {
	t.Helper()
	parkedCh, gate := make(chan struct{}), make(chan struct{})
	var parkOnce, releaseOnce sync.Once
	previous := transcriptParseHook
	transcriptParseHook = func(conversationID string) {
		if conversationID != id {
			return
		}
		first := false
		parkOnce.Do(func() { first = true; close(parkedCh) })
		if first {
			<-gate
		}
	}
	release = func() { releaseOnce.Do(func() { close(gate) }) }
	t.Cleanup(func() { release(); transcriptParseHook = previous })
	return parkedCh, release
}

// Whatever one conversation's locks hold, another conversation commits,
// reads, appends and archives at once.
func TestHeldConversationLocksDoNotBlockAnotherConversation(t *testing.T) {
	files, id, req := localCommitFixture(t)
	held := "held-conversation"
	lockTestConversation(t, files, held)
	unlockCommit := files.lockCommit(held, "test")
	unlockState := files.lockConv(held, "test")
	defer func() { unlockState(); unlockCommit() }()
	finishWithin(t, 5*time.Second, "commit, reads and archive of another conversation", func() {
		ctx := context.Background()
		if _, err := commitPairCore(ctx, req); err != nil {
			t.Error(err)
			return
		}
		var head Head
		if found, err := files.ReadFact(ctx, id, factHead, &head); err != nil || !found || head.Generation != 1 {
			t.Errorf("read head: %+v found=%v err=%v", head, found, err)
		}
		if _, _, err := files.Activity(ctx, id); err != nil {
			t.Error(err)
		}
		if _, err := files.conversationFacts(ctx, seam.OpaqueID(id), nil); err != nil {
			t.Error(err)
		}
		if err := files.moveToArchive(id); err != nil {
			t.Error(err)
		}
	})
}

// A commit and an archive of the same conversation take the commit lock and
// then the state lock, so they finish in either order and never deadlock.
func TestArchiveAndCommitShareOneLockOrder(t *testing.T) {
	for round := 0; round < 25; round++ {
		files, id, req := localCommitFixture(t)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); _, _ = commitPairCore(context.Background(), req) }()
		go func() { defer wg.Done(); _ = files.moveToArchive(id) }()
		finishWithin(t, 10*time.Second, fmt.Sprintf("commit and archive (round %d)", round), wg.Wait)
	}
}

// Operations that need two conversations take their locks in sorted id order,
// whichever order the caller names them in; a branch-shaped copy runs in both
// directions at once next to unrelated reads.
func TestTwoConversationOperationsDoNotDeadlock(t *testing.T) {
	files, err := NewTranscriptFiles(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, id := range []string{"a", "b", "c", "d"} {
		lockTestConversation(t, files, id)
	}
	for _, id := range []string{"a", "b"} {
		for g := int64(1); g <= 3; g++ {
			if err := appendProfileTurn(files, id, g); err != nil {
				t.Fatal(err)
			}
		}
	}
	finishWithin(t, 20*time.Second, "opposite-order lockConvs", func() {
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				for n := 0; n < 200; n++ {
					if i%2 == 0 {
						files.lockConvs("test", "a", "b", "a")()
					} else {
						files.lockConvs("test", "b", "a")()
					}
				}
			}(i)
		}
		wg.Wait()
	})
	copyHistory := func(from, to string) error {
		_, messages, err := files.committedSnapshot(ctx, from)
		if err != nil {
			return err
		}
		for i := range messages {
			messages[i].ConversationID = to
			messages[i].MessageID = to + "-" + messages[i].MessageID
		}
		refs, err := files.AppendCopiedMessages(ctx, to, messages)
		if err == nil && len(refs) != len(messages) {
			err = fmt.Errorf("copied %d of %d messages", len(refs), len(messages))
		}
		return err
	}
	finishWithin(t, 20*time.Second, "concurrent branch copies", func() {
		var wg sync.WaitGroup
		errs := make(chan error, 4)
		for _, pair := range [][2]string{{"a", "c"}, {"b", "d"}} {
			wg.Add(1)
			go func(from, to string) { defer wg.Done(); errs <- copyHistory(from, to) }(pair[0], pair[1])
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			var head Head
			for _, id := range []string{"a", "b", "c", "d", "a", "b"} {
				if _, err := files.ReadFact(ctx, id, factHead, &head); err != nil {
					errs <- err
				}
			}
		}()
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Error(err)
			}
		}
	})
}

// refreshTranscriptFiles never drops the parsed state a goroutine is in the
// middle of using: it waits for that conversation's lock, then drops it.
func TestRefreshWaitsForAConversationMidAppend(t *testing.T) {
	files, err := NewTranscriptFiles(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	lockTestConversation(t, files, "busy")
	lockTestConversation(t, files, "idle")
	for _, id := range []string{"busy", "idle"} {
		unlock := files.lockConv(id, "test")
		_, _, _, _ = files.state(id)
		unlock()
	}
	if files.openState("busy") == nil || files.openState("idle") == nil {
		t.Fatal("fixture conversations are not open")
	}
	unlock := files.lockConv("busy", "test")
	done := make(chan struct{})
	go func() { refreshTranscriptFiles(files); close(done) }()
	select {
	case <-done:
		t.Fatal("refresh finished while a conversation was locked")
	case <-time.After(100 * time.Millisecond):
	}
	if files.openState("busy") == nil {
		t.Fatal("refresh dropped a state that was in use")
	}
	unlock()
	finishWithin(t, 5*time.Second, "refresh after unlock", func() { <-done })
	if files.openState("busy") != nil || files.openState("idle") != nil {
		t.Fatal("refresh left parsed states behind")
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// A wait of 250 ms or a hold of 500 ms is logged with who and where.
func TestSlowConversationLockIsLogged(t *testing.T) {
	var logs syncBuffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo})))
	defer slog.SetDefault(previous)
	files, err := NewTranscriptFiles(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	unlock := files.lockConv("slow", "holder")
	waited := make(chan struct{})
	go func() { files.lockConv("slow", "waiter")(); close(waited) }()
	time.Sleep(550 * time.Millisecond)
	unlock()
	<-waited
	files.lockConv("quick", "quick")()
	out := logs.String()
	for _, want := range []string{"conversation transcript lock slow", "conversation_id=slow", "site=holder", "site=waiter", "wait_ms=", "hold_ms="} {
		if !strings.Contains(out, want) {
			t.Fatalf("log lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "conversation_id=quick") {
		t.Fatalf("a fast lock was logged:\n%s", out)
	}
}

// Long run for CI: many conversations committing, reading, archiving and being
// refreshed at once under the race detector. Skipped unless asked for.
//
//	GORMLIN_LOCK_STRESS=1 [GORMLIN_LOCK_STRESS_SECONDS=30] go test -race -count=1 -run TestTranscriptLockStress ./internal/conversation
func TestTranscriptLockStress(t *testing.T) {
	if os.Getenv("GORMLIN_LOCK_STRESS") == "" {
		t.Skip("set GORMLIN_LOCK_STRESS=1 to run the transcript lock stress test")
	}
	seconds := 20
	if v := os.Getenv("GORMLIN_LOCK_STRESS_SECONDS"); v != "" {
		seconds, _ = strconv.Atoi(v)
	}
	files, err := NewTranscriptFiles(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	const conversations = 8
	ids := make([]string, conversations)
	for i := range ids {
		ids[i] = fmt.Sprintf("stress-%d", i)
		lockTestConversation(t, files, ids[i])
	}
	deadline := time.Now().Add(time.Duration(seconds) * time.Second)
	var wg sync.WaitGroup
	fail := make(chan error, 64)
	run := func(fn func(i int) error) {
		for i := 0; i < conversations; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				for n := 0; time.Now().Before(deadline); n++ {
					if err := fn(i); err != nil {
						select {
						case fail <- err:
						default:
						}
						return
					}
				}
			}(i)
		}
	}
	generation := make([]int64, conversations) // one writer goroutine per conversation
	run(func(i int) error {                    // commit-shaped writer: commit lock, then appends under it
		unlock := files.lockCommit(ids[i], "stress")
		defer unlock()
		generation[i]++
		return appendProfileTurn(files, ids[i], generation[i])
	})
	run(func(i int) error { // readers
		var head Head
		if _, err := files.ReadFact(ctx, ids[i], factHead, &head); err != nil {
			return err
		}
		_, _, err := files.Activity(ctx, ids[(i+1)%conversations])
		return err
	})
	run(func(i int) error { // two-conversation locks
		files.lockConvs("stress", ids[i], ids[(i+3)%conversations])()
		return nil
	})
	wg.Add(1)
	go func() { // whole-store passes
		defer wg.Done()
		for time.Now().Before(deadline) {
			refreshTranscriptFiles(files)
			if _, err := files.ConversationIDs(ctx); err != nil {
				select {
				case fail <- err:
				default:
				}
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	finishWithin(t, time.Duration(seconds+60)*time.Second, "stress run", wg.Wait)
	close(fail)
	for err := range fail {
		t.Error(err)
	}
}
