package conversation

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type restoreFixture struct {
	t  *testing.T
	f  *TranscriptFiles
	id string
}

func TestCheckTranscriptTailReadsOnlyPlainTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	if err := os.WriteFile(path, []byte("a complete line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bytes, err := checkTranscriptTail(path, "transcript-id", 1)
	if err != nil || bytes != 1 {
		t.Fatalf("complete tail bytes=%d err=%v", bytes, err)
	}
	if err := os.WriteFile(path, []byte("a torn line"), 0o600); err != nil {
		t.Fatal(err)
	}
	bytes, err = checkTranscriptTail(path, "transcript-id", 1)
	if err == nil || bytes != 1 {
		t.Fatalf("torn tail bytes=%d err=%v", bytes, err)
	}
}

func newRestoreFixture(t *testing.T) *restoreFixture {
	t.Helper()
	f, err := NewTranscriptFiles(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &restoreFixture{t: t, f: f, id: "restore-regression"}
}

func (s *restoreFixture) queue(id string, seq int64, epoch, content string) {
	s.t.Helper()
	item := seam.InboxItem{ItemID: seam.OpaqueID(id), ConversationID: seam.OpaqueID(s.id), Origin: "operator",
		Content: seam.TextContent(content), State: "pending", ArrivalSequence: seq, CreatedAt: time.Now().UTC()}
	var replay *inboxReplay
	if epoch != "" {
		replay, item.Send = &inboxReplay{Epoch: seam.OpaqueID(epoch), Kind: "operator"}, &seam.SendCommand{}
	}
	if err := s.f.AppendFact(context.Background(), s.id, factInboxQueue, replayQueueLine(item, replay)); err != nil {
		s.t.Fatal(err)
	}
}

func (s *restoreFixture) compare(t *testing.T) []restoredInboxItem {
	t.Helper()
	f, err := NewTranscriptFiles(s.f.root)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := f.summaries(context.Background())
	if err != nil || len(entries) != 1 {
		t.Fatalf("summary entries=%d err=%v", len(entries), err)
	}
	oldRows, oldErr := f.readInboxRestore(context.Background(), s.id, false)
	newRows, _, newErr := f.readInboxRestoreNewest(context.Background(), s.id, false, entries[0].sum)
	if fmt.Sprint(oldErr) != fmt.Sprint(newErr) || !reflect.DeepEqual(oldRows, newRows) {
		t.Fatalf("restore changed: old=%+v err=%v new=%+v err=%v", oldRows, oldErr, newRows, newErr)
	}
	return newRows
}

func TestChunkedInboxRestoreKeepsOlderEvidence(t *testing.T) {
	tests := []struct {
		name  string
		build func(*restoreFixture)
		want  string
	}{
		{"claim before edit", func(s *restoreFixture) {
			s.queue("a", 1, "", "a")
			_ = s.f.AppendFact(context.Background(), s.id, factInboxClaim, inboxClaimFact{ClaimID: "c", Items: []seam.OpaqueID{"a"}, Operation: "opA"})
			s.queue("a", 1, "", "edited")
		}, "opA"},
		{"handoff before requeue", func(s *restoreFixture) {
			s.queue("a", 1, "", "a")
			accepted, _ := json.Marshal(seam.Accepted{Envelope: seam.Envelope{OperationID: "op1"}, InboxItems: []seam.InboxItem{{ItemID: "a", Boundary: "turn_start", Sequence: 3}}})
			if _, err := s.f.AppendAdmission(context.Background(), s.id, "op1", 1, accepted, seam.AcceptedOrigin{Kind: "local-gui"}); err != nil {
				s.t.Fatal(err)
			}
			s.queue("a", 1, "", "requeued")
		}, "op1"},
		{"review before requeue", func(s *restoreFixture) {
			s.queue("a", 1, "", "a")
			_ = s.f.AppendFact(context.Background(), s.id, factInboxQueue, inboxQueueLine{Op: inboxLineReview, ItemID: "a", Cause: inboxDeliveryUnknown + "_reviewed"})
			s.queue("a", 1, "", "requeued")
		}, "host_interrupted_delivery_unknown_reviewed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newRestoreFixture(t)
			tc.build(s)
			rows := s.compare(t)
			if len(rows) != 1 || string(rows[0].item.OperationID) != tc.want && rows[0].item.Cause != tc.want {
				t.Fatalf("unexpected restored item: %+v want=%q", rows, tc.want)
			}
		})
	}
}

func TestChunkedInboxRestoreUsesFirstQueueArrival(t *testing.T) {
	s := newRestoreFixture(t)
	s.queue("a", 7, "E1", "a")
	s.queue("b", 8, "E1", "b")
	s.queue("c", 9, "E1", "c")
	s.queue("b", 2, "E1", "b edited")
	rows := s.compare(t)
	for i, want := range []string{"a", "b", "c"} {
		if string(rows[i].item.ItemID) != want {
			t.Fatalf("arrival[%d]=%s want %s; rows=%+v", i, rows[i].item.ItemID, want, rows)
		}
	}
}

func TestChunkedInboxRestorePreservesReplayEpochAcrossSettledQueue(t *testing.T) {
	s := newRestoreFixture(t)
	s.queue("settled", 1, "E1", "settled")
	if err := s.f.AppendFact(context.Background(), s.id, factInboxQueue,
		inboxQueueLine{Op: inboxLineSettle, ItemID: "settled"}); err != nil {
		t.Fatal(err)
	}
	s.queue("live", 2, "", "live")
	s.queue("replay", 3, "E1", "replay")
	rows := s.compare(t)
	if len(rows) != 2 || string(rows[0].item.ItemID) != "replay" || string(rows[1].item.ItemID) != "live" {
		t.Fatalf("settled replay epoch order = %+v, want [replay live]", rows)
	}
}

func TestChunkedInboxRestoreToleratesTornTail(t *testing.T) {
	s := newRestoreFixture(t)
	s.queue("waiting", 1, "", "waiting")
	appendTornTranscriptTail(t, s.f, s.id)
	rows := s.compare(t)
	if len(rows) != 1 || string(rows[0].item.ItemID) != "waiting" {
		t.Fatalf("restore after torn tail = %+v, want waiting item", rows)
	}
}

func TestAdmissionSweepFindsOpenAdmissionBeforeTornTail(t *testing.T) {
	ctx := context.Background()
	s := newRestoreFixture(t)
	accepted, err := json.Marshal(seam.Accepted{Envelope: seam.Envelope{OperationID: "open-op"}, ConversationID: seam.OpaqueID(s.id),
		State: seam.AcceptanceAccepted})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.f.AppendAdmission(ctx, s.id, "open-op", 1, accepted, seam.AcceptedOrigin{Kind: "local-gui"}); err != nil {
		t.Fatal(err)
	}
	appendTornTranscriptTail(t, s.f, s.id)
	files, err := NewTranscriptFiles(s.f.root)
	if err != nil {
		t.Fatal(err)
	}
	settled, failed, err := files.SettleUnfinishedAdmissions(ctx, nil)
	if err != nil || failed != 0 || settled != 1 {
		t.Fatalf("sweep after torn tail settled=%d failed=%d err=%v", settled, failed, err)
	}
	results, _, _, err := files.TerminalResults(ctx, s.id)
	if err != nil || len(results) != 1 || results[0].OperationID != "open-op" {
		t.Fatalf("recovered results=%+v err=%v", results, err)
	}
}

func appendTornTranscriptTail(t *testing.T, files *TranscriptFiles, id string) {
	t.Helper()
	path, _, err := files.path(id)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = file.Write([]byte(`{"version":1,"entry_id":"crashed-mid-json"`)); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err = file.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestChunkedInboxRestoreKeepsReplayClaimAcrossEdit(t *testing.T) {
	s := newRestoreFixture(t)
	if err := s.f.AppendFact(context.Background(), s.id, factRoot, ConversationRoot{StandingAgentID: "agent", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if err := s.f.AppendFact(context.Background(), s.id, factHead, Head{ConversationID: s.id, HeadID: "h0", Generation: 0}); err != nil {
		t.Fatal(err)
	}
	s.queue("a", 1, "E1", "a")
	if err := s.f.AppendFact(context.Background(), s.id, factInboxClaim, inboxClaimFact{ClaimID: "c", Items: []seam.OpaqueID{"a"}, Operation: "opA"}); err != nil {
		t.Fatal(err)
	}
	s.queue("a", 1, "E1", "edited during claim")
	rows := s.compare(t)
	if len(rows) != 1 || rows[0].item.State != seam.InboxStateFailed || rows[0].item.OperationID != "opA" {
		t.Fatalf("claimed replay must not be reoffered: %+v", rows)
	}
}

// TestLiteSummaryLeavesTheFirstTurnOutOfTheHead: a summary is made from a
// file's head and its newest lines. The first turn's admission and queued
// item precede the first message line, but their result and settlement follow
// it; when the newest lines do not reach back to them, a head that kept the
// opening lines summarized a closed turn as open, and boot recovery failed the
// transcript looking for lines the summary promised.
func TestLiteSummaryLeavesTheFirstTurnOutOfTheHead(t *testing.T) {
	for _, queued := range []bool{false, true} { // most transcripts open with the admission; some with the queued item
		t.Run(fmt.Sprintf("queued=%v", queued), func(t *testing.T) { liteSummaryFirstTurnCase(t, queued) })
	}
}

func liteSummaryFirstTurnCase(t *testing.T, queued bool) {
	ctx := context.Background()
	s := newRestoreFixture(t)
	var items []seam.InboxItem
	if queued {
		s.queue("a", 1, "", "a")
		items = []seam.InboxItem{{ItemID: "a", Boundary: "turn_start", Sequence: 1}}
	}
	accepted, err := json.Marshal(seam.Accepted{Envelope: seam.Envelope{OperationID: "op1"}, ConversationID: seam.OpaqueID(s.id),
		State: seam.AcceptanceAccepted, InboxItems: items})
	if err != nil {
		t.Fatal(err)
	}
	admission, err := s.f.AppendAdmission(ctx, s.id, "op1", 1, accepted, seam.AcceptedOrigin{Kind: "local-gui"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.f.AppendMessage(ctx, Message{MessageID: "m1", ConversationID: s.id, Content: json.RawMessage(`{"blocks":[]}`)}, 1, "user", "op1"); err != nil {
		t.Fatal(err)
	}
	payload, err := interruptedResultPayload(s.id, AdmissionLine{OperationID: "op1", Generation: 1, Accepted: accepted, EntryID: admission.EntryID}, interruptedStop{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.f.AppendResult(ctx, s.id, "op1", 1, payload, nil, nil); err != nil {
		t.Fatal(err)
	}
	if queued {
		if err = s.f.AppendFact(ctx, s.id, factInboxQueue, inboxQueueLine{Op: inboxLineSettle, ItemID: "a"}); err != nil {
			t.Fatal(err)
		}
	}
	filler := strings.Repeat("x", 8<<10)
	for i := 0; i < 2*liteTailBytes/len(filler); i++ { // push the closing lines out of the tail
		if err = s.f.AppendFact(ctx, s.id, "test_filler", filler); err != nil {
			t.Fatal(err)
		}
	}
	forgetSummary(s.f.root, s.id) // a booting process holds no summary: it is made from the head and tail
	files, err := NewTranscriptFiles(s.f.root)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := files.summaries(ctx)
	if err != nil || len(entries) != 1 {
		t.Fatalf("summary entries=%d err=%v", len(entries), err)
	}
	if sum := entries[0].sum; sum.Lines >= 67 {
		t.Fatalf("summary read %d lines; the closing lines must lie outside the head and tail", sum.Lines)
	} else if len(sum.OpenAdmissions) != 0 || len(sum.WaitingInbox) != 0 {
		t.Fatalf("closed first turn summarized as open: admissions=%v waiting=%v", sum.OpenAdmissions, sum.WaitingInbox)
	}
	if _, _, failed, err := files.UnclaimedInboxItems(ctx); err != nil || failed != 0 {
		t.Fatalf("inbox restore failed=%d err=%v", failed, err)
	}
	if settled, failed, err := files.SettleUnfinishedAdmissions(ctx, nil); err != nil || failed != 0 || settled != 0 {
		t.Fatalf("admission sweep settled=%d failed=%d err=%v", settled, failed, err)
	}
}
