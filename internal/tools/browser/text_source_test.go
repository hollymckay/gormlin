package browser

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Class 6: only the bytes from the confined open may reach the pinned field, even after replacement.
func TestTextSource(t *testing.T) {
	const openRefusal = "use a readable relative text_file inside the text root"
	const choose = "provide exactly one non-empty string: text or text_file"
	const empty = "provide non-empty text_file content"
	for _, tc := range []struct{ name, content, refusal string }{
		{"valid", "first\r\n", ""}, {"parent inside", "first\n", ""}, {"escape", "first", openRefusal},
		{"newline", "\n", empty}, {"link", "first", openRefusal}, {"absolute", "first", openRefusal},
		{"large", strings.Repeat("x", 131072) + "\n", "at most 131072 bytes"}, {"empty", "", empty},
		{"encoding", "\xff", "encode text_file as UTF-8"}, {"directory", "first", "regular file"},
		{"long path", "first", "at most 1024 bytes"}, {"no root", "first", "no text root is configured"},
		{"both", "first", choose}, {"none", "first", choose}, {"renamed root", "first", ""},
		{"swap rename", "first", ""}, {"swap link", "first", ""}, {"swap remove", "first", ""}, {"swap truncate", "first", empty},
		{"swap large", strings.Repeat("x", 131073), "at most 131072 bytes"},
		{"limit", strings.Repeat("x", 131072), ""}, {"line ends", "a\r\nb\rc", ""},
		// Class 4: a refusal must tell the caller how to correct the request.
		{"submit", "first", "separate action"}, {"unsupported", "first", "supports document fill"},
		{"stale_context", "first", "Read the page again"}, {"bad_selector", "first", "valid CSS"},
		{"not_found", "first", "existing field"}, {"not_text_field", "first", "text input or textarea"},
		{"disabled", "first", "enabled field"}, {"read_only", "first", "writable field"},
		{"value_rejected", "first", "accepted by the field"}, {"too_large", "first", "shorter"},
		{"unconfirmed", "first", "may have reached the page"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if runtime.GOOS == "windows" && strings.Contains(tc.name, "link") {
				t.Skip("Unix link fixture")
			}
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			base := t.TempDir()
			dir := filepath.Join(base, "root")
			must(os.MkdirAll(filepath.Join(dir, "sub"), 0700))
			path := filepath.Join(dir, "input")
			outside := filepath.Join(base, "outside")
			must(os.WriteFile(outside, []byte("second"), 0600))
			must(os.WriteFile(path, []byte(tc.content), 0600))
			root, err := os.OpenRoot(dir)
			must(err)
			defer root.Close()
			params := map[string]any{"selector": "input", "text_file": "input", "submit": tc.name == "submit"}
			var calls []string
			port := &recordingFillDOM{}
			port.target = Target{Context: seam.BrowserReadContext{BrowserID: 7, FrameID: "f", RendererID: "r", ContextID: "c"}, ObservedAt: "now"}
			f := Family{TextFileRoot: root, DOM: port,
				Host: measuredInputHost{observe: func(_ context.Context, unit string) { calls = append(calls, unit) }}}
			wantCode := "ERR-BROWSER-TEXT-SOURCE"
			switch tc.name {
			case "unsupported":
				f.DOM = port.measuredInputDOM
				wantCode = "ERR-BROWSER-FILL"
			case "submit", "stale_context", "bad_selector", "not_found", "not_text_field", "disabled", "read_only", "value_rejected", "too_large", "unconfirmed":
				port.code = tc.name
				wantCode = "ERR-BROWSER-FILL"
				if tc.name == "unconfirmed" {
					wantCode = CodeInputDeliveryUnconfirmed
				}
			case "parent inside":
				params["text_file"] = "sub/../input"
			case "escape":
				params["text_file"] = "../outside"
			case "link":
				must(os.Remove(path))
				must(os.Symlink("../outside", path))
			case "absolute":
				params["text_file"] = path
			case "directory":
				params["text_file"] = "sub"
			case "long path":
				params["text_file"] = strings.Repeat("a", 1025)
			case "no root":
				f.TextFileRoot = nil
			case "both":
				params["text"] = "literal"
			case "none":
				params["text_file"] = ""
			case "renamed root":
				must(os.Rename(dir, dir+"-old"))
				must(os.Mkdir(dir, 0700))
				must(os.Rename(outside, path))
			}
			if strings.HasPrefix(tc.name, "swap ") {
				source, openErr := f.openTextSource(t.Context(), params)
				must(openErr)
				switch tc.name {
				case "swap rename", "swap large":
					must(os.Rename(outside, path))
				case "swap link":
					must(os.Remove(path))
					must(os.Symlink("../outside", path))
				case "swap remove":
					must(os.Remove(path))
				case "swap truncate":
					must(os.Truncate(path, 0))
				}
				_, err = f.typeSource(t.Context(), "input", false, source, time.Now())
			} else {
				_, err = f.typeIntoSelector(t.Context(), params)
			}
			if tc.refusal != "" {
				if tc.name == "submit" && (port.documents != 0 || len(port.fills) != 0) {
					t.Fatal("submit reached document")
				}
				if wantCode == "ERR-BROWSER-TEXT-SOURCE" && len(port.fills) != 0 {
					t.Fatal("invalid source reached field")
				}
				if err == nil || !strings.Contains(err.Error(), wantCode) || !strings.Contains(err.Error(), tc.refusal) || strings.Contains(err.Error(), base) || len(calls) != 0 {
					t.Fatalf("want %q before host input; got %v, %d calls", tc.refusal, err, len(calls))
				}
				return
			}
			want := "first"
			if tc.name == "limit" {
				want = tc.content
			}
			if tc.name == "line ends" {
				want = "a\nb\nc"
			}
			if err != nil || len(calls) != 0 || len(port.fills) != 1 || port.fills[0] != want {
				t.Fatalf("expected original file in one fill; got %d host units, %v", len(calls), err)
			}
		})
	}
}
