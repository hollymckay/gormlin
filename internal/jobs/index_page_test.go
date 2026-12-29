package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sort"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// The job list pages from keys taken out of the full index and materializes only
// the rows it shows (index_page.go). These tests pin that answer against an
// independent implementation of the list as it was answered before the page
// path existed: every readable body decoded (jobs.List), the archived command jobs
// merged in, then the scope, the sort, the cursor and the limit. The fixtures
// are the cases a key-only row can get wrong: a tie on CreatedAt broken by the
// job id, two independent scopes (producer host, owner machine), a job of
// neither scope, an interrupted job, a file whose record's created_at disagrees
// with its envelope, a body that will not decode, a replacement that leaves the
// envelope unchanged, a job that moves to the archive, and a caller that edits
// the argv of a row it was given.
func TestJobListPageMatchesFullDecodeReference(t *testing.T) {
	ctx := context.Background()
	r := newArchiveRig(t)
	at := func(minutes int) time.Time { return r.stamp.Add(time.Duration(minutes) * time.Minute) }

	// seed writes one command job of the given scope through the store's own
	// writer, so the envelope is exactly what production writes.
	seed := func(t *testing.T, id string, created time.Time, host, machine string, state seam.JobState, outcome seam.JobOutcome, argv string) {
		t.Helper()
		rec := seam.JobRecord{JobTarget: seam.JobTarget{JobID: seam.OpaqueID(id), JobAttemptID: "attempt"}, ReceiptID: "receipt",
			State: state, Outcome: outcome, CreatedAt: created, UpdatedAt: r.stamp}
		rec.Producer.HostID = seam.OpaqueID(host)
		rec.Owner.MachineID = machine
		rec.Command = seam.JobCommand{Command: "pwsh", Args: []string{argv}, Argv: []string{argv}}
		if err := r.s.save(body{Record: rec}); err != nil {
			t.Fatal(err)
		}
	}
	seed(t, "cmd-alpha", at(10), "host", "machine", seam.JobTerminal, seam.JobSucceeded, "alpha")
	seed(t, "cmd-zeta", at(9), "host", "machine", seam.JobTerminal, seam.JobSucceeded, "zeta")
	seed(t, "cmd-beta", at(8), "host", "other", seam.JobTerminal, seam.JobSucceeded, "beta")
	seed(t, "cmd-live", at(7), "host", "machine", seam.JobRunning, "", "live")
	seed(t, "cmd-gamma", at(6), "other", "machine", seam.JobTerminal, seam.JobFailed, "gamma")
	seed(t, "cmd-epsilon", at(6), "host", "machine", seam.JobTerminal, seam.JobSucceeded, "epsilon")
	seed(t, "cmd-delta", at(4), "other", "other", seam.JobTerminal, seam.JobSucceeded, "delta")
	seed(t, "cmd-eta", at(3), "other", "machine", seam.JobTerminal, seam.JobCancelled, "eta")
	seed(t, "cmd-river", at(2), "host", "machine", seam.JobTerminal, seam.JobInterrupted, "river")
	for _, id := range []string{"cmd-zeta", "cmd-eta"} {
		if err := r.h.Jobs.Archive(id); err != nil {
			t.Fatal(err)
		}
	}
	// A record whose own created_at is older than the envelope it sits in: a
	// page orders by the record, so this job is last although its file is the
	// newest, and only the full index can find it at all.
	raw := seam.JobRecord{JobTarget: seam.JobTarget{JobID: "cmd-raw", JobAttemptID: "attempt"}, ReceiptID: "receipt",
		State: seam.JobTerminal, Outcome: seam.JobSucceeded, CreatedAt: at(-5), UpdatedAt: r.stamp}
	raw.Producer.HostID = "host"
	raw.Owner.MachineID = "machine"
	payload, err := json.Marshal(body{Record: raw})
	if err != nil {
		t.Fatal(err)
	}
	writeRaw := func(id string, envelope time.Time, payload []byte) {
		t.Helper()
		file := jobfiles.Job{ID: id, Kind: Kind, Title: "command", State: jobfiles.StateDone, CreatedAt: envelope, UpdatedAt: r.stamp, Body: payload}
		if err := r.h.Jobs.Write(file); err != nil {
			t.Fatal(err)
		}
	}
	writeRaw("cmd-raw", at(20), payload)
	// A file the index holds but whose body does not decode: every reader skips
	// it once, and no page shows it empty or sorts it by an invented key.
	writeRaw("cmd-broken", at(12), []byte(`{"record": 5}`))

	// Seed the command index explicitly, then read the archive once explicitly,
	// so every page below takes the indexed path and pageArchive finds nothing
	// unread (no warm-up runs behind the test).
	if err := <-r.s.jobs.BuildIndexInBackground("index page test"); err != nil {
		t.Fatalf("seed the command index: %v", err)
	}
	if snaps, indexed, err := r.s.jobs.IndexedSnapshots(Kind); err != nil || !indexed || len(snaps) == 0 {
		t.Fatalf("the seeded index should answer the command kind: indexed=%v snaps=%d err=%v", indexed, len(snaps), err)
	}
	if _, _, err := r.s.archivedRecords(ctx); err != nil {
		t.Fatalf("warm the archive: %v", err)
	}

	host := seam.JobListQuery{HostID: "host", Limit: 50}
	machine := seam.JobListQuery{OwnerMachineID: "machine", Limit: 50}

	t.Run("scope, ties and the record's own date", func(t *testing.T) {
		comparePage(t, r, host, "cmd-alpha", "cmd-zeta", "cmd-beta", "cmd-live", "cmd-epsilon", "cmd-river", "cmd-raw")
		comparePage(t, r, machine, "cmd-alpha", "cmd-zeta", "cmd-live", "cmd-gamma", "cmd-epsilon", "cmd-eta", "cmd-river", "cmd-raw")
	})

	t.Run("a page continues from its cursor", func(t *testing.T) {
		first, err := r.s.List(ctx, seam.JobListQuery{HostID: "host", Limit: 2})
		if err != nil || first.NextCursor != "cmd-zeta" || len(first.Jobs) != 2 {
			t.Fatalf("first page cursor=%q rows=%d err=%v", first.NextCursor, len(first.Jobs), err)
		}
		comparePage(t, r, seam.JobListQuery{HostID: "host", Limit: 2}, "cmd-alpha", "cmd-zeta")
		comparePage(t, r, seam.JobListQuery{HostID: "host", Limit: 2, BeforeJobID: first.NextCursor}, "cmd-beta", "cmd-live")
		comparePage(t, r, seam.JobListQuery{HostID: "host", Limit: 2, BeforeJobID: "cmd-live"}, "cmd-epsilon", "cmd-river")
		comparePage(t, r, seam.JobListQuery{HostID: "host", Limit: 2, BeforeJobID: "cmd-river"}, "cmd-raw")
		last, err := r.s.List(ctx, seam.JobListQuery{HostID: "host", Limit: 2, BeforeJobID: "cmd-raw"})
		if err != nil || len(last.Jobs) != 0 || last.NextCursor != "" {
			t.Fatalf("past the last row: rows=%d cursor=%q err=%v", len(last.Jobs), last.NextCursor, err)
		}
		comparePage(t, r, seam.JobListQuery{HostID: "host", Limit: 2, BeforeJobID: "cmd-raw"})
	})

	t.Run("a cursor outside the scoped set is missing", func(t *testing.T) {
		for _, cursor := range []seam.OpaqueID{"cmd-nope", "cmd-gamma"} {
			_, err := r.s.List(ctx, seam.JobListQuery{HostID: "host", Limit: 2, BeforeJobID: cursor})
			var typed *Error
			if !errors.As(err, &typed) || typed.Code != seam.CodeJobMissing {
				t.Fatalf("cursor %q: %v, want %v", cursor, err, seam.CodeJobMissing)
			}
		}
	})

	t.Run("unfinished answers from the same page path", func(t *testing.T) {
		comparePage(t, r, seam.JobListQuery{HostID: "host", Limit: 50, State: seam.JobListUnfinished}, "cmd-live")
	})

	t.Run("a replacement with an unchanged header changes the key", func(t *testing.T) {
		// Same id, title, state, created and updated: the envelope is byte for
		// byte the header the index already holds, only the record's machine
		// changed. The page must scope by the new one, not by the key it filled
		// for the old body.
		seed(t, "cmd-beta", at(8), "host", "machine", seam.JobTerminal, seam.JobSucceeded, "beta")
		comparePage(t, r, machine, "cmd-alpha", "cmd-zeta", "cmd-beta", "cmd-live", "cmd-gamma", "cmd-epsilon", "cmd-eta", "cmd-river", "cmd-raw")
		comparePage(t, r, host, "cmd-alpha", "cmd-zeta", "cmd-beta", "cmd-live", "cmd-epsilon", "cmd-river", "cmd-raw")
	})

	t.Run("a job that moves to the archive keeps its place", func(t *testing.T) {
		if err := r.h.Jobs.Archive("cmd-epsilon"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := r.s.archivedRecords(ctx); err != nil {
			t.Fatalf("read the newly archived job: %v", err)
		}
		comparePage(t, r, host, "cmd-alpha", "cmd-zeta", "cmd-beta", "cmd-live", "cmd-epsilon", "cmd-river", "cmd-raw")
		// A cursor taken before the move still finds the row that moved.
		comparePage(t, r, seam.JobListQuery{HostID: "host", Limit: 2, BeforeJobID: "cmd-live"}, "cmd-epsilon", "cmd-river")
	})

	t.Run("a returned row's argv is the caller's alone", func(t *testing.T) {
		page, err := r.s.List(ctx, host)
		if err != nil {
			t.Fatal(err)
		}
		found := -1
		for i, rec := range page.Jobs {
			if rec.JobID == "cmd-alpha" {
				found = i
			}
		}
		if found < 0 {
			t.Fatalf("cmd-alpha is not on the page: %v", page.Jobs)
		}
		// The row came from the job file, decoded for this page; editing it
		// must not reach the next page or the reference.
		page.Jobs[found].Command.Args[0] = "mutated"
		page.Jobs[found].Command.Argv[0] = "mutated"
		comparePage(t, r, host, "cmd-alpha", "cmd-zeta", "cmd-beta", "cmd-live", "cmd-epsilon", "cmd-river", "cmd-raw")
		fresh, err := r.s.List(ctx, host)
		if err != nil || len(fresh.Jobs) == 0 || fresh.Jobs[0].Command.Args[0] != "alpha" {
			t.Fatalf("the next page kept the caller's edit: %v %v", fresh.Jobs, err)
		}
	})
}

// referencePage is the list as it was answered before the page path took its
// keys from the index: every readable body and the archived records, merged
// hot-first and deduplicated by job id, scoped, sorted newest first (the job id
// breaking a tie, descending), then the cursor and the limit. It is written out
// here rather than reusing a page helper, so the test compares two
// implementations rather than one with itself.
func referencePage(hot []body, archived []seam.JobRecord, query seam.JobListQuery) (seam.JobList, bool) {
	limit := query.Limit
	if limit == 0 {
		limit = 50
	}
	unfinished := query.State == seam.JobListUnfinished
	records := make([]seam.JobRecord, 0, len(hot)+len(archived))
	have := make(map[seam.OpaqueID]struct{}, len(hot))
	for _, b := range hot {
		if unfinished && b.Record.State == seam.JobTerminal {
			continue
		}
		records = append(records, b.Record)
		have[b.Record.JobID] = struct{}{}
	}
	if !unfinished {
		for _, rec := range archived {
			if _, dup := have[rec.JobID]; dup {
				continue
			}
			records = append(records, rec)
		}
	}
	scoped := make([]seam.JobRecord, 0, len(records))
	for _, rec := range records {
		if (query.HostID != "" && rec.Producer.HostID == query.HostID) ||
			(query.OwnerMachineID != "" && rec.Owner.MachineID == query.OwnerMachineID) {
			scoped = append(scoped, rec)
		}
	}
	sort.Slice(scoped, func(i, j int) bool {
		if !scoped[i].CreatedAt.Equal(scoped[j].CreatedAt) {
			return scoped[i].CreatedAt.After(scoped[j].CreatedAt)
		}
		return scoped[i].JobID > scoped[j].JobID
	})
	if query.BeforeJobID != "" {
		at := -1
		for i := range scoped {
			if scoped[i].JobID == query.BeforeJobID {
				at = i
				break
			}
		}
		if at < 0 {
			return seam.JobList{}, false
		}
		scoped = scoped[at+1:]
	}
	page := seam.JobList{Jobs: scoped}
	if len(scoped) > limit {
		page.Jobs = scoped[:limit]
		page.NextCursor = page.Jobs[limit-1].JobID
	}
	if page.Jobs == nil {
		page.Jobs = []seam.JobRecord{}
	}
	return page, true
}

// comparePage lists with query and compares the whole page (records and
// cursor) with the reference read from every body and the archive, and, when
// wantIDs are given, the row order it came back in.
func comparePage(t *testing.T, r *archiveRig, query seam.JobListQuery, wantIDs ...string) {
	t.Helper()
	ctx := context.Background()
	files, err := r.h.Jobs.List(Kind)
	hot := r.s.decodeAll(files)
	if err != nil {
		t.Fatalf("%+v: read every body: %v", query, err)
	}
	keys, _, err := r.s.archivedRecords(ctx)
	var archived []seam.JobRecord
	for _, row := range keys {
		b, e := r.s.loadRetained(seam.JobTarget{JobID: row.key.id})
		if e != nil {
			t.Fatal(e)
		}
		archived = append(archived, b.Record)
	}
	if err != nil {
		t.Fatalf("%+v: read the archive: %v", query, err)
	}
	want, ok := referencePage(hot, archived, query)
	if !ok {
		t.Fatalf("%+v: the cursor is not in the reference set", query)
	}
	got, err := r.s.List(ctx, query)
	if err != nil {
		t.Fatalf("%+v: list: %v", query, err)
	}
	gotJSON, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	wantJSON, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotJSON, wantJSON) {
		t.Fatalf("%+v: the indexed page differs from the full-decode reference\n got: %s\nwant: %s", query, gotJSON, wantJSON)
	}
	if len(wantIDs) == 0 {
		return
	}
	ids := make([]string, len(got.Jobs))
	for i, rec := range got.Jobs {
		ids[i] = string(rec.JobID)
	}
	if len(ids) != len(wantIDs) {
		t.Fatalf("%+v: rows %v, want %v", query, ids, wantIDs)
	}
	for i := range ids {
		if ids[i] != wantIDs[i] {
			t.Fatalf("%+v: rows %v, want %v", query, ids, wantIDs)
		}
	}
}
