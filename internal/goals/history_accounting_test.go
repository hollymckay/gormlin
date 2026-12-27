package goals

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/homes/homestest"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Seen 2026-12-26: 26 usage records of one completion, 22 MB of requests each, were all held in memory. Only the newest
// keeps its requests there; the file keeps every record, and saves after such a load add to it as before.
func TestReplacedUsageRecordIsHeldWithoutItsRequests(t *testing.T) {
	ctx, root := context.Background(), t.TempDir()
	h, err := homestest.Open(t, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(h, nil, nil)
	apply := func(c seam.GoalCommand) seam.GoalReceipt {
		t.Helper()
		c.SchemaVersion = seam.SchemaGoalsApply
		r, err := store.ApplyGoal(ctx, c, seam.GoalCommandContext{Actor: seam.GoalActorOperator, PrincipalID: "p1", DirectHumanRequest: true})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	created := apply(seam.GoalCommand{CommandID: "k1", Action: seam.GoalCreate, Spec: &seam.GoalSpec{Objective: "ship",
		Target: seam.GoalTarget{StandingAgentID: "a1", Original: seam.ConversationCoordinate{ConversationID: "c1", StandingAgentID: "a1", HeadID: "h1"}}}})
	done := apply(seam.GoalCommand{CommandID: "k2", Action: seam.GoalComplete, GoalID: created.GoalID, GoalRevision: created.Revision,
		Completion: &seam.GoalCompletion{Summary: "shipped"}})
	record := func(id seam.OpaqueID, state string, request seam.GoalAttemptAccounting) {
		t.Helper()
		total := int64(7)
		request.Membership.AttemptID = "att1"
		got, err := store.AppendGoalAccountingSnapshot(ctx, seam.GoalAccountingSnapshot{SnapshotID: id, GoalID: created.GoalID, CompletionReceiptID: done.ReceiptID,
			GoalRevision: done.Revision, EvidenceFingerprint: string(id), State: state, Accounting: seam.GoalAccountingView{Counters: seam.UsageCounters{TotalTokens: &total},
				Attempts: []seam.GoalAttemptAccounting{request}, Breakdowns: []seam.GoalIdentityAccounting{{WorkRole: "primary", VendorID: "v1", AccountID: "acc1", RouteID: "r1", ModelID: "m1",
					AttemptIDs: []seam.OpaqueID{"att1"}, Counters: seam.UsageCounters{TotalTokens: &total}}}}})
		if err != nil || got.SnapshotID != id {
			t.Fatalf("record %s: %v, kept %s", id, err, got.SnapshotID)
		}
	}
	check := func(when string, ids ...seam.OpaqueID) {
		t.Helper()
		g, err := store.load(created.GoalID)
		if err != nil || len(g.body.Accounting) != len(ids) {
			t.Fatalf("%s: %v, %d records, want %d", when, err, len(g.body.Accounting), len(ids))
		}
		for i, r := range g.body.Accounting {
			requests := 0
			if i == len(ids)-1 {
				requests = 1
			}
			if r.SnapshotID != ids[i] || *r.Accounting.Counters.TotalTokens != 7 || len(r.Accounting.Attempts) != requests || len(r.Accounting.Breakdowns) != 1 {
				t.Fatalf("%s: record %d is %+v, want %s with %d requests", when, i, r, ids[i], requests)
			}
			if b := r.Accounting.Breakdowns[0]; b.VendorID != "v1" || b.AccountID != "acc1" || b.RouteID != "r1" || b.ModelID != "m1" || *b.Counters.TotalTokens != 7 || len(b.AttemptIDs) != requests {
				t.Errorf("%s: breakdown of record %d is %+v, want its totals and %d request ids", when, i, b, requests)
			}
		}
		page, err := store.ReadGoal(ctx, seam.GoalReadQuery{GoalID: created.GoalID, PrincipalID: "p1", Projection: seam.GoalReadDetail,
			History: &seam.GoalHistoryReadQuery{Section: seam.GoalHistoryAccounting}})
		if err != nil || len(page.History.Records) != len(ids) {
			t.Fatalf("%s: history page: %v %+v", when, err, page.History)
		}
		detail, err := store.ReadGoal(ctx, seam.GoalReadQuery{GoalID: created.GoalID, PrincipalID: "p1", Projection: seam.GoalReadDetail})
		if err != nil || len(detail.Goals) != 1 || len(detail.Goals[0].CompletionAccounting) != len(ids) {
			t.Fatalf("%s: detail view: %v %+v", when, err, detail)
		}
		for i, r := range page.History.Records { // newest first
			viewed, err := json.Marshal(detail.Goals[0].CompletionAccounting[len(ids)-1-i])
			if err != nil {
				t.Fatal(err)
			}
			for where, raw := range map[string]string{"history page": string(r.JSON), "detail view": string(viewed)} {
				for _, part := range []string{`"requests":"replaced`, `"attempts":[]`, `"attempt_ids":[]`} {
					if strings.Contains(raw, part) != (i > 0) {
						t.Errorf("%s: %s of record %s, looking for %s: %s", when, where, r.RecordID, part, raw)
					}
				}
			}
		}
	}
	file := func() []byte {
		t.Helper()
		path, err := historyPath(h.Files, string(created.GoalID))
		if err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}

	record("s1", "provisional", seam.GoalAttemptAccounting{Coverage: "partial"})
	record("s2", "settled", seam.GoalAttemptAccounting{Coverage: "complete"})
	check("while running", "s1", "s2")
	before := file()
	if n := bytes.Count(before, []byte(`"attempt_id":"att1"`)); n != 2 {
		t.Fatalf("the file holds the requests of %d records, want 2", n)
	}

	store = NewStore(h, nil, nil)
	check("after a start", "s1", "s2")
	if err = store.mutate(created.GoalID, func(g *goal) error { g.body.MovedFrom = append(g.body.MovedFrom, "c0"); return nil }); err != nil {
		t.Fatal(err)
	}
	if now := file(); !bytes.Equal(now, before) {
		t.Errorf("a save without a new record changed the history: %d bytes became %d", len(before), len(now))
	}
	record("s3", "settled", seam.GoalAttemptAccounting{Coverage: "complete", NoEffectQualified: true})
	added, kept := bytes.CutPrefix(file(), before)
	if !kept || bytes.Count(added, []byte("\n")) != 1 || !bytes.HasPrefix(added, []byte(`{"l":"accounting","i":2,`)) {
		t.Errorf("a new record did not add one line at its position: earlier lines kept %v, added %.200s", kept, added)
	}
	check("after a later save", "s1", "s2", "s3")
	store = NewStore(h, nil, nil)
	check("after another start", "s1", "s2", "s3")
}

// A later line may put another completion at an occupied position. The record that is then the newest of its completion
// keeps its requests, though a newer one stood in the file when it was read.
func TestNewestUsageRecordKeepsItsRequestsWhenAPositionIsReplaced(t *testing.T) {
	type line struct {
		at             int
		completion, id seam.OpaqueID
	}
	for name, c := range map[string]struct {
		lines []line
		want  string // each record held, * when it has its requests
	}{
		"the newer one is replaced": {[]line{{0, "A", "a0"}, {1, "A", "a1"}, {1, "B", "b0"}}, "a0* b0*"},
		"and another one follows":   {[]line{{0, "A", "a0"}, {1, "A", "a1"}, {1, "B", "b0"}, {2, "A", "a2"}}, "a0 b0* a2*"},
		"twice at one position":     {[]line{{0, "A", "a0"}, {1, "A", "a1"}, {0, "A", "a2"}, {1, "B", "b0"}}, "a2* b0*"},
		"the older one is replaced": {[]line{{0, "A", "a0"}, {1, "A", "a1"}, {0, "B", "b0"}}, "b0* a1*"},
	} {
		t.Run(name, func(t *testing.T) {
			h, err := homestest.Open(t, t.TempDir(), nil)
			if err != nil {
				t.Fatal(err)
			}
			path, err := historyPath(h.Files, "g1")
			if err != nil {
				t.Fatal(err)
			}
			var file []byte
			for _, l := range c.lines {
				raw, err := json.Marshal(seam.GoalAccountingSnapshot{SnapshotID: l.id, CompletionReceiptID: l.completion, Accounting: seam.GoalAccountingView{
					Attempts:   []seam.GoalAttemptAccounting{{Membership: seam.GoalUsageMembership{AttemptID: "att1"}}},
					Breakdowns: []seam.GoalIdentityAccounting{{AttemptIDs: []seam.OpaqueID{"att1"}}}}})
				if err != nil {
					t.Fatal(err)
				}
				added, err := lineOf(accountingList, l.at, raw)
				if err != nil {
					t.Fatal(err)
				}
				file = append(file, added...)
			}
			if err = appendSidecar(path, file, 0, false); err != nil {
				t.Fatal(err)
			}
			e := &cachedHistory{id: "g1"}
			if err = e.loadSidecar(newHistoryStore(h.Files, nil), int64(len(file))); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, r := range e.h.Accounting {
				says := string(r.SnapshotID)
				if len(r.Accounting.Attempts) == 1 && len(r.Accounting.Breakdowns[0].AttemptIDs) == 1 && r.Requests == "" {
					says += "*"
				}
				got = append(got, says)
			}
			if held := strings.Join(got, " "); held != c.want {
				t.Errorf("held %q, want %q", held, c.want)
			}
		})
	}
}
