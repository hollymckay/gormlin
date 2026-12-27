package dom

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Class 6: only a pinned reply for the complete value can confirm placement.
func TestNativeFill(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(previous)
	pin := seam.BrowserReadContext{BrowserID: 1, FrameID: "frame", RendererID: "renderer", ContextID: "document"}
	const placed = `{"code":"placed","length":4}`
	for _, tc := range []struct{ name, raw, want string }{
		{"whole", placed, "placed"}, {"other", placed, "unconfirmed"}, {"stale", "", "stale_context"},
		{"timeout", "", "unconfirmed"}, {"wrong type", "", "unconfirmed"},
		{"unknown", `{"code":"marker","length":4}`, "unconfirmed"},
		{"short", `{"code":"placed","length":3}`, "unconfirmed"},
		{"extra", `{"code":"placed","length":4,"value":"marker"}`, "unconfirmed"},
		{"duplicate", `{"code":"marker","code":"placed","length":4}`, "unconfirmed"},
		{"changed", `{"code":"changed_by_page","length":4}`, "changed_by_page"},
		{"limit", `{"code":"placed","length":131072}`, "placed"}, {"over", "", "too_large"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := "a\r\n😀"
			if tc.name == "limit" || tc.name == "over" {
				text = strings.Repeat("<", 131072)
				if tc.name == "over" {
					text += "x"
				}
			}
			calls := 0
			eval := func(_ context.Context, expected *seam.BrowserReadContext, script string) (string, seam.BrowserReadContext, error) {
				calls++
				if expected == nil || *expected != pin || len(utf16.Encode([]rune(script))) > 1048576 {
					t.Fatal("missing pin or oversized expression")
				}
				if tc.name == "limit" {
					if strings.Count(script, `\u003c`) < 131072 {
						t.Fatal("cut value")
					}
				} else if !strings.Contains(script, `"a\n😀"`) {
					t.Fatal("line ends not normalized")
				}
				actual := pin
				switch tc.name {
				case "other":
					actual.ContextID = "new"
				case "stale":
					return "", actual, &NativeReadError{Code: "stale_context"}
				case "timeout":
					return "", actual, context.DeadlineExceeded
				case "wrong type":
					return "", actual, &NativeReadError{Code: "result_type"}
				}
				return tc.raw, actual, nil
			}
			got := NativeFillField(t.Context(), eval, pin, "input", text)
			if strings.Contains(logs.String(), "marker") {
				t.Fatal("forged reply escaped in log")
			}
			wantCalls := 1
			if tc.name == "over" {
				wantCalls = 0
			}
			if calls != wantCalls || got != tc.want {
				t.Errorf("want %s; placed=%t evaluations=%d", tc.want, got == "placed", calls)
			}
		})
	}
}
