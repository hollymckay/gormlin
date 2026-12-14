//go:build !palacescale

package palace

// journal_frame_kind_scan_test.go - the frame-kind scan Close uses for a
// database it never loaded answers exactly what parseJournal answers, reads
// O(frames) bytes as gob where parseJournal decodes O(payload), and Close's
// ERROR text says what is true.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/gob"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const scanDB = "main"

func scanHeader(t *testing.T, base uint64) []byte {
	t.Helper()
	raw, err := encodeJournalHeader(journalHeader{Version: journalVersion, Database: scanDB, LineageID: "lineage", BaseSequence: base})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func scanSave(seq uint64, id int64, size, dims int) journalFrame {
	return journalFrame{Sequence: seq, Database: scanDB, Action: "save", NextID: id + 1, Memory: Memory{ID: id, MemoryType: "note",
		Subject: "subject", Content: strings.Repeat("x", size), Vector: make([]float32, dims)}}
}

func scanState(seq uint64, kind string) journalFrame {
	d := &stateDelta{}
	switch kind {
	case frameKindEmbed:
		d.Memories = map[int64]Memory{1: {ID: 1, Subject: "s", Vector: []float32{1, 2}}}
	case frameKindAutoEmbed:
		d.AutoEmbeds = map[int64]autoEmbedJob{1: {}}
		d.Receipts = map[string]semanticEmbeddingReceipt{"k": {}}
	case frameKindIndexRun:
		d.Runs = []indexRunDelta{{RunID: "run-1", Whole: true}}
	case frameKindGraph:
		d.Edges = &graphEdgeDelta{Added: []Edge{{SourceID: 1, TargetID: 2, RelationType: "relates_to"}}}
	}
	return journalFrame{Sequence: seq, Database: scanDB, Action: kind, Delta: d}
}

func scanBuild(t *testing.T, base uint64, frames ...journalFrame) []byte {
	t.Helper()
	raw := scanHeader(t, base)
	for _, f := range frames {
		var err error
		if raw, err = appendJournalFrame(raw, f); err != nil {
			t.Fatal(err)
		}
	}
	return raw
}

// scanRawFrame wraps a payload in a valid frame envelope (both checksums).
func scanRawFrame(payload []byte) []byte {
	var length [4]byte
	binary.BigEndian.PutUint32(length[:], uint32(len(payload)))
	d, s := sha256.Sum256(length[:]), sha256.Sum256(payload)
	return append(append(append(append([]byte(nil), length[:]...), d[:]...), payload...), s[:]...)
}

func scanGobPayload(t *testing.T, values ...any) []byte {
	t.Helper()
	var b bytes.Buffer
	enc := gob.NewEncoder(&b)
	for _, v := range values {
		if err := enc.Encode(v); err != nil {
			t.Fatal(err)
		}
	}
	return b.Bytes()
}

// requireScanMatchesParse is the equivalence: same verdict, same error text,
// same frame and state-frame counts.
func requireScanMatchesParse(t *testing.T, name string, raw []byte) (journalKindScan, error) {
	t.Helper()
	_, frames, _, _, perr := parseJournal(raw)
	st, serr := scanJournalStateFrames(bytes.NewReader(raw))
	if (perr == nil) != (serr == nil) || perr != nil && perr.Error() != serr.Error() {
		t.Fatalf("%s: parseJournal error %v, scan error %v", name, perr, serr)
	}
	if perr == nil && (st.Frames != len(frames) || st.StateFrames != countStateFrames(frames)) {
		t.Fatalf("%s: parseJournal %d frames/%d state, scan %d/%d", name, len(frames), countStateFrames(frames), st.Frames, st.StateFrames)
	}
	return st, perr
}

func TestJournalFrameKindScanMatchesParseJournal(t *testing.T) {
	legacy := []journalFrame{scanSave(6, 1, 50, 4), scanSave(7, 2, 50, 4), {Sequence: 8, Database: scanDB, Action: "delete", Memory: Memory{ID: 1}}}
	mixed := append(append([]journalFrame{}, legacy...), scanState(9, frameKindEmbed), scanState(10, frameKindGraph), scanSave(11, 3, 10, 0))
	valid := scanBuild(t, 5, mixed...)
	one := scanBuild(t, 5, scanSave(6, 1, 50, 4))
	frame := scanRawFrame
	hdr := scanHeader(t, 5)
	hdrPlus := func(parts ...[]byte) []byte { return append(append([]byte(nil), hdr...), bytes.Join(parts, nil)...) }
	goodFrame := one[len(hdr):]
	flip := func(raw []byte, at int) []byte { c := append([]byte(nil), raw...); c[at] ^= 0xff; return c }
	bigLen := make([]byte, 4)
	binary.BigEndian.PutUint32(bigLen, 64<<20+1)
	zeroLen := make([]byte, 4)
	bigDigest, zeroDigest := sha256.Sum256(bigLen), sha256.Sum256(zeroLen)
	save9 := func(f journalFrame) []byte { return frame(scanGobPayload(t, f)) }

	tests := []struct {
		name string
		raw  []byte
		err  bool
	}{
		{"empty journal (header only)", hdr, false},
		{"legacy only", scanBuild(t, 5, legacy...), false},
		{"embed", scanBuild(t, 5, scanState(6, frameKindEmbed)), false},
		{"auto_embed", scanBuild(t, 5, scanState(6, frameKindAutoEmbed)), false},
		{"index_run", scanBuild(t, 5, scanState(6, frameKindIndexRun)), false},
		{"graph", scanBuild(t, 5, scanState(6, frameKindGraph)), false},
		{"legacy then state", scanBuild(t, 5, scanSave(6, 1, 5, 0), scanState(7, frameKindGraph)), false},
		{"state then legacy", scanBuild(t, 5, scanState(6, frameKindEmbed), scanSave(7, 1, 5, 0)), false},
		{"mixed", valid, false},
		{"base sequence zero", scanBuild(t, 0, scanSave(1, 1, 5, 0)), false},
		{"torn: 10 bytes of a frame header", append(append([]byte(nil), one...), one[len(hdr):len(hdr)+10]...), false},
		{"torn: header only of a frame", append(append([]byte(nil), one...), goodFrame[:36]...), false},
		{"torn: half a payload", append(append([]byte(nil), one...), goodFrame[:len(goodFrame)/2]...), false},
		{"torn: payload without its checksum", append(append([]byte(nil), one...), goodFrame[:len(goodFrame)-5]...), false},
		{"torn after a state frame", append(scanBuild(t, 5, scanState(6, frameKindEmbed)), goodFrame[:50]...), false},
		{"zero-byte file", nil, true},
		{"5 bytes", []byte("GORMW"), true},
		{"bad magic", flip(one, 0), true},
		{"magic only", journalMagic, true},
		{"header truncated", one[:len(hdr)-3], true},
		{"header checksum", flip(one, len(hdr)-1), true},
		{"header payload", flip(one, len(journalMagic)+6), true},
		{"header length huge", append(append([]byte(nil), journalMagic...), 0xff, 0xff, 0xff, 0xff), true},
		{"frame length digest", flip(one, len(hdr)+5), true},
		{"frame length byte", flip(one, len(hdr)+1), true},
		{"frame payload checksum", flip(one, len(one)-1), true},
		{"frame payload byte", flip(one, len(hdr)+60), true},
		{"frame length zero", hdrPlus(zeroLen, zeroDigest[:]), true},
		{"frame length over bound", hdrPlus(bigLen, bigDigest[:]), true},
		{"payload not gob (valid sums)", hdrPlus(frame([]byte("not gob at all, but the sums are right"))), true},
		{"sequence gap", scanBuild(t, 5, scanSave(7, 1, 5, 0)), true},
		{"database mismatch", scanBuild(t, 5, journalFrame{Sequence: 6, Database: "other", Action: "save", Memory: Memory{ID: 1}}), true},
		{"unknown action", scanBuild(t, 5, journalFrame{Sequence: 6, Database: scanDB, Action: "frobnicate", Memory: Memory{ID: 1}}), true},
		{"save with no memory id", scanBuild(t, 5, journalFrame{Sequence: 6, Database: scanDB, Action: "save"}), true},
		{"state frame with no delta", scanBuild(t, 5, journalFrame{Sequence: 6, Database: scanDB, Action: frameKindEmbed}), true},
		{"graph frame with no delta", scanBuild(t, 5, journalFrame{Sequence: 6, Database: scanDB, Action: frameKindGraph}), true},
		{"trailing gob data in a frame", hdrPlus(frame(scanGobPayload(t, scanSave(6, 1, 5, 0), scanSave(6, 1, 5, 0)))), true},
		{"bad frame after a state frame", append(scanBuild(t, 5, scanState(6, frameKindGraph)), save9(scanSave(9, 1, 5, 0))...), true},
		{"sequence overflow at the base", append(scanBuild(t, ^uint64(0)), goodFrame...), true},
		{"sequence overflow at the last number", append(scanBuild(t, ^uint64(0)-1, scanSave(^uint64(0), 1, 5, 0)), 1, 2, 3), true},
		{"last sequence number, nothing after", scanBuild(t, ^uint64(0)-1, scanSave(^uint64(0), 1, 5, 0)), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := requireScanMatchesParse(t, tc.name, tc.raw)
			if (err != nil) != tc.err {
				t.Fatalf("fixture expectation: error=%v, want error=%v", err, tc.err)
			}
		})
	}

	// every prefix of a mixed journal (a crash tears a file anywhere), and one
	// flipped byte anywhere in it
	var boundaries []int
	raw := scanHeader(t, 5)
	for _, f := range mixed {
		raw, _ = appendJournalFrame(raw, f)
		boundaries = append(boundaries, len(raw))
	}
	cuts := map[int]bool{}
	for i := 0; i < 200 && i < len(raw); i++ {
		cuts[i] = true
	}
	for i := 0; i <= len(raw); i += 53 {
		cuts[i] = true
	}
	for _, b := range boundaries {
		for d := -2; d <= 40; d++ {
			if b+d >= 0 && b+d <= len(raw) {
				cuts[b+d] = true
			}
		}
	}
	for cut := range cuts {
		requireScanMatchesParse(t, "prefix", raw[:cut])
	}
	flips := 0
	for at := 0; at < len(raw); at += 29 {
		requireScanMatchesParse(t, "flip", flip(raw, at))
		flips++
	}
	t.Logf("equivalence swept %d prefixes and %d flipped bytes of a %d-byte mixed journal", len(cuts), flips, len(raw))
}

func TestJournalFrameKindScanMatchesJournalsARealStoreWrote(t *testing.T) {
	ctx := context.Background()
	store, dir, _ := stateTestStore(t)
	a := engineTestSave(t, store, "a", "alpha", "alpha body")
	b := engineTestSave(t, store, "b", "beta", "beta body")
	legacy, err := os.ReadFile(journalPath(dir, "main"))
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := requireScanMatchesParse(t, "real legacy", legacy); st.Frames != 2 || st.StateFrames != 0 || st.DecodedBytes != 0 {
		t.Fatalf("real legacy journal: %+v", st)
	}
	graphTestLink(t, store, seam.PalaceGraphMutation{CommandID: "ab", Action: "link", SourceID: a, TargetID: b, RelationType: "relates_to"})
	if _, err := store.EmbedMemory(ctx, seam.PalaceEmbedRequest{CommandID: "embed-a", Database: "main", MemoryID: a}); err != nil {
		t.Fatal(err)
	}
	holdOffRunFolds(store, "main") // the run's frames stay in the journal
	if err := engineTestIndexRun(ctx, store); err != nil {
		t.Fatal(err)
	}
	engineTestSave(t, store, "c", "gamma", "gamma body")
	raw, err := os.ReadFile(journalPath(dir, "main"))
	if err != nil {
		t.Fatal(err)
	}
	st, _ := requireScanMatchesParse(t, "real state frames", raw)
	if st.StateFrames < 3 || st.Frames <= st.StateFrames {
		t.Fatalf("real journal has no mix of frames: %+v", st)
	}
	t.Logf("real journal: %+v", st)
}

// TestJournalFrameKindScanReadsFramesNotPayloads: for an unopened database's
// legacy-only journal, the bytes handed to a gob decoder are none, and the
// bytes the prefix reader interprets grow with the frame count, not with the
// payload size. parseJournal's cost is the payload.
func TestJournalFrameKindScanReadsFramesNotPayloads(t *testing.T) {
	build := func(frames, size int) []byte {
		fs := make([]journalFrame, frames)
		for i := range fs {
			fs[i] = scanSave(uint64(i+1), int64(i+1), size, size/8)
		}
		return scanBuild(t, 0, fs...)
	}
	run := func(frames, size int) journalKindScan {
		raw := build(frames, size)
		t0 := time.Now()
		_, _, _, _, err := parseJournal(raw)
		parse := time.Since(t0)
		t1 := time.Now()
		st, serr := scanJournalStateFrames(bytes.NewReader(raw))
		scan := time.Since(t1)
		if err != nil || serr != nil {
			t.Fatal(err, serr)
		}
		t.Logf("%4d frames x %5d-byte content: file %9d B | parseJournal decodes %9d B in %7v | scan decodes %d B, prefix-reads %d B (%d per frame), checksums %d B, in %7v",
			frames, size, len(raw), st.PayloadBytes, parse.Round(time.Microsecond), st.DecodedBytes, st.ProbedBytes, st.ProbedBytes/int64(frames),
			st.PayloadBytes, scan.Round(time.Microsecond))
		return st
	}
	small, big, more := run(300, 400), run(300, 16000), run(600, 400)
	if small.StateFrames+big.StateFrames+more.StateFrames != 0 {
		t.Fatal("a legacy-only journal reported a state frame")
	}
	if small.DecodedBytes+big.DecodedBytes+more.DecodedBytes != 0 {
		t.Fatalf("a legacy-only journal was gob-decoded: %d %d %d bytes", small.DecodedBytes, big.DecodedBytes, more.DecodedBytes)
	}
	if small.ProbedBytes != big.ProbedBytes || big.PayloadBytes < 5*small.PayloadBytes {
		t.Fatalf("the prefix read depends on payload size: %d B at 400-byte memories, %d B at 16000 (payloads %d, %d)",
			small.ProbedBytes, big.ProbedBytes, small.PayloadBytes, big.PayloadBytes)
	}
	if r := float64(more.ProbedBytes) / float64(small.ProbedBytes); r < 1.95 || r > 2.1 { // ids past 127 take a byte more
		t.Fatalf("the prefix read is not linear in frames: %d B for 600 frames, %d B for 300", more.ProbedBytes, small.ProbedBytes)
	}
	if per := small.ProbedBytes / 300; per > 256 {
		t.Fatalf("%d bytes interpreted per frame; the prefix read should be a few hundred at most (gob type definitions are skipped by length)", per)
	}
}
