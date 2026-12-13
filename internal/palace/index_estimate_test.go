package palace

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"math"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// EstimateIndex counts what StartIndex would select, prices the estimated
// tokens through the hosted account, and takes its time from the ledger rate
// until a completed run of the model gives a measured per-record rate.
func TestEstimateIndexMatchesStartAndPricesTokens(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, t.TempDir(), "main", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	const records = 40
	for i := 0; i < records; i++ {
		if _, err := store.MutateMemory(writerCtx(primeAgent), saveMutation(fmt.Sprintf("estimate-%02d", i))); err != nil {
			t.Fatal(err)
		}
	}
	var wantBytes int64
	store.mu.Lock()
	engine, err := store.readExistingEngineLocked("main")
	if err != nil {
		store.mu.Unlock()
		t.Fatal(err)
	}
	for _, m := range engine.Memories {
		wantBytes += int64(len(m.Content))
		if m.Subject != "" {
			wantBytes += int64(len(m.Subject)) + 1
		}
	}
	store.mu.Unlock()
	wantTokens := int64(math.Ceil(float64(wantBytes) / remoteBytesPerToken))

	amount, currency := "0.42", "USD"
	remote := &fakeRemoteEmbedder{quote: seam.PalaceRemoteQuote{Amount: &amount, Currency: &currency, SecondsPerToken: 0.001, RateSamples: 7}}
	store.ConfigureEmbedding(EmbeddingConfig{Revision: 1, OllamaURL: "http://127.0.0.1:1", Model: "remote-embed", TimeoutSeconds: 10, AccountID: "acct"})
	store.SetRemoteEmbedder(remote)
	owner := NewIndexService(ctx, store)
	t.Cleanup(func() { _ = owner.Close() })

	got, err := owner.EstimateIndex(ctx, seam.PalaceIndexEstimateQuery{Database: "main", Mode: "all"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Records != records || got.InputBytes != wantBytes || got.EstimatedTokens != wantTokens || !got.Hosted || got.Model != "remote-embed" {
		t.Fatalf("estimate %+v; want %d records, %d bytes, %d tokens", got, records, wantBytes, wantTokens)
	}
	remote.mu.Lock()
	quoted := append([]seam.PalaceRemoteQuoteRequest(nil), remote.quotes...)
	remote.mu.Unlock()
	if len(quoted) != 1 || quoted[0] != (seam.PalaceRemoteQuoteRequest{AccountID: "acct", Model: "remote-embed", InputTokens: wantTokens}) {
		t.Fatalf("quotes %+v", quoted)
	}
	if got.Cost == nil || *got.Cost != amount || got.CostCause != "" {
		t.Fatalf("cost %v cause %q", got.Cost, got.CostCause)
	}
	if got.TimeBasis != "request_rate" || got.TimeSamples != 7 || got.EstimatedSeconds != int64(math.Ceil(0.001*float64(wantTokens))) {
		t.Fatalf("time %d s basis %s samples %d", got.EstimatedSeconds, got.TimeBasis, got.TimeSamples)
	}
	remote.mu.Lock()
	sent := len(remote.requests)
	remote.mu.Unlock()
	if sent != 0 {
		t.Fatalf("an estimate sent %d embedding requests", sent)
	}

	started, err := owner.StartIndex(writerCtx(primeAgent), seam.PalaceIndexStart{CommandID: "idx-estimate", Database: "main", Mode: "all"})
	if err != nil || started.Total != got.Records {
		t.Fatalf("start total %d (estimate %d), %v", started.Total, got.Records, err)
	}
	if settled := waitIndexRunSettled(t, owner, started.RunID); settled.Succeeded != records {
		t.Fatalf("run %+v", settled)
	}
	again, err := owner.EstimateIndex(ctx, seam.PalaceIndexEstimateQuery{Database: "main", Mode: "all"})
	if err != nil || again.TimeBasis != "prior_run" || again.TimeSamples != records {
		t.Fatalf("after a completed run: %+v, %v; want prior_run over %d records", again, err, records)
	}
	missing, err := owner.EstimateIndex(ctx, seam.PalaceIndexEstimateQuery{Database: "main", Mode: "missing"})
	if err != nil || missing.Records != 0 || missing.EstimatedTokens != 0 {
		t.Fatalf("missing after a full run: %+v, %v", missing, err)
	}

	store.ConfigureEmbedding(EmbeddingConfig{Revision: 2, OllamaURL: "http://127.0.0.1:1", Model: "local-embed", TimeoutSeconds: 10})
	remote.mu.Lock()
	quotes := len(remote.quotes)
	remote.mu.Unlock()
	local, err := owner.EstimateIndex(ctx, seam.PalaceIndexEstimateQuery{Database: "main", Mode: "all"})
	remote.mu.Lock()
	after := len(remote.quotes)
	remote.mu.Unlock()
	if err != nil || local.Hosted || local.Cost != nil || local.CostCause != "local" || local.TimeBasis != "none" || after != quotes {
		t.Fatalf("local estimate %+v, %v (quotes %d -> %d)", local, err, quotes, after)
	}
}
