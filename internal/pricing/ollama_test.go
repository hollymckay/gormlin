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

func TestOllamaOffPeakSentence(t *testing.T) {
	const tail = " UTC on weekdays and all day on weekends."
	accepted := []string{"Off-peak pricing apply outside 12:00 and 18:00" + tail}
	for _, dash := range []string{"-", "\u2010", "\u2011", "\u2012", "\u2013", "\u2014", "\u2212", " \u2013 "} {
		accepted = append(accepted, "Off-peak prices apply outside 12:00"+dash+"18:00"+tail)
	}
	for _, sentence := range accepted {
		window, _, ok := ollamaWindow(sentence)
		if !ok || window.WeekdayPeakStartMinuteUTC != 12*60 || window.WeekdayPeakEndMinuteUTC != 18*60 {
			t.Errorf("not read: %q %+v", sentence, window)
		}
	}
	for _, sentence := range []string{
		"Off-peak prices no longer apply outside 12:00\u201318:00" + tail,
		"Off-peak pricing no longer apply outside 12:00 and 18:00" + tail,
		"Off-peak prices do not apply outside 12:00\u201318:00" + tail,
		"We no longer say that off-peak prices apply outside 12:00\u201318:00" + tail,
		"Off-peak prices apply outside 12:00\u201318:00 UTC on weekdays and all day on weekends until January.",
		"Through December 31 only: Off-peak prices apply outside 12:00\u201318:00" + tail,
		"Off-peak prices apply outside 12:00\u201318:00" + tail + " This ends on December 31.",
		"Off-peak prices apply outside 12:00\u201318:00 PST on weekdays and all day on weekends.",
	} {
		if _, label, ok := ollamaWindow(sentence); ok {
			t.Errorf("read as %s: %q", label, sentence)
		}
	}
}

func TestOllamaPriceUnitIsRequired(t *testing.T) {
	fixture, err := os.ReadFile("testdata/ollama_pricing.html")
	if err != nil {
		t.Fatal(err)
	}
	const unit = "Prices are per million tokens."
	if strings.Count(string(fixture), unit) != 1 {
		t.Fatal("the fixture does not state the unit once")
	}
	for _, other := range []string{"", "Prices are per thousand tokens.", "Prices are per million characters.", "Prices are no longer per million tokens."} {
		page := &pageTransport{body: strings.Replace(string(fixture), unit, other, 1)}
		store := NewStore(slog.New(slog.DiscardHandler), &http.Client{Transport: page}, nil)
		reply, err := store.Refresh(context.Background(), "ollama")
		if err != nil || reply.Snapshot != nil || reply.Status.FailureCause != "ollama_price_unit_unrecognized" {
			t.Errorf("unit %q: state %q cause %q err %v", other, reply.Status.State, reply.Status.FailureCause, err)
		}
	}
}

// Only the paragraph that introduces the price table says how to read it, and
// every row of the table is read or the page is not.
func TestOllamaReadsTheTableAndItsIntroduction(t *testing.T) {
	data, err := os.ReadFile("testdata/ollama_pricing.html")
	if err != nil {
		t.Fatal(err)
	}
	fixture := string(data)
	const unit = "Prices are per million tokens."
	const hours = "Off-peak prices apply outside 12:00\u201318:00 UTC on weekdays and all day on weekends."
	const oldHours = "Off-peak pricing apply outside 12:00 and 18:00 UTC on weekdays and all day on weekends."
	const first = "Pay as you go with usage credits."
	const schedule = "The off-peak schedule below applies through December 31 only."
	const elsewhere = "<p>" + unit + " " + oldHours + "</p>"
	const link = `<a href="/library/beam" class="underline-offset-4 hover:underline">beam</a>`
	headerStart, headerEnd := strings.Index(fixture, "<tr"), strings.Index(fixture, "</tr>")+len("</tr>")
	header := fixture[headerStart:headerEnd]
	for _, test := range []struct {
		name, old, new, cause string
		hoursRead             bool
	}{
		{"present page", "", "", "", true},
		{"old sentence in the introduction", hours, oldHours, "", true},
		{"dated hours", hours, "Through December 31 only: " + hours, "", false},
		{"dated schedule before the unit", unit, schedule + " " + unit, "", false},
		{"dated schedule as the first sentence", first, schedule, "", false},
		{"no first sentence", first, "", "", true},
		{"no hours", hours, "", "", false},
		{"no unit", unit, "", "ollama_price_unit_unrecognized", false},
		{"dated unit", unit, "Through December 31 only: " + unit, "ollama_price_unit_unrecognized", false},
		{"another paragraph before the table", `<div class="mb-6 overflow-x-auto">`, `<p>Prices are per thousand tokens.</p><div>`, "ollama_price_unit_unrecognized", false},
		{"repeated header row", "<tbody>", "<tbody>" + header, "", true},
		{"row without a link", link, "beam", "ollama_model_row_unrecognized_table_0_row_0", false},
		{"row without a name", link, "", "ollama_model_row_unrecognized_table_0_row_0", false},
	} {
		if test.old != "" && strings.Count(fixture, test.old) != 1 {
			t.Fatalf("%s: the fixture does not have %q once", test.name, test.old)
		}
		changed := strings.Replace(fixture, test.old, test.new, 1)
		for _, body := range []string{changed, elsewhere + changed + elsewhere} {
			page := &pageTransport{body: fixture}
			store := NewStore(slog.New(slog.DiscardHandler), &http.Client{Transport: page}, nil)
			good, err := store.Refresh(context.Background(), "ollama")
			if err != nil || good.Snapshot == nil {
				t.Fatalf("fixture not read: %q %v", good.Status.FailureCause, err)
			}
			page.body = body
			reply, err := store.Refresh(context.Background(), "ollama")
			if err != nil || reply.Snapshot == nil || reply.Status.FailureCause != test.cause {
				t.Errorf("%s: cause %q err %v, want %q", test.name, reply.Status.FailureCause, err, test.cause)
				continue
			}
			if kept := reply.Snapshot.SnapshotID == good.Snapshot.SnapshotID; kept != (test.cause != "") {
				t.Errorf("%s: last good prices kept: %v", test.name, kept)
			}
			if len(reply.Snapshot.Rates) != len(good.Snapshot.Rates) {
				t.Errorf("%s: %d rates, want %d", test.name, len(reply.Snapshot.Rates), len(good.Snapshot.Rates))
			}
			read := ollamaRate(t, reply, "deepseek-v4.1-flash", "off_peak").OffPeakWindow != nil
			if test.cause == "" && read != test.hoursRead {
				t.Errorf("%s: off-peak hours read: %v, want %v", test.name, read, test.hoursRead)
			}
		}
	}
}

func TestUnreadablePageWarnsOncePerContent(t *testing.T) {
	fixture, err := os.ReadFile("testdata/ollama_pricing.html")
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	page := &pageTransport{}
	store := NewStore(slog.New(slog.NewTextHandler(&log, nil)), &http.Client{Transport: page}, nil)
	const moved = "<html><body><script>nonce=1</script>Prices moved</body></html>"
	for step, try := range []struct{ body, level string }{
		{moved, "WARN"},
		{moved, "INFO"},
		{strings.Replace(moved, "nonce=1", "nonce=2", 1), "INFO"},
		{strings.Replace(moved, "moved", "moved again", 1), "WARN"},
		{string(fixture), ""},
		{moved, "WARN"},
	} {
		log.Reset()
		page.body = try.body
		if _, err := store.Refresh(context.Background(), "ollama"); err != nil {
			t.Fatal(err)
		}
		level := ""
		for _, line := range strings.Split(log.String(), "\n") {
			if strings.Contains(line, "price page could not be read") {
				level = strings.TrimPrefix(strings.Fields(line)[1], "level=")
			}
		}
		if level != try.level {
			t.Errorf("step %d logged at %q, want %q:\n%s", step, level, try.level, log.String())
		}
	}
}
