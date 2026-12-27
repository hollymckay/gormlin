package webfetch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// readRenderedPage polls the page until it is complete and has text, within
// bound. A page that was complete when last read but still has no text when
// the bound runs out is returned as a complete, empty page, never as a render
// timeout: the deadline can expire inside a read (the session then answers
// Page{} plus an error), so the last complete observation is kept apart from
// the read that overran.
// interactive: the load event never fired and loadWait decided to read the
// page as it is; one with text is then as rendered as the page gets.
// A read refused because the document it would answer from is being replaced
// (readCodeReplacing) is no page yet, not a failure: the poll keeps looking
// for the replacement within the same bound, and drops what it had observed of
// the displaced document so the bound can never hand that document back.
func readRenderedPage(ctx context.Context, s Session, bound, interval time.Duration, interactive bool) (Page, int64, int64, *failure) {
	started := time.Now()
	deadline := started.Add(bound)
	var readMS int64
	var lastComplete *Page
	note := func(p Page) {
		if p.DocumentReadyState == "complete" {
			kept := p
			lastComplete = &kept
		}
	}
	// settle ends the wait: a render timeout after a complete observation is
	// that complete page; every other failure stands.
	settle := func(f *failure) (Page, int64, int64, *failure) {
		elapsed := time.Since(started).Milliseconds()
		if f != nil && f.code == "ERR-WEB-FETCH-RENDER-TIMEOUT" && lastComplete != nil {
			return *lastComplete, readMS, elapsed, nil
		}
		return Page{}, readMS, elapsed, f
	}
	loggedReplacing := false
	read := func() (Page, *failure) {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return Page{}, renderTimeout(bound)
		}
		readCtx, cancel := context.WithTimeout(ctx, remaining)
		began := time.Now()
		page, err := s.Read(readCtx)
		cancel()
		readMS += time.Since(began).Milliseconds()
		if err == nil {
			return page, nil
		}
		replacing := readReplacing(err)
		if replacing {
			// The document that answered this fetch is on its way out: what was
			// seen of it is not this fetch's answer, so a bound that runs out
			// before the successor arrives is a render timeout, never A.
			lastComplete = nil
			if !loggedReplacing {
				loggedReplacing = true
				slog.InfoContext(ctx, "web_fetch page being replaced", "module", module,
					"elapsed_ms", time.Since(started).Milliseconds(), "bound_ms", bound.Milliseconds(),
					"cause", readCodeReplacing,
					"effect", "the document being read is being replaced; reads resume on its successor until the render bound runs out, and the displaced document is not returned")
			}
		}
		if ctx.Err() != nil {
			return Page{}, timeoutFailure(ctx, "reading the rendered page")
		}
		if errors.Is(readCtx.Err(), context.DeadlineExceeded) {
			return Page{}, renderTimeout(bound)
		}
		if replacing {
			return Page{}, nil // no page yet: keep polling
		}
		return Page{}, &failure{code: "ERR-WEB-FETCH-READ", message: "the loaded page could not be read: " + err.Error()}
	}
	page, failed := read()
	if failed != nil {
		return settle(failed)
	}
	note(page)
	if renderComplete(page, interactive) {
		return page, readMS, time.Since(started).Milliseconds(), nil
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return settle(renderTimeout(bound))
	}
	timer := time.NewTimer(remaining)
	ticker := time.NewTicker(interval)
	defer timer.Stop()
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return Page{}, readMS, time.Since(started).Milliseconds(), timeoutFailure(ctx, "waiting for rendered page text")
		case <-timer.C:
			return settle(renderTimeout(bound))
		case <-ticker.C:
			page, failed = read()
			if failed != nil {
				return settle(failed)
			}
			note(page)
			if renderComplete(page, interactive) {
				return page, readMS, time.Since(started).Milliseconds(), nil
			}
		}
	}
}

// readCodeReplacing is the code a native read reports when the document that
// would answer it is being replaced (internal/browser/cef/read_context.go,
// rc 5 from the read bridge). It is a retry signal for the poll, never a
// fetch failure; every other code, "unavailable" included, still fails.
const readCodeReplacing = "fetch_replacing"

// readReplacing reports whether err carries exactly that refusal.
func readReplacing(err error) bool {
	var coded interface{ ReadErrorCode() string }
	return errors.As(err, &coded) && coded.ReadErrorCode() == readCodeReplacing
}

func renderTimeout(bound time.Duration) *failure {
	return &failure{code: "ERR-WEB-FETCH-RENDER-TIMEOUT", message: fmt.Sprintf("the page did not reach document_ready_state=complete and render text within %s; retry the fetch", bound)}
}

func renderComplete(page Page, interactive bool) bool {
	return (interactive || page.DocumentReadyState == "complete") && (strings.TrimSpace(page.Text) != "" || mediaType(page.ContentType) == pdfMIME)
}
