package pricing

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type pageTransport struct{ body string }

func (p *pageTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/html"}},
		Body: io.NopCloser(strings.NewReader(p.body)), Request: req}, nil
}

func ollamaRate(t *testing.T, reply seam.PricingRefreshReply, model, period string) seam.PricingRate {
	t.Helper()
	for _, rate := range reply.Snapshot.Rates {
		if rate.ModelDisplayName == model && rate.RatePeriod == period && rate.Category == "input" {
			return rate
		}
	}
	t.Fatalf("no input rate for %s %s", model, period)
	return seam.PricingRate{}
}

// testdata/ollama_pricing.html is the "Model pricing" section of
// https://ollama.com/pricing as fetched 2026-12-26, the day a reworded
// sentence about off-peak hours stopped every Ollama price from updating.
func TestOllamaPricesSurviveRewordedPage(t *testing.T) {
	fixture, err := os.ReadFile("testdata/ollama_pricing.html")
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	page := &pageTransport{}
	store := NewStore(slog.New(slog.NewTextHandler(&log, nil)), &http.Client{Transport: page}, nil)
	refresh := func(body, state string) seam.PricingRefreshReply {
		t.Helper()
		page.body = body
		reply, err := store.Refresh(context.Background(), "ollama")
		if err != nil || reply.Status.State != state || reply.Snapshot == nil {
			t.Fatalf("state %q cause %q err %v, want %s with a snapshot", reply.Status.State, reply.Status.FailureCause, err, state)
		}
		return reply
	}

	current := refresh(string(fixture), "available")
	if got := len(current.Snapshot.Rates); got != 3*strings.Count(string(fixture), `href="/library/`) {
		t.Fatalf("%d rates, want three for every row of the page", got)
	}
	rate := ollamaRate(t, current, "deepseek-v4.1-flash", "off_peak")
	want := seam.PricingOffPeakWindow{WeekdayPeakStartMinuteUTC: 12 * 60, WeekdayPeakEndMinuteUTC: 18 * 60, WeekendOffPeakAllDay: true}
	if *rate.PricePerMillion != "0.15" || rate.OffPeakWindow == nil || *rate.OffPeakWindow != want {
		t.Fatalf("off-peak rate %s window %+v", *rate.PricePerMillion, rate.OffPeakWindow)
	}

	reworded := strings.Replace(string(fixture), "Off-peak prices apply outside", "Cheaper at night:", 1)
	for range 2 {
		reply := refresh(reworded, "available")
		if got := *ollamaRate(t, reply, "kimi-k3", "peak").PricePerMillion; got != "3" {
			t.Fatalf("kimi-k3 input %s, want 3", got)
		}
		if ollamaRate(t, reply, "deepseek-v4.1-flash", "off_peak").OffPeakWindow != nil {
			t.Fatal("off-peak hours were guessed")
		}
	}
	for range 3 {
		refresh("<html><body>Prices moved</body></html>", "refresh_failed")
	}
	if got := strings.Count(log.String(), "level=WARN"); got != 2 {
		t.Fatalf("%d warnings, want one for the hours and one for the page:\n%s", got, log.String())
	}
	refresh(string(fixture), "available")
	refresh("<html><body>Prices moved</body></html>", "refresh_failed")
	if got := strings.Count(log.String(), "level=WARN"); got != 3 {
		t.Fatalf("%d warnings, want a new outage to warn again:\n%s", got, log.String())
	}
}
