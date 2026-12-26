package review

import (
	"bytes"
	"context"
	"encoding/json"

	"os"
	"os/exec"
	"path/filepath"

	"testing"
	"unicode/utf16"

	"github.com/jeffpierce/gormlin/internal/filestore"
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// shellWireUnits is the desktop shell's limit on one message, in UTF-16 code
// units (internal/browser/cef/shell_channel.go maxShellWireUnits). Every
// review reply has to fit it, with room for the bridge envelope.
const shellWireUnits = 64 << 20

func wireUnits(t *testing.T, reply seam.ReviewReply) int {
	t.Helper()
	raw, err := json.Marshal(reply)
	if err != nil {
		t.Fatal(err)
	}
	return len(utf16.Encode([]rune(string(raw))))
}

// pagedStore holds one proposal of run1 whose snapshot is snap.
func pagedStore(t *testing.T, snap Snapshot) (*Host, seam.SurfaceEndpoint) {
	t.Helper()
	files, err := filestore.New(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	jobs := jobfiles.New(files, nil)
	if err := jobs.Write(jobfiles.Job{ID: "run1", Kind: "dag", State: jobfiles.StateRunning}); err != nil {
		t.Fatal(err)
	}
	store := &Store{book: newBook(jobs, quiet()), log: quiet()}
	store.book.addProposal(&proposalRow{Principal: "p", OriginKind: "worker_proposal", Proposal: Proposal{ID: "prop1", RunID: "run1", TaskID: "task1",
		AttemptID: "attempt1", State: "proposed", Revision: 1, Snapshot: snap}})
	return &Host{Store: store}, seam.SurfaceEndpoint{PrincipalID: "p"}
}

// gormlin_bugs:640 follow-up (Dot): 1.5 MiB of blank lines is captured and
// retained, and its version opens, but the file query sent all 1,572,866 diff
// rows in one reply (71,241,585 UTF-16 units), over the shell's limit. The
// diff has to be readable page by page, every row exactly once, each page
// inside the limit.
func TestRetainedDiffReadsPageByPage(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	if testing.Short() {
		t.Skip("captures a 1.5 MiB file of 1.5 million diff rows")
	}
	root, ctx := t.TempDir(), context.Background()
	git := func(args ...string) {
		t.Helper()
		if _, err := gitFixture(ctx, root, args...); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "--quiet")
	git("config", "core.autocrlf", "false")
	if err := os.WriteFile(filepath.Join(root, "blank.txt"), []byte("start\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", "--", "blank.txt")
	git("-c", "user.name=Fixture Agent", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "base")
	if err := os.WriteFile(filepath.Join(root, "blank.txt"), bytes.Repeat([]byte("\n"), 3<<19), 0o600); err != nil {
		t.Fatal(err)
	}
	snap, err := Capture(ctx, root, []string{"blank.txt"})
	if err != nil {
		t.Fatalf("capture refused the change: %v", err)
	}
	want := snap.Files[0].Diff.Lines
	host, endpoint := pagedStore(t, snap)

	// A read that names no page gets the first page, not the whole diff.
	first, err := host.Query(ctx, endpoint, seam.ReviewQuery{Action: "file", ProposalID: "prop1", Path: "blank.txt"})
	if err != nil {
		t.Fatalf("file read refused: %v", err)
	}
	if units := wireUnits(t, first); units > shellWireUnits {
		t.Fatalf("one file read is %d UTF-16 units with %d diff rows, over the shell's %d", units, len(first.Diff.Lines), shellWireUnits)
	}
	if first.Diff.Offset != 0 || first.Diff.TotalLines != len(want) || len(first.Diff.Lines) != ReviewDiffPageRows {
		t.Fatalf("unpaged read: offset %d, %d of %d rows, want the first %d", first.Diff.Offset, len(first.Diff.Lines), first.Diff.TotalLines, ReviewDiffPageRows)
	}

	// Every row, in order, exactly once.
	var got []seam.ReviewDiffLine
	for offset := 0; offset < len(want); {
		page, err := host.Query(ctx, endpoint, seam.ReviewQuery{Action: "file", ProposalID: "prop1", Path: "blank.txt", Offset: offset, Limit: ReviewDiffPageRows})
		if err != nil {
			t.Fatalf("page at %d refused: %v", offset, err)
		}
		if page.Diff.Offset != offset || page.Diff.TotalLines != len(want) || len(page.Diff.Lines) == 0 || len(page.Diff.Lines) > ReviewDiffPageRows {
			t.Fatalf("page at %d: offset %d, %d rows of %d", offset, page.Diff.Offset, len(page.Diff.Lines), page.Diff.TotalLines)
		}
		if page.Diff.Added != snap.Files[0].Diff.Added || page.Diff.Removed != snap.Files[0].Diff.Removed {
			t.Fatalf("a page must carry the whole file's counts: +%d -%d", page.Diff.Added, page.Diff.Removed)
		}
		if offset == 0 {
			if units := wireUnits(t, page); units > shellWireUnits {
				t.Fatalf("page is %d UTF-16 units, over %d", units, shellWireUnits)
			}
		}
		got = append(got, page.Diff.Lines...)
		offset += len(page.Diff.Lines)
	}
	if len(got) != len(want) {
		t.Fatalf("pages gave %d rows, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i].Kind != want[i].Kind || got[i].Text != want[i].Text || !sameLine(got[i].OldLine, want[i].OldLine) || !sameLine(got[i].NewLine, want[i].NewLine) {
			t.Fatalf("row %d differs: %+v, want %+v", i, got[i], want[i])
		}
	}
	// The stored proposal is untouched by reading it.
	if stored, _ := host.Store.Read(ctx, endpoint, "prop1"); len(stored.Snapshot.Files[0].Diff.Lines) != len(want) {
		t.Fatalf("reading a page changed the retained diff to %d rows", len(stored.Snapshot.Files[0].Diff.Lines))
	}
}

func sameLine(a, b *int) bool { return (a == nil && b == nil) || (a != nil && b != nil && *a == *b) }
