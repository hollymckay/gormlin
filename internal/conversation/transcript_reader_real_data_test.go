package conversation

import (
	"compress/gzip"
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func TestHistoricalWakeCopiesMatchWholeFile(t *testing.T) {
	dir := os.Getenv("GORMLIN_CHUNK_READ_COPIES")
	if dir == "" {
		t.Skip("GORMLIN_CHUNK_READ_COPIES is not set")
	}
	for _, name := range []string{
		"gen-3961336161376438343037383839626665323732313739366132373132333739.jsonl",
		"gen-6361323737373731316337353837653034393262393739353662333964653161.jsonl",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(dir, name)
			idBytes, err := hex.DecodeString(strings.TrimSuffix(strings.TrimPrefix(name, "gen-"), ".jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			id := string(idBytes)
			transcriptID, _ := TranscriptID(id)
			oldFiles := &TranscriptFiles{root: dir, open: map[string]*transcriptFileState{}}
			fileInfo, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			oldStarted := time.Now()
			unlock := oldFiles.lockConv(id, "copy_witness_old")
			state, _, _, err := oldFiles.state(id)
			unlock()
			if err != nil {
				t.Fatal(err)
			}
			oldElapsed := time.Since(oldStarted)
			files := &TranscriptFiles{root: dir, open: map[string]*transcriptFileState{}}
			cachedFiles := &TranscriptFiles{root: dir, open: map[string]*transcriptFileState{}}
			var oldRoot, gotRoot ConversationRoot
			oldRootFound, oldRootErr := readStateFact(id, state, factRoot, &oldRoot)
			cachedStarted := time.Now()
			gotRootFound, gotRootErr := cachedFiles.ReadFact(context.Background(), id, factRoot, &gotRoot)
			var oldMeta ConversationMeta
			oldMetaFound, oldMetaErr := readStateFact(id, state, factMeta, &oldMeta)
			gotMeta, gotMetaFound, gotMetaErr := readMetaFrom(context.Background(), cachedFiles, id)
			cachedElapsed := time.Since(cachedStarted)
			if oldRootErr != nil || gotRootErr != nil || oldMetaErr != nil || gotMetaErr != nil ||
				oldRootFound != gotRootFound || oldMetaFound != gotMetaFound || !reflect.DeepEqual(oldRoot, gotRoot) || !reflect.DeepEqual(oldMeta, gotMeta) {
				t.Fatalf("cached root/meta differ: old=(%+v,%t)/(%+v,%t) new=(%+v,%t,%v)/(%+v,%t,%v)", oldRoot, oldRootFound, oldMeta, oldMetaFound, gotRoot, gotRootFound, gotRootErr, gotMeta, gotMetaFound, gotMetaErr)
			}
			t.Logf("root_meta old_parse bytes=%d elapsed_ms=%d; cached_path elapsed_ms=%d loads=%d cache_populated=%t", fileInfo.Size(), oldElapsed.Milliseconds(), cachedElapsed.Milliseconds(), cachedFiles.loads.Load(), cachedFiles.openState(id) != nil)
			factNames := map[string]bool{}
			for _, line := range state.ordered {
				if line.Kind == factKinds && line.Fact != factHead {
					factNames[line.Fact] = true
				}
			}
			logs := captureLog(t)
			factStarted := time.Now()
			for name := range factNames {
				var oldValue any
				oldFound, oldErr := readStateFact(id, state, name, &oldValue)
				var newRaw json.RawMessage
				newFound, newErr := files.ReadFact(context.Background(), id, name, &newRaw)
				var newValue any
				if newFound {
					newErr = json.Unmarshal(newRaw, &newValue)
				}
				if oldErr != nil || newErr != nil || oldFound != newFound || !reflect.DeepEqual(oldValue, newValue) {
					t.Fatalf("fact %q differs: old=%#v found=%t err=%v new=%#v found=%t err=%v", name, oldValue, oldFound, oldErr, newValue, newFound, newErr)
				}
			}
			factElapsed := time.Since(factStarted)
			var factBytes, factChunks, factLines, factReceipts int64
			for _, receipt := range logs.records("conversation historical transcript scan") {
				if !strings.HasPrefix(receipt["source_ref"].(string), "fact_") {
					continue
				}
				factBytes += int64(receipt["bytes_read"].(float64))
				factChunks += int64(receipt["chunks"].(float64))
				factLines += int64(receipt["lines_decoded"].(float64))
				factReceipts++
			}
			if factReceipts != int64(len(factNames)) {
				t.Fatalf("fact scans logged %d receipts for %d facts", factReceipts, len(factNames))
			}
			t.Logf("facts old_parse bytes=%d elapsed_ms=%d cache_populated=%t; chunk_latest bytes=%d elapsed_ms=%d chunks=%d decoded=%d receipts=%d cache_populated=%t", fileInfo.Size(), oldElapsed.Milliseconds(), oldFiles.openState(id) != nil, factBytes, factElapsed.Milliseconds(), factChunks, factLines, factReceipts, files.openState(id) != nil)
			refs := make([]string, 0)
			seen := make(map[string]bool)
			add := func(items []seam.InboxItem) {
				for _, item := range items {
					if item.SourceRef != "" && !seen[item.SourceRef] {
						refs = append(refs, item.SourceRef)
						seen[item.SourceRef] = true
					}
				}
			}
			for _, line := range state.ordered {
				if line.Message != nil {
					add(line.Message.InboxItems)
				}
				if line.Kind == "admission" && len(line.Accepted) > 0 {
					var accepted seam.Accepted
					if json.Unmarshal(line.Accepted, &accepted) == nil {
						add(accepted.InboxItems)
					}
				}
			}
			if len(refs) == 0 {
				t.Fatalf("no admission source refs found in %s", name)
			}
			old := canonicalWakeAnswers(id, state)
			started := time.Now()
			got, stats, err := scanWakeSourcesForWitness(context.Background(), files, id, transcriptID, refs)
			if err != nil {
				t.Fatal(err)
			}
			for _, source := range refs {
				if !reflect.DeepEqual(old[source], got[source]) {
					t.Fatalf("source %q mismatch: old=%#v new=%#v", source, old[source], got[source])
				}
			}
			t.Logf("old_parse bytes=%d elapsed_ms=%d cache_populated=%t; chunk_read bytes=%d elapsed_ms=%d chunks=%d decoded=%d cache_populated=%t direction=%s stop=%s", fileInfo.Size(), oldElapsed.Milliseconds(), oldFiles.openState(id) != nil, stats.bytes, time.Since(started).Milliseconds(), stats.chunks, stats.lines, files.openState(id) != nil, stats.direction, stats.stop)
			for index, source := range []string{refs[len(refs)-1], refs[0]} {
				oneStarted := time.Now()
				wake, oneStats, err := files.historicalWakeStats(context.Background(), id, source, time.Time{})
				if err != nil {
					t.Fatal(err)
				}
				position := "newest"
				if index == 1 {
					position = "oldest"
				}
				t.Logf("%s source=%s answer=%t elapsed_ms=%d chunks=%d bytes=%d decoded=%d direction=%s stop=%s", position, source, wake != nil, time.Since(oneStarted).Milliseconds(), oneStats.chunks, oneStats.bytes, oneStats.lines, oneStats.direction, oneStats.stop)
			}
			duplicateCounts := make(map[string]int)
			projection, err := projectCommitted(id, state.ordered)
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range state.ordered {
				if line.Kind != "message" || line.Role != "user" || line.Message == nil || !projection.entries[line.EntryID] {
					continue
				}
				for _, item := range line.Message.InboxItems {
					if item.SourceRef != "" {
						duplicateCounts[item.SourceRef]++
					}
				}
			}
			gzipRoot := t.TempDir()
			gzipFiles, err := NewTranscriptFiles(gzipRoot)
			if err != nil {
				t.Fatal(err)
			}
			gzipPath, _, err := gzipFiles.path(id)
			if err != nil {
				t.Fatal(err)
			}
			gzipInput, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			gzipOutput, err := os.Create(gzipPath + gzSuffix)
			if err != nil {
				t.Fatal(err)
			}
			zipper := gzip.NewWriter(gzipOutput)
			if _, err = io.Copy(zipper, gzipInput); err != nil {
				t.Fatal(err)
			}
			if err = zipper.Close(); err != nil {
				t.Fatal(err)
			}
			if err = gzipOutput.Close(); err != nil {
				t.Fatal(err)
			}
			if err = gzipInput.Close(); err != nil {
				t.Fatal(err)
			}
			compressedInfo, err := os.Stat(gzipPath + gzSuffix)
			if err != nil {
				t.Fatal(err)
			}
			var gzipBytes int64
			gzipElapsed := time.Duration(0)
			gzipReads := 0
			for source, count := range duplicateCounts {
				if count < 2 {
					continue
				}
				gzipReads++
				started := time.Now()
				got, gzipStats, err := gzipFiles.historicalWakeStats(context.Background(), id, source, time.Time{})
				elapsed := time.Since(started)
				if err != nil || !reflect.DeepEqual(old[source], got) {
					t.Fatalf("gzip source %q differs: old=%#v new=%#v stats=%+v err=%v", source, old[source], got, gzipStats, err)
				}
				gzipBytes += gzipStats.bytes
				gzipElapsed += elapsed
				t.Logf("gzip source=%s old=%#v new=%#v input_bytes=%d bytes_read=%d elapsed_ms=%d chunks=%d decoded=%d cache_populated=%t stop=%s", source, old[source], got, compressedInfo.Size(), gzipStats.bytes, elapsed.Milliseconds(), gzipStats.chunks, gzipStats.lines, gzipFiles.openState(id) != nil, gzipStats.stop)
			}
			if gzipReads == 0 {
				t.Fatalf("no duplicate committed refs found in %s", name)
			}
			t.Logf("gzip_duplicates=%d compressed_input_bytes=%d decompressed_bytes_read=%d elapsed_ms=%d cache_populated=%t", gzipReads, compressedInfo.Size(), gzipBytes, gzipElapsed.Milliseconds(), gzipFiles.openState(id) != nil)
			t.Logf("matched %d unique source refs in %s", len(refs), name)
		})
	}
}
