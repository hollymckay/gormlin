//go:build ceftrustedinput && windows

package cef

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A site picks the language of its page from the request's Accept-Language.
// The probe page writes back the header it received; reading that text out of
// the rendered document proves the fetch browser actually sent the language.
// Windowless only: this test never creates a shell window or content browser.
func TestFetchBrowserAcceptLanguage(t *testing.T) {
	root := os.Getenv(trustedInputProbeRootEnv)
	if root == "" {
		t.Fatal("fetch language witness requires the Windows probe supervisor")
	}
	const language = "ja-JP,ja;q=0.9"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, "<html><body>AL=%s</body></html>", r.Header.Get("Accept-Language"))
	}))
	defer server.Close()

	for _, dir := range []string{"artifacts", "objects"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := ConfigureShellResources("gormlin-artifacts", filepath.Join(root, "artifacts"), filepath.Join(root, "objects")); err != nil {
		t.Fatalf("configure shell resources: %v", err)
	}
	ctx := context.Background()
	host, err := Start(ctx, Options{
		Title:     "Gormlin fetch-language probe",
		CachePath: filepath.Join(root, "cef-content"),
		LogPath:   filepath.Join(root, "cef.log"),
		Log:       nil,
	})
	if err != nil {
		t.Fatalf("start CEF host: %v", err)
	}
	defer func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := host.Shutdown(shutdown); err != nil {
			// A fetch-only host can report host_unavailable here once its last
			// windowless browser closed; the witness is the Accept-Language above.
			t.Logf("shutdown CEF host: %v", err)
		}
	}()

	withLanguage, err := host.OpenFetchBrowser(ctx, server.URL, language)
	if err != nil {
		t.Fatalf("open fetch browser with language: %v", err)
	}
	// As the fetch tool does: wait for the page's load end, then read. The
	// about:blank placeholder's load events must not reach the fetch: one load
	// end (the real page) and no load error.
	started := time.Now()
	loadEnds, loadErrors := waitFetchLoad(t, withLanguage)
	text := fetchBodyText(t, ctx, withLanguage)
	navLangs, _, _ := withLanguage.Eval(ctx, nil, `navigator.languages.join("|")`)
	moreEnds, moreErrors := drainFetchLoads(withLanguage)
	if loadEnds+moreEnds != 1 || loadErrors+moreErrors != 0 {
		t.Fatalf("language fetch saw %d load end and %d load error events, want 1 and 0", loadEnds+moreEnds, loadErrors+moreErrors)
	}
	t.Logf("language fetch loaded and read in %v", time.Since(started).Round(time.Millisecond))
	closeFetch(t, withLanguage)
	if !strings.Contains(text, "AL="+language) {
		t.Fatalf("page saw Accept-Language in %q, want AL=%s", text, language)
	}
	// navigator.languages follows the preference most of the time but not
	// always (the renderer can take its language first); the header above is
	// what a site negotiates on, so it is the assertion and navigator is logged.
	t.Logf("with language: %q navigator.languages=%q", text, navLangs)

	plain, err := host.OpenFetchBrowser(ctx, server.URL, "")
	if err != nil {
		t.Fatalf("open fetch browser without language: %v", err)
	}
	plainText := fetchBodyText(t, ctx, plain)
	closeFetch(t, plain)
	if !strings.HasPrefix(plainText, "AL=") {
		t.Fatalf("no-language page text %q does not report Accept-Language", plainText)
	}
	if strings.Contains(plainText, "ja-JP") {
		t.Fatalf("no-language fetch sent %q", plainText)
	}
	t.Logf("without language: %q", plainText)
}

// waitFetchLoad blocks until the session reports a load end or a load error,
// counting each, like the fetch tool's wait for the page.
func waitFetchLoad(t *testing.T, session *FetchSession) (ends, errs int) {
	t.Helper()
	deadline := time.After(30 * time.Second)
	for {
		select {
		case ev := <-session.Events():
			switch ev.Kind {
			case EventFetchLoadEnd:
				return ends + 1, errs
			case EventFetchLoadError:
				errs++
			}
		case <-deadline:
			t.Fatalf("no load end within 30s (%d load errors)", errs)
		}
	}
}

// drainFetchLoads counts the load events already delivered to the session.
func drainFetchLoads(session *FetchSession) (ends, errs int) {
	deadline := time.After(500 * time.Millisecond)
	for {
		select {
		case ev := <-session.Events():
			switch ev.Kind {
			case EventFetchLoadEnd:
				ends++
			case EventFetchLoadError:
				errs++
			}
		case <-deadline:
			return ends, errs
		}
	}
}

// fetchBodyText polls document.body.innerText until the page has rendered its
// header line; the fetch browser has no other read path.
func fetchBodyText(t *testing.T, ctx context.Context, session *FetchSession) string {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	var last string
	var lastErr error
	for {
		last, _, lastErr = session.Eval(ctx, nil, `document.body ? document.body.innerText : ""`)
		if lastErr == nil && strings.HasPrefix(last, "AL=") {
			return last
		}
		if time.Now().After(deadline) {
			t.Fatalf("fetch page never rendered its Accept-Language (last text %q, err %v)", last, lastErr)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func closeFetch(t *testing.T, session *FetchSession) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := session.Close(ctx); err != nil {
		t.Errorf("close fetch browser: %v", err)
	}
}
