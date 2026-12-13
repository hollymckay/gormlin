package conversation

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// TestAdmissionSettlementCopyComparison measures recovery through AppendResult
// on isolated copies; it never writes to the configured transcript directory.
func TestAdmissionSettlementCopyComparison(t *testing.T) {
	source := os.Getenv("GORMLIN_BOOT_WITNESS_ROOT")
	if source == "" {
		t.Skip("set GORMLIN_BOOT_WITNESS_ROOT to a transcript copy")
	}
	ctx := context.Background()
	base, err := NewTranscriptFiles(source)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := base.summaries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var id string
	var sourcePath, summaryPath string
	var size int64
	var open []string
	for _, entry := range entries {
		if len(entry.sum.OpenAdmissions) == 0 || entry.sum.Unreadable != "" {
			continue
		}
		path, _, pathErr := base.path(entry.id)
		if pathErr != nil {
			t.Fatal(pathErr)
		}
		info, statErr := statTranscript(path)
		if statErr != nil || info.Size() <= size {
			continue
		}
		id, sourcePath, size, open = entry.id, path, info.Size(), append([]string(nil), entry.sum.OpenAdmissions...)
	}
	if id == "" {
		t.Skip("copy has no active open admission to settle")
	}
	root := t.TempDir()
	oldRoot, newRoot := filepath.Join(root, "old"), filepath.Join(root, "new")
	for _, dst := range []string{oldRoot, newRoot} {
		if err := os.MkdirAll(filepath.Join(dst, summaryFolder), 0o700); err != nil {
			t.Fatal(err)
		}
		copyWitnessFile(t, sourcePath, filepath.Join(dst, transcriptFileName(id)))
		copyWitnessFile(t, summaryPath, filepath.Join(dst, summaryFolder, strings.TrimSuffix(transcriptFileName(id), ".jsonl")+".json"))
	}
	oldFiles, _ := NewTranscriptFiles(oldRoot)
	started := time.Now()
	oldResults, _, admissions, err := oldFiles.TerminalResults(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	closed := map[string]bool{}
	for _, result := range oldResults {
		closed[result.OperationID] = true
	}
	for _, operation := range open {
		if closed[operation] {
			continue
		}
		admission := admissions[operation]
		payload, payloadErr := interruptedResultPayload(id, admission, interruptedStop{})
		if payloadErr != nil {
			t.Fatal(payloadErr)
		}
		if _, err = oldFiles.AppendResult(ctx, id, operation, admission.Generation, payload, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	oldMS := time.Since(started).Milliseconds()

	newFiles, _ := NewTranscriptFiles(newRoot)
	started = time.Now()
	settled, failed, err := newFiles.SettleUnfinishedAdmissions(ctx, nil)
	newMS := time.Since(started).Milliseconds()
	if err != nil || failed != 0 {
		t.Fatalf("settle=%d failed=%d err=%v", settled, failed, err)
	}
	_, _, _, err = newFiles.TerminalResults(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	oldOutcomeRows, newOutcomeRows := normalizedResults(oldFiles, t, id), normalizedResults(newFiles, t, id)
	if !reflect.DeepEqual(oldOutcomeRows, newOutcomeRows) {
		t.Fatal("interrupted admission outcomes differ between old whole-read and chunked recovery")
	}
	newFiles.bootState().mu.Lock()
	newBytes := newFiles.bootState().bytesRead["interrupted_turns"]
	newLines := newFiles.bootState().linesRead["interrupted_turns"]
	newFiles.bootState().mu.Unlock()
	t.Logf("admission settle comparison conversation=%s open_rows=%d result_rows=%d old_bytes=%d new_bytes=%d new_lines_decoded=%d old_ms=%d new_ms=%d",
		id, len(open), len(oldOutcomeRows), size, newBytes, newLines, oldMS, newMS)
}

func copyWitnessFile(t *testing.T, source, destination string) {
	t.Helper()
	info, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(source)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.Create(destination)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err = out.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Chtimes(destination, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
}

func normalizedResults(files *TranscriptFiles, t *testing.T, id string) map[string]json.RawMessage {
	t.Helper()
	results, _, _, err := files.TerminalResults(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[string]json.RawMessage, len(results))
	for _, result := range results {
		var body map[string]any
		if err := json.Unmarshal(result.Result, &body); err != nil {
			t.Fatal(err)
		}
		delete(body, "created_at")
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		out[result.OperationID] = raw
	}
	return out
}
