package systemone

import (
	"context"

	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/jeffpierce/gormlin/internal/routing"
)

// Unrun regression support for the coordinated observation/build batch. Both
// peers are synthetic loopback servers; no real model or provider is contacted.
func TestDecisionCapturesEndpointAcrossLiveEdit(t *testing.T) {
	var moved atomic.Int64
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { moved.Add(1); w.WriteHeader(500) }))
	defer sink.Close()
	var address atomic.Value
	f := &fakeOllama{version: "0.40.4", digest: pinnedHex, vram: -1, status: 200,
		replies: map[string]string{routing.WorkQuestionID: workReply("0.152"), routing.TierQuestionID: remarkTier, routing.EffortQuestionID: effortReply}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/version" {
			address.Store(sink.URL)
		}
		f.ServeHTTP(w, r)
	}))
	defer server.Close()
	address.Store(server.URL)
	client := New(Config{URL: func(context.Context) string { return address.Load().(string) }})
	verdict, err := client.Decide(context.Background(), routing.StateFromText("synthetic endpoint capture"))
	if err != nil || verdict.Endpoint != server.URL || moved.Load() != 0 || len(f.bodies) != 3 {
		t.Fatalf("decision = %+v, error %v, alternate requests %d, questions %d", verdict, err, moved.Load(), len(f.bodies))
	}
	client.Status(context.Background())
	if moved.Load() == 0 {
		t.Fatal("next operation did not use new endpoint")
	}
}
