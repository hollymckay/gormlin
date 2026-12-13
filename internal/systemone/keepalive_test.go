package systemone

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/jeffpierce/gormlin/internal/routing"
)

// Auto's router residency comes from the bound setting: each decide request
// carries the operator's keep_alive string as-is, and a capture with no value
// takes the 30m default instead of the old hardcoded forever-loaded -1.
func TestDecideSendsTheBoundKeepAlive(t *testing.T) {
	replies := map[string]string{routing.WorkQuestionID: workReply("0.152"), routing.TierQuestionID: remarkTier, routing.EffortQuestionID: effortReply}
	for _, c := range []struct{ bound, want string }{{"5m", "5m"}, {"", defaultDecisionKeepAlive}} {
		t.Run("bound "+c.bound, func(t *testing.T) {
			f := &fakeOllama{version: "0.40.4", digest: pinnedHex, vram: -1, status: 200, replies: replies}
			server := httptest.NewServer(f)
			t.Cleanup(server.Close)
			client := New(Config{BaseURL: server.URL, Endpoint: func(context.Context) (Endpoint, error) {
				return Endpoint{URL: server.URL, Revision: 9, KeepAlive: c.bound}, nil
			}})
			status := client.Status(context.Background())
			if _, err := client.Decide(context.Background(), routing.StateFromText("synthetic keep alive")); err != nil {
				t.Fatalf("decide: %v", err)
			}
			if status.KeepAlive != c.want {
				t.Fatalf("status keep_alive = %q, want %q", status.KeepAlive, c.want)
			}
			if len(f.bodies) != 3 {
				t.Fatalf("requests = %d, want one per question", len(f.bodies))
			}
			for id, body := range f.bodies {
				if body["keep_alive"] != c.want {
					t.Fatalf("request %q keep_alive = %v, want %q", id, body["keep_alive"], c.want)
				}
			}
		})
	}
}

// A changed setting gets a new bound child: the cache key carries the keep-alive.
func TestBindKeysAChangedKeepAliveSeparately(t *testing.T) {
	client := New(Config{BaseURL: "http://127.0.0.1:11434"})
	first, err := client.Bind(Endpoint{Revision: 4, KeepAlive: "30m"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := client.Bind(Endpoint{Revision: 4, KeepAlive: "0"})
	if err != nil {
		t.Fatal(err)
	}
	if first == second || first.keepAlive != "30m" || second.keepAlive != "0" {
		t.Fatalf("bind reused a child across a keep-alive change: %q %q", first.keepAlive, second.keepAlive)
	}
}
