package usagelog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/filestore"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func TestReplayGuardFailedHeldFlushRefusesRequiredLineWithoutHoldingIt(t *testing.T) {
	files, err := filestore.New(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	l := New(files, nil)
	line := testRequestLine()
	files.SetAppendAfterWriteHook(func(string) error { return errors.New("injected post-write failure") })
	if written, err := l.Append(line); err != nil || written {
		t.Fatalf("append = %v, %v", written, err)
	}
	files.SetReadJSONLHook(func(string) error { return errors.New("injected verification read failure") })
	charge := Line{Kind: KindCharge, At: line.At, Charge: &seam.SubscriptionChargeEvidence{CommandID: seam.OpaqueID("charge-1")}}
	if err := l.AppendRequired(charge); err == nil {
		t.Fatal("required line passed failed held flush")
	}
	files.SetReadJSONLHook(nil)
	files.SetAppendAfterWriteHook(nil)
	var kinds []string
	New(files, nil).Replay(func(line Line) { kinds = append(kinds, line.Kind) })
	if len(kinds) != 1 || kinds[0] != KindRequest {
		t.Fatalf("replayed %v, required line must not be queued", kinds)
	}
}

func TestReplayGuardHeldBoundReportsUncertainAndDefinitelyUnwrittenTruthfully(t *testing.T) {
	// A restart keeps the oldest refused request even at capacity.
	for _, fault := range []string{"full", "blocked", "uncertain"} {
		t.Run(fault, func(t *testing.T) {
			root := t.TempDir()
			files, err := filestore.New(root, nil)
			if err != nil {
				t.Fatal(err)
			}
			var output bytes.Buffer
			l := New(files, slog.New(slog.NewTextHandler(&output, nil)))
			first := testRequestLine()
			month := filepath.Join(root, Path(first.At))
			if fault == "uncertain" {
				files.SetAppendAfterWriteHook(func(string) error { return errors.New("injected sync failure") })
			} else if err := os.MkdirAll(month, 0700); err != nil {
				t.Fatal(err)
			}
			if fault == "blocked" {
				if err := os.WriteFile(filepath.Join(root, "usage", "held"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			count := maxHeldLines
			if fault == "blocked" {
				count = 0
			} else if fault == "uncertain" {
				count = 1
			}
			for i := 0; i < count; i++ {
				line := testRequestLine()
				line.Attempt = seam.OpaqueID(fmt.Sprintf("attempt-%d", i+1))
				if written, err := l.Append(line); written || err != nil {
					t.Fatalf("stage %d: %v %v", i, written, err)
				}
			}
			files.SetAppendAfterWriteHook(nil)
			if fault != "uncertain" {
				// The refusal identifies the missing request and tells the operator how to recover.
				refused := testRequestLine()
				refused.Attempt = "refused"
				written, err := l.Append(refused)
				var gap *StagingError
				if written || !errors.As(err, &gap) {
					t.Fatalf("%s staging refusal = %v, %v", fault, written, err)
				}
				for _, detail := range []string{Path(first.At), "usage/held", "refused", "operation-1", "restore write access", "not saved", "until the next start", gap.Unwrap().Error()} {
					if !strings.Contains(err.Error(), detail) {
						t.Errorf("staging refusal lacks %q: %v", detail, err)
					}
				}
				if !strings.Contains(output.String(), "this usage line was not saved") {
					t.Error("missing gap receipt")
				}
				if count == 0 {
					return
				}
			}
			check := func(want int) {
				t.Helper()
				n := 0
				New(files, nil).Replay(func(line Line) {
					n++
					if string(line.Attempt) != fmt.Sprintf("attempt-%d", n) {
						t.Errorf("out of order at %d", n)
					}
				})
				if n != want {
					t.Errorf("restart replayed %d, want %d", n, want)
				}
			}
			if fault == "uncertain" {
				files.SetReadJSONLHook(func(string) error { return errors.New("verification unavailable") })
				check(count)
				files.SetReadJSONLHook(nil)
			}
			check(count)
			if fault == "full" {
				if err := os.Remove(month); err != nil {
					t.Fatal(err)
				}
				check(count)
			}
			n := 0
			if err := files.ReadJSONL(Path(first.At), func([]byte) error { n++; return nil }); err != nil || n != count {
				t.Errorf("month lines=%d want %d: %v", n, count, err)
			}
		})
	}
}

func TestReplayGuardHeldRecovery(t *testing.T) {
	for _, fault := range []string{"decode", "bound", "name", "open", "time", "identity"} {
		t.Run(fault, func(t *testing.T) {
			root := t.TempDir()
			files, err := filestore.New(root, nil)
			if err != nil {
				t.Fatal(err)
			}
			first, next := testRequestLine(), testRequestLine()
			next.Attempt = "attempt-2"
			if err := files.WriteJSON("usage/held/00000000000000000002.json", first); err != nil {
				t.Fatal(err)
			}
			name := "00000000000000000001.json"
			if fault == "name" {
				name = "z.json"
				if err := os.Mkdir(filepath.Join(root, Path(first.At)), 0700); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(root, "usage", "held", name)
			data := []byte(`{"time":"not-a-date"}`)
			switch fault {
			case "bound":
				t.Cleanup(filestore.SetFileBoundForTest(4096))
				data = bytes.Repeat([]byte(" "), 4097)
			case "time":
				data = []byte(`{"kind":"request"}`)
			case "identity":
				data = []byte(`{"kind":"request","time":"2026-01-01T00:00:00Z"}`)
			case "decode":
				if err := files.WriteJSON("usage/held/rejected/"+name, first); err != nil {
					t.Fatal(err)
				}
			}
			if fault == "open" {
				err = os.Symlink("missing", path)
			} else {
				err = os.WriteFile(path, data, 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			var output bytes.Buffer
			l := New(files, slog.New(slog.NewTextHandler(&output, nil)))
			written, err := l.Append(next)
			if err != nil || written != (fault != "open" && fault != "name") {
				t.Fatalf("append after %s: written=%v err=%v", fault, written, err)
			}
			if fault == "open" {
				if _, err := os.Lstat(path); err != nil {
					t.Fatal("unreadable file moved")
				}
				return
			}
			rejected := filepath.Join(root, "usage", "held", "rejected", name)
			if fault == "decode" {
				var saved Line
				if err := files.ReadJSON("usage/held/rejected/"+name, &saved); err != nil || saved.Request == nil || saved.Attempt != first.Attempt {
					t.Fatal("older rejection overwritten")
				}
				rejected += ".1"
			}
			if info, err := os.Stat(rejected); err != nil || info.Size() != int64(len(data)) || strings.Contains(output.String(), "not-a-date") {
				t.Fatal("rejection missing or content disclosed")
			}
			if fault == "name" {
				var staged Line
				if err := files.ReadJSON("usage/held/00000000000000000003.json", &staged); err != nil || staged.Request == nil || staged.Attempt != next.Attempt {
					t.Fatal("next request not staged after survivor")
				}
				return
			}
			var ids []seam.OpaqueID
			err = files.ReadJSONL(Path(first.At), func(raw []byte) error {
				var line Line
				if err := json.Unmarshal(raw, &line); err != nil {
					return err
				}
				ids = append(ids, line.Attempt)
				return nil
			})
			if err != nil || len(ids) != 2 || ids[0] != first.Attempt || ids[1] != next.Attempt {
				t.Fatalf("month order=%v err=%v", ids, err)
			}
		})
	}
}

func testRequestLine() Line {
	at := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	return Line{Kind: KindRequest, At: at, Request: &Request{Conversation: "conversation", Finished: &at, Attempt: "attempt-1", Operation: "operation-1"}}
}
