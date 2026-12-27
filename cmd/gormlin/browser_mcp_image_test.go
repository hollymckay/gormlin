//go:build unix

package main

// browser_mcp_image_test.go covers image publication.

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A trusted caller's
// call stores the exact bytes, inline or saved by Codex, as one 0600 file and
// one share row of its session, and gets back only {id,size,mime,cost}; the
// same bytes from another session keep both references, and neither the wire
// nor any log carries bytes, the saved path or provider text.
func TestBrowserMCPImagePublishes(t *testing.T) {
	f := newImageFixture(t)
	first, second := imagePNG(t, 1), imagePNG(t, 2)
	saved := filepath.Join(t.TempDir(), "codex-generated", "ig_saved.png")
	if err := os.MkdirAll(filepath.Dir(saved), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(saved, second, 0o600); err != nil {
		t.Fatal(err)
	}
	scriptA := &imageScript{items: [][]map[string]any{{imageInline("ig_inline", first)},
		{{"id": "ig_saved", "type": "imageGeneration", "status": "completed", "result": "", "fileId": "file_fixture", "savedPath": saved, "revisedPrompt": "REVISED-PROMPT-TEXT"}}}}
	list := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n"
	replies, wire := f.serve(t, context.Background(), f.wiring("session-a", scriptA), list,
		imageCall(2, map[string]any{"prompt": "a lighthouse", "size": "1024x1024"}), imageCall(3, map[string]any{"prompt": "a kite", "n": 1}))
	if !strings.Contains(wire, `"name":"browser"`) || !strings.Contains(wire, `"name":"generate_image"`) || !strings.Contains(wire, `"additionalProperties":false`) {
		t.Fatalf("tools/list = %s, want browser and generate_image with its closed schema", wire)
	}
	scriptB := &imageScript{items: [][]map[string]any{{imageInline("ig_again", first)}}}
	repliesB, wireB := f.serve(t, context.Background(), f.wiring("session-b", scriptB),
		imageCall(1, map[string]any{"prompt": "a lighthouse"}), imageCall(2, map[string]any{"prompt": "a lighthouse"}))
	for _, check := range []struct {
		reply imageReply
		data  []byte
	}{{replies[2], first}, {replies[3], second}, {repliesB[1], first}, {repliesB[2], first}} {
		id, _ := imageDigest(check.data)
		want := fmt.Sprintf(`{"id":"%s","size":%d,"mime":"image/png","cost":null}`, id, len(check.data))
		if check.reply.isError || len(check.reply.texts) != 1 || check.reply.texts[0] != want {
			t.Fatalf("generate_image answered %+v, want the one result %s", check.reply, want)
		}
	}
	for _, data := range [][]byte{first, second} {
		id, _ := imageDigest(data)
		path := filepath.Join(f.dir, id+".png")
		kept, err := os.ReadFile(path)
		info, statErr := os.Lstat(path)
		if err != nil || statErr != nil || !bytes.Equal(kept, data) || info.Mode() != 0o600 {
			t.Fatalf("%s holds %d bytes (%v), mode %v; want the image's exact bytes at 0600", path, len(kept), err, info.Mode())
		}
	}
	stamp := "2026-12-18T10:00:00Z"
	rows := f.index(t)
	want := []string{shareRow(first, "session-a", stamp), shareRow(second, "session-a", stamp), shareRow(first, "session-b", stamp)}
	if strings.Join(rows, "\n") != strings.Join(want, "\n") {
		t.Fatalf("index.jsonl =\n%s\nwant\n%s", strings.Join(rows, "\n"), strings.Join(want, "\n"))
	}
	if quota := f.quota(t); quota != `{"day":"2026-12-18","count":4}` {
		t.Fatalf(".image-quota.json = %s, want four images reserved on 2026-12-18", quota)
	}
	if _, err := os.Stat(saved); err != nil {
		t.Fatalf("the Codex saved image was removed: %v", err)
	}
	starts, threads := scriptA.sent("turn/start"), scriptA.sent("thread/start")
	if len(starts) != 2 || !strings.Contains(starts[0], "exactly 1 image at 1024x1024 pixels") || !strings.Contains(starts[1], "a size of your choice") {
		t.Fatalf("turn/start params = %q, want the count and the size asked once in text", starts)
	}
	if len(threads) != 2 || !strings.Contains(threads[0], `"sandbox":"read-only"`) || !strings.Contains(threads[0], `"approvalPolicy":"on-request"`) {
		t.Fatalf("thread/start params = %q, want the read-only sandbox that denies native approvals", threads)
	}
	if len(f.staging(t)) != 0 {
		t.Fatalf("staging left in the artifact root: %v", f.staging(t))
	}
	assertMetadataOnly(t, wire+wireB, f.logs.String(), [][]byte{first, second}, saved, filepath.Dir(saved), "file_fixture")
}

// Two agents claim the last of the day's 40 slots; whichever
// reserves first dispatches and the other is refused before any transport
// call, in either order. The winner's turn draws two distinct images for n=1,
// and only the first gets bytes, a row and a result.
func TestBrowserMCPImageLastSlot(t *testing.T) {
	for _, order := range []string{"a-first", "b-first"} {
		t.Run(order, func(t *testing.T) {
			f := newImageFixture(t)
			if err := os.MkdirAll(f.dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(f.dir, browserMCPImageQuota), []byte(`{"day":"2026-12-18","count":39}`), 0o600); err != nil {
				t.Fatal(err)
			}
			kept, dropped := imagePNG(t, 3), imagePNG(t, 4)
			reserved, release := make(chan struct{}), make(chan struct{})
			winner := &imageScript{items: [][]map[string]any{{imageInline("ig_kept", kept), imageInline("ig_dropped", dropped)}},
				atDial: func() {
					close(reserved)
					select {
					case <-release:
					case <-time.After(5 * time.Second):
					}
				}}
			loser := &imageScript{items: [][]map[string]any{{imageInline("ig_loser", dropped)}}}
			sessions := map[string]string{"a-first": "session-a", "b-first": "session-b"}
			other := map[string]string{"a-first": "session-b", "b-first": "session-a"}
			done := make(chan map[int]imageReply, 1)
			go func() {
				replies, _ := f.serve(t, context.Background(), f.wiring(sessions[order], winner), imageCall(1, map[string]any{"prompt": "the last one"}))
				done <- replies
			}()
			select {
			case <-reserved:
			case <-time.After(5 * time.Second):
				t.Fatal("the first caller did not reserve within 5 s")
			}
			lost, _ := f.serve(t, context.Background(), f.wiring(other[order], loser), imageCall(1, map[string]any{"prompt": "one more"}))
			close(release)
			var won map[int]imageReply
			select {
			case won = <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("the first caller did not answer within 5 s of its release")
			}
			if dispatches, turns := loser.counts(); !lost[1].isError || !strings.Contains(lost[1].texts[0], "39 of the 40") && !strings.Contains(lost[1].texts[0], "40 of the 40") || dispatches != 0 || turns != 0 {
				t.Fatalf("second caller: %+v with %d dispatches and %d turns; want the daily-limit refusal before any dispatch", lost[1], dispatches, turns)
			}
			id, _ := imageDigest(kept)
			if _, turns := winner.counts(); won[1].isError || len(won[1].texts) != 1 || !strings.Contains(won[1].texts[0], id) || turns != 1 {
				t.Fatalf("first caller: %+v after %d turns; want the one kept image %s", won[1], turns, id)
			}
			droppedID, _ := imageDigest(dropped)
			if rows := f.index(t); len(rows) != 1 || rows[0] != shareRow(kept, sessions[order], "2026-12-18T10:00:00Z") {
				t.Fatalf("index.jsonl = %q, want the kept image's one row", rows)
			}
			if _, err := os.Lstat(filepath.Join(f.dir, droppedID+".png")); !os.IsNotExist(err) {
				t.Fatalf("the image past n was stored: %v", err)
			}
			if quota := f.quota(t); quota != `{"day":"2026-12-18","count":40}` {
				t.Fatalf(".image-quota.json = %s, want 40", quota)
			}
		})
	}
}

// A reservation is never refunded. From 38, n=2 with one image
// returned publishes one; n=2 whose turn fails, or whose process dies after
// the reservation, publishes none; a count renamed into place whose directory
// sync fails never says nothing was charged; each leaves 40, so a restarted
// server refuses before any transport call, and the next UTC day admits again.
func TestBrowserMCPImageReservation(t *testing.T) {
	one := imagePNG(t, 5)
	for _, outcome := range []string{"one image", "failed turn", "crash", "unsynced count"} {
		t.Run(outcome, func(t *testing.T) {
			f := newImageFixture(t)
			if err := os.MkdirAll(f.dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(f.dir, browserMCPImageQuota), []byte(`{"day":"2026-12-18","count":38}`), 0o600); err != nil {
				t.Fatal(err)
			}
			script := &imageScript{items: [][]map[string]any{{imageInline("ig_one", one)}}, failTurn: outcome == "failed turn"}
			ctx, crash := context.WithCancel(context.Background())
			defer crash()
			var atReservation string
			if outcome == "crash" {
				script.atDial = func() { atReservation = f.quota(t); crash() }
			}
			if outcome == "unsynced count" {
				browserMCPQuotaDirSync = func(string) error { return fmt.Errorf("fixture: directory sync failed") }
				t.Cleanup(func() { browserMCPQuotaDirSync = browserMCPSyncDir }) // a failing assertion still restores the real sync
			}
			replies, _ := f.serve(t, ctx, f.wiring("session-a", script), imageCall(1, map[string]any{"prompt": "two please", "n": 2}))
			browserMCPQuotaDirSync = browserMCPSyncDir
			reply, answered := replies[1]
			switch outcome {
			case "one image":
				if reply.isError || len(reply.texts) != 1 || len(f.index(t)) != 1 {
					t.Fatalf("n=2 with one image = %+v, %d rows; want one result and one row", reply, len(f.index(t)))
				}
			case "failed turn":
				if !reply.isError || !strings.Contains(reply.texts[0], "not refunded") || len(f.index(t)) != 0 {
					t.Fatalf("a failed turn = %+v, %d rows; want a refusal that keeps the charge and no row", reply, len(f.index(t)))
				}
			case "crash":
				if atReservation != `{"day":"2026-12-18","count":40}` || (answered && !reply.isError) || len(f.index(t)) != 0 {
					t.Fatalf("at dispatch the count read %q; reply %+v (answered %v), %d rows; want 40 durable before dispatch and no success",
						atReservation, reply, answered, len(f.index(t)))
				}
			case "unsynced count":
				if dispatches, _ := script.counts(); !reply.isError || !strings.Contains(reply.texts[0], "may stand") ||
					strings.Contains(reply.texts[0], "Nothing was charged") || dispatches != 0 || len(f.index(t)) != 0 {
					t.Fatalf("an unsynced count = %+v after %d dispatches; want a refusal that says the reservation may stand, no dispatch and no row", reply, dispatches)
				}
			}
			if quota := f.quota(t); quota != `{"day":"2026-12-18","count":40}` {
				t.Fatalf(".image-quota.json = %s, want 40", quota)
			}
			restarted := &imageScript{items: script.items}
			replies, _ = f.serve(t, context.Background(), f.wiring("session-a", restarted), imageCall(1, map[string]any{"prompt": "again"}))
			if dispatches, _ := restarted.counts(); !replies[1].isError || !strings.Contains(replies[1].texts[0], "40 of the 40") || dispatches != 0 {
				t.Fatalf("restart at 40 = %+v with %d dispatches; want the refusal before any transport", replies[1], dispatches)
			}
			f.now = f.now.Add(24 * time.Hour)
			replies, _ = f.serve(t, context.Background(), f.wiring("session-a", restarted), imageCall(1, map[string]any{"prompt": "next day"}))
			if replies[1].isError || f.quota(t) != `{"day":"2026-12-19","count":1}` {
				t.Fatalf("next UTC day = %+v, quota %s; want admitted with a count of 1", replies[1], f.quota(t))
			}
		})
	}
}
