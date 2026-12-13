package palace

import (
	"context"
	"io"
	"log/slog"
	"math/rand"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// pieceCorpus is content of every shape the splitter meets: plain ASCII with
// and without each break kind, multi-byte text with no break at all, and
// sizes either side of the one-piece bound. Seeded, so it is the same corpus
// on every run.
func pieceCorpus() []string {
	r := rand.New(rand.NewSource(1))
	words := []string{"alpha", "ポケモン", "beta.", "γάμμα", "delta!", "e?", "\n", "\n\n", "🦀", "z"}
	var out []string
	for _, n := range []int{0, 1, 4000, 4094, 4095, 4096, 4097, 7166, 7167, 9000, 40000, 300000} {
		var b strings.Builder
		for b.Len() < n {
			b.WriteString(words[r.Intn(len(words))])
			if r.Intn(3) == 0 {
				b.WriteByte(' ')
			}
		}
		out = append(out, b.String())
		out = append(out, strings.Repeat("あ", n/3))      // no break at all, 3-byte runes
		out = append(out, strings.Repeat("x", n))        // no break, one-byte
		out = append(out, strings.Repeat("ab\n", n/3+1)) // newline every 3 bytes
	}
	// A break only early in each window: the cut must still fall in the
	// window's second half, or a piece would advance by a few bytes.
	out = append(out, strings.Repeat(strings.Repeat("x", 10)+"\n"+strings.Repeat("y", 5000), 4))
	return out
}

func TestEmbeddingPiecesAreBoundedCoveringAndOnCharacterBoundaries(t *testing.T) {
	for _, subject := range []string{"", "s", strings.Repeat("ß", 400)} {
		for _, content := range pieceCorpus() {
			inputs := embeddingPieceInputs(subject, content)
			ranges := embeddingPieceRanges(subject, content)
			if len(inputs) != len(ranges) || len(inputs) != embeddingPieceCount(subject, content) {
				t.Fatalf("inputs %d, ranges %d, count %d", len(inputs), len(ranges), embeddingPieceCount(subject, content))
			}
			total := 0
			for _, in := range inputs {
				total += len(in)
				if len(in) > seam.PalaceEmbeddingPieceBytes {
					t.Fatalf("piece input %d bytes > %d", len(in), seam.PalaceEmbeddingPieceBytes)
				}
				if !utf8.ValidString(in) {
					t.Fatalf("piece input is not valid UTF-8")
				}
			}
			if total != embeddingInputBytes(subject, content) {
				t.Fatalf("embeddingInputBytes %d, inputs total %d", embeddingInputBytes(subject, content), total)
			}
			if ranges[0][0] != 0 || ranges[len(ranges)-1][1] != len(content) {
				t.Fatalf("ranges %v do not span content of %d bytes", ranges, len(content))
			}
			for i := 1; i < len(ranges); i++ {
				prev, cur := ranges[i-1], ranges[i]
				// Consecutive pieces overlap, by at most the overlap, and
				// always advance.
				if cur[0] >= prev[1] || cur[0] < prev[1]-embeddingPieceOverlap || cur[0] <= prev[0] {
					t.Fatalf("piece %d %v after %v", i, cur, prev)
				}
				// The advance is at least the bound the file's comment
				// derives the 5,855-piece maximum from.
				if cur[0]-prev[0] < embeddingContentPieceBytes/2-embeddingPieceOverlap {
					t.Fatalf("piece %d advanced %d bytes", i, cur[0]-prev[0])
				}
			}
			again := embeddingPieceInputs(subject, content)
			for i := range inputs {
				if inputs[i] != again[i] {
					t.Fatalf("pieces differ between two calls")
				}
			}
		}
	}
}

// A memory that fits is one piece whose input is exactly the v2 input every
// stored vector was made from, so no stored vector of it goes stale.
func TestEmbeddingOnePieceIsTheV2Input(t *testing.T) {
	for _, c := range []struct{ subject, content, want string }{
		{"", "body", "body"},
		{"subj", "body", "subj\nbody"},
		{"subj", strings.Repeat("x", 4091), "subj\n" + strings.Repeat("x", 4091)},
	} {
		got := embeddingPieceInputs(c.subject, c.content)
		if len(got) != 1 || got[0] != c.want {
			t.Fatalf("pieces of (%q, %d bytes) = %d pieces, want the v2 input", c.subject, len(c.content), len(got))
		}
	}
	if n := embeddingPieceCount("subj", strings.Repeat("x", 4092)); n != 2 {
		t.Fatalf("4097-byte input is %d pieces, want 2", n)
	}
}

// A long subject is cut to embeddingSubjectBytes at a character boundary in
// every piece of a several-piece memory.
func TestEmbeddingSubjectIsCutAtACharacterBoundary(t *testing.T) {
	subject := strings.Repeat("ß", 300) // 600 bytes, 2-byte runes
	prefix := embeddingSubjectPrefix(subject)
	if len(prefix) > embeddingSubjectBytes+1 || !utf8.ValidString(prefix) || !strings.HasSuffix(prefix, "\n") {
		t.Fatalf("prefix %d bytes, valid %v", len(prefix), utf8.ValidString(prefix))
	}
	for _, in := range embeddingPieceInputs(subject, strings.Repeat("y", 9000)) {
		if !strings.HasPrefix(in, prefix) {
			t.Fatalf("piece does not start with the cut subject")
		}
	}
}

// A memory is indexed only with a vector for every piece: a whole-input
// vector stored before it was split is missing, as is a partial set.
func TestMemoryVectorsCompleteNeedsEveryPiece(t *testing.T) {
	small := Memory{Subject: "s", Content: "c", Vector: []float32{1, 0}}
	if !memoryVectorsComplete(small) || memoryVectorMissing(small) {
		t.Fatalf("one-piece memory with its vector is not complete")
	}
	large := Memory{Subject: "s", Content: strings.Repeat("w ", 5000), Vector: []float32{1, 0}}
	n := embeddingPieceCount(large.Subject, large.Content)
	if n < 3 {
		t.Fatalf("fixture is %d pieces", n)
	}
	if memoryVectorsComplete(large) || !memoryVectorMissing(large) {
		t.Fatalf("whole-input vector of a several-piece memory counted as complete")
	}
	large.PieceVectors = make([][]float32, n-2)
	for i := range large.PieceVectors {
		large.PieceVectors[i] = []float32{0, 1}
	}
	if memoryVectorsComplete(large) {
		t.Fatalf("partial piece set counted as complete")
	}
	large.PieceVectors = append(large.PieceVectors, []float32{0, 1, 2})
	if memoryVectorsComplete(large) || memoryVectorMissing(large) {
		t.Fatalf("piece of another size: complete %v, missing %v; want present but unusable",
			memoryVectorsComplete(large), memoryVectorMissing(large))
	}
	large.PieceVectors[n-2] = []float32{0, 1}
	if !memoryVectorsComplete(large) {
		t.Fatalf("full piece set not complete")
	}
	small.PieceVectors = [][]float32{{1, 0}}
	if memoryVectorsComplete(small) {
		t.Fatalf("one-piece memory with extra piece vectors counted as complete")
	}
}

// needleRemote answers [1, 0] for an input holding "NEEDLE" and [0, 1] for
// any other, so a search for NEEDLE matches exactly the pieces that hold it.
type needleRemote struct{ *fakeRemoteEmbedder }

func (n needleRemote) EmbedRemote(ctx context.Context, r seam.PalaceRemoteEmbedRequest) (seam.PalaceRemoteEmbedReply, error) {
	out, err := n.fakeRemoteEmbedder.EmbedRemote(ctx, r)
	if err != nil {
		return out, err
	}
	for i, in := range r.Inputs {
		out.Embeddings[i] = []float32{0, 1}
		if strings.Contains(in, "NEEDLE") {
			out.Embeddings[i] = []float32{1, 0}
		}
	}
	return out, nil
}

// An embed of a several-piece memory stores a vector per piece; search and
// recall score it by its best piece and report that piece's byte range, which
// holds the passage that matched.
func TestSeveralPieceMemoryIsFoundByItsMatchingPiece(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, t.TempDir(), "main", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	store.ConfigureEmbedding(EmbeddingConfig{Revision: 1, OllamaURL: "http://127.0.0.1:1", Model: "remote-embed", TimeoutSeconds: 10, AccountID: "acct"})
	remote := &fakeRemoteEmbedder{}
	store.SetRemoteEmbedder(needleRemote{remote})
	para := strings.Repeat("filler words here. ", 150) // 2,850 bytes
	content := para + "\n\n" + para + "\n\n" + para + " NEEDLE " + "\n\n" + para
	saved, err := store.MutateMemory(writerCtx(primeAgent), seam.PalaceMemoryMutation{CommandID: "big", Database: "main", Action: "save",
		Memory: seam.PalaceMemory{MemoryType: "note", Subject: "big", Content: content}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.EmbedMemory(writerCtx(primeAgent), seam.PalaceEmbedRequest{CommandID: "embed-big", Database: "main", MemoryID: saved.Memory.ID}); err != nil {
		t.Fatal(err)
	}
	memory, err := store.Get(ctx, "main", saved.Memory.ID)
	if err != nil {
		t.Fatal(err)
	}
	pieces := embeddingPieceCount(memory.Subject, memory.Content)
	if pieces < 3 || len(memory.PieceVectors) != pieces-1 || !memoryVectorsComplete(memory) {
		t.Fatalf("stored %d piece vectors for %d pieces", len(memory.PieceVectors), pieces)
	}
	page, err := store.SearchMemories(ctx, seam.PalaceSemanticQuery{Database: "main", Text: "NEEDLE", Archive: seam.PalaceArchiveActive, Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Hits) != 1 || page.Hits[0].Piece == nil || page.Hits[0].Score < 0.999 {
		t.Fatalf("hits %+v, want the memory scored by its NEEDLE piece", page.Hits)
	}
	if r := page.Hits[0].Piece; !strings.Contains(content[r.Start:r.End], "NEEDLE") {
		t.Fatalf("reported piece [%d,%d) does not hold the match", r.Start, r.End)
	}
	// Recall's dense arm reports the same piece.
	pool := map[int64]Memory{memory.ID: memory}
	view, err := store.AcquireView(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	report, err := DenseCandidates(ctx, view, storedVectorCohort(memory), pool, []float32{1, 0}, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Candidates) != 1 || report.Candidates[0].Piece == nil || report.Candidates[0].RawCosine < 0.999 ||
		!strings.Contains(content[report.Candidates[0].Piece.Start:report.Candidates[0].Piece.End], "NEEDLE") {
		t.Fatalf("dense candidates %+v, want the NEEDLE piece", report.Candidates)
	}
	// A text change drops every piece vector with the first: none of them
	// describes the new text. Both save paths: Set, then MutateMemory.
	store.SetRemoteEmbedder(nil) // the automatic embedding of the edit fails; the edit's own clearing is what is read
	if _, err := store.Set(ctx, "main", seam.PalaceMemory{ID: memory.ID, MemoryType: "note", Subject: "big", Content: content + " set"}); err != nil {
		t.Fatal(err)
	}
	if after, err := store.Get(ctx, "main", memory.ID); err != nil || after.Vector != nil || after.PieceVectors != nil {
		t.Fatalf("Set kept vectors: %d piece vectors, err %v", len(after.PieceVectors), err)
	}
	store.SetRemoteEmbedder(needleRemote{remote})
	if _, err := store.EmbedMemory(writerCtx(primeAgent), seam.PalaceEmbedRequest{CommandID: "embed-big-2", Database: "main", MemoryID: memory.ID}); err != nil {
		t.Fatal(err)
	}
	store.SetRemoteEmbedder(nil)
	edited := seam.PalaceMemory{ID: memory.ID, MemoryType: "note", Subject: "big", Content: content + " edited"}
	if _, err := store.MutateMemory(writerCtx(primeAgent), seam.PalaceMemoryMutation{CommandID: "edit-big", Database: "main", Action: "save", Memory: edited}); err != nil {
		t.Fatal(err)
	}
	after, err := store.Get(ctx, "main", memory.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Vector != nil || after.PieceVectors != nil {
		t.Fatalf("text change kept %d piece vectors", len(after.PieceVectors))
	}
}

// An index run embeds a several-piece record through the batch path: every
// piece gets a vector, the record succeeds and is indexed. One refused piece
// fails its whole record and stores no vector for it, while the records
// batched beside it still succeed.
func TestIndexRunEmbedsEveryPieceAndFailsARecordWithARefusedPiece(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, t.TempDir(), "main", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	save := func(command, content string) int64 {
		receipt, err := store.MutateMemory(writerCtx(primeAgent), seam.PalaceMemoryMutation{CommandID: command, Database: "main", Action: "save",
			Memory: seam.PalaceMemory{MemoryType: "note", Subject: command, Content: content}})
		if err != nil {
			t.Fatal(err)
		}
		return receipt.Memory.ID
	}
	small := save("small", "short body")
	big := save("big", strings.Repeat("plain text. ", 3000)) // 36,000 bytes
	poisoned := save("poisoned", strings.Repeat("plain text. ", 1000)+"POISON"+strings.Repeat(" more.", 1000))
	remote := &fakeRemoteEmbedder{fail: func(r seam.PalaceRemoteEmbedRequest) error {
		for _, in := range r.Inputs {
			if strings.Contains(in, "POISON") {
				return seam.TypedError{UnderlyingCause: seam.UnderlyingCause{Type: "embedding_http_400", Message: "embedding_http_400"}}
			}
		}
		return nil
	}}
	store.ConfigureEmbedding(EmbeddingConfig{Revision: 1, OllamaURL: "http://127.0.0.1:1", Model: "remote-embed", TimeoutSeconds: 10, AccountID: "acct"})
	store.SetRemoteEmbedder(remote)
	owner := NewIndexService(ctx, store)
	t.Cleanup(func() { _ = owner.Close() })
	started, err := owner.StartIndex(writerCtx(primeAgent), seam.PalaceIndexStart{CommandID: "idx-pieces", Database: "main", Mode: "all"})
	if err != nil {
		t.Fatal(err)
	}
	settled := waitIndexRunSettled(t, owner, started.RunID)
	if settled.Succeeded != 2 || settled.Failed != 1 {
		t.Fatalf("run settled as %+v; want 2 succeeded, 1 failed", settled)
	}
	for _, c := range []struct {
		id       int64
		complete bool
	}{{small, true}, {big, true}, {poisoned, false}} {
		memory, err := store.Get(ctx, "main", c.id)
		if err != nil {
			t.Fatal(err)
		}
		if memoryVectorsComplete(memory) != c.complete {
			t.Fatalf("memory %d (%s): complete %v, want %v (%d piece vectors, %d pieces)", c.id, memory.Subject,
				!c.complete, c.complete, len(memory.PieceVectors), embeddingPieceCount(memory.Subject, memory.Content))
		}
	}
	for _, r := range remote.requests {
		if len(r.Inputs) > indexBatchInputs {
			t.Fatalf("request of %d inputs > %d", len(r.Inputs), indexBatchInputs)
		}
		for _, in := range r.Inputs {
			if len(in) > seam.PalaceEmbeddingPieceBytes {
				t.Fatalf("input of %d bytes sent", len(in))
			}
		}
	}
}

// A memory now several pieces but holding only the whole-input vector stored
// before pieces existed is not indexed: dense recall skips it, and an index
// run in missing mode targets it. A one-piece memory's stored vector stays.
func TestWholeInputVectorOfASeveralPieceMemoryCountsAsMissing(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, t.TempDir(), "main", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	var ids []int64
	for _, content := range []string{"short", strings.Repeat("long text. ", 1000)} {
		saved, err := store.MutateMemory(writerCtx(primeAgent), seam.PalaceMemoryMutation{CommandID: content[:5], Database: "main", Action: "save",
			Memory: seam.PalaceMemory{MemoryType: "note", Subject: "s", Content: content}})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, saved.Memory.ID)
	}
	// The state before this change: one vector per memory, from its whole input.
	store.mu.Lock()
	engine, err := store.readExistingEngineLocked("main")
	if err != nil {
		store.mu.Unlock()
		t.Fatal(err)
	}
	candidate := cloneSnapshot(engine)
	for _, id := range ids {
		memory := detached(*candidate.Memories[id])
		memory.Vector, memory.PieceVectors = []float32{1, 0}, nil
		memory.EmbedModel, memory.EmbedModelVersion = "remote-embed", embeddingInputScheme
		candidate.Memories[id] = &memory
	}
	candidate.AutoEmbeds = map[int64]autoEmbedJob{}
	store.engines["main"] = candidate
	err = store.saveSnapshotLocked("main")
	store.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	small, _ := store.Get(ctx, "main", ids[0])
	view, err := store.AcquireView(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	pool := map[int64]Memory{}
	for _, id := range ids {
		pool[id], _ = store.Get(ctx, "main", id)
	}
	report, err := DenseCandidates(ctx, view, storedVectorCohort(small), pool, []float32{1, 0}, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Candidates) != 1 || report.Candidates[0].ID != ids[0] {
		t.Fatalf("dense candidates %+v, want only the one-piece memory %d", report.Candidates, ids[0])
	}
	cohorts, err := view.VectorCohorts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, c := range cohorts {
		counts[c.Cohort.Model] += c.Memories
	}
	if counts[""] != 1 || counts["remote-embed"] != 1 {
		t.Fatalf("cohort counts %v, want 1 uncovered (several-piece) and 1 remote-embed", counts)
	}
	store.ConfigureEmbedding(EmbeddingConfig{Revision: 1, OllamaURL: "http://127.0.0.1:1", Model: "remote-embed", TimeoutSeconds: 10, AccountID: "acct"})
	store.SetRemoteEmbedder(&fakeRemoteEmbedder{})
	owner := NewIndexService(ctx, store)
	t.Cleanup(func() { _ = owner.Close() })
	started, err := owner.StartIndex(writerCtx(primeAgent), seam.PalaceIndexStart{CommandID: "idx-missing", Database: "main", Mode: "missing"})
	if err != nil || started.Total != 1 {
		t.Fatalf("missing-mode run = %+v, %v; want 1 target (the several-piece memory)", started, err)
	}
	waitIndexRunSettled(t, owner, started.RunID)
	if big, _ := store.Get(ctx, "main", ids[1]); !memoryVectorsComplete(big) {
		t.Fatalf("several-piece memory still incomplete after the run")
	}
}
