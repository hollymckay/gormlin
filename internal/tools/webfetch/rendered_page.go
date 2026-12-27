package webfetch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/browser/dom"
)

// One absolute deadline for finding a rendered document, including time lost
// to interrupted extractions. A walk already admitted still has its original
// caller, walk and per-chunk deadlines, not the remainder of a render poll.
// A replacement costs another probe and, if interrupted, another walk. Keep
// at most one empty probe, never a partial extraction. No event drain: a
// load end has no renderer identity and can describe A even
// when the first probe is already reading B.
func (o *outcome) readRenderedPage(ctx context.Context, s Session, selector, fetchID string) *failure {
	started := time.Now()
	deadline := started.Add(renderWait)
	poll, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	ticker := time.NewTicker(renderPoll)
	defer ticker.Stop()
	var extracting time.Duration
	defer func() {
		o.extractMS = extracting.Milliseconds()
		o.renderWaitMS = (time.Since(started) - extracting).Milliseconds()
	}()

	var empty Page
	loggedReplacing := false
	replaced := func(stage, code string) {
		empty = Page{}
		if !loggedReplacing {
			loggedReplacing = true
			slog.InfoContext(ctx, "web_fetch page being replaced", "module", module, "fetch_id", fetchID,
				"stage", stage, "cause", code, "elapsed_ms", time.Since(started).Milliseconds(), "bound_ms", renderWait.Milliseconds(),
				"effect", "discard displaced document; poll for successor within original render bound")
		}
	}

	for {
		if ctx.Err() != nil {
			return timeoutFailure(ctx, "waiting for rendered page text")
		}
		var page Page
		var err error
		atBound := !time.Now().Before(deadline)
		ready := atBound
		if atBound {
			// A last complete-empty observation is only a candidate. The
			// pinned extraction below must still succeed on that exact document,
			// even if the timer fired between probes or during a blocked read.
			if !empty.Context.Valid() {
				return renderTimeout(renderWait)
			}
			page = empty
		} else {
			began := time.Now()
			page, err = s.Read(poll)
			o.readMS += time.Since(began).Milliseconds()
			if ctx.Err() != nil {
				return timeoutFailure(ctx, "reading the rendered page")
			}
			if err != nil {
				code := nativeReadCode(err)
				switch {
				case replacementCode(code):
					replaced("read", code)
				case poll.Err() != nil && (code == bridgeTimeout || errors.Is(err, context.DeadlineExceeded)):
					continue // only a pinned candidate can survive the deadline
				default:
					return &failure{code: "ERR-WEB-FETCH-READ", message: "the loaded page could not be read: " + err.Error()}
				}
			} else {
				empty = Page{} // an incomplete successor also supersedes A
				ready = renderComplete(page, o.interactive)
				if !ready && page.DocumentReadyState == "complete" {
					empty = page
				}
			}
		}

		if ready {
			var extracted dom.Extraction
			pdf := pdfFailure(page) != nil
			if pdf {
				// A URL-inferred PDF may also have waited, empty, until the
				// deadline. It gets one cheap pin check instead of a walk.
				if atBound {
					err = s.Confirm(ctx, page.Context)
				}
			} else {
				began := time.Now()
				extracted, err = s.Extract(ctx, selector, page.Context)
				extracting += time.Since(began)
			}
			if ctx.Err() != nil {
				return timeoutFailure(ctx, "extracting the page text")
			}
			if err == nil {
				o.page, o.extract = page, extracted
				// A load end during settle can belong to an earlier page.
				o.unfinished = o.loads == 0 || (o.interactive && page.DocumentReadyState != "complete")
				if !o.unfinished {
					o.httpStatus = page.HTTPStatus
				}
				return nil
			}
			code := nativeReadCode(err)
			if !replacementCode(code) {
				return extractFailure(err, selector)
			}
			replaced("extract", code)
		}
		select {
		case <-poll.Done():
		case <-ticker.C:
		}
	}
}

func nativeReadCode(err error) string {
	var coded interface{ ReadErrorCode() string }
	if errors.As(err, &coded) {
		return coded.ReadErrorCode()
	}
	return ""
}

// The native fetch fence reports pending displacement. The context pin
// reports an already committed successor between evaluations. A latched
// failure (unavailable) and an interrupted script are never retried.
func replacementCode(code string) bool {
	return code == "fetch_replacing" || code == "stale_context"
}

func renderTimeout(bound time.Duration) *failure {
	return &failure{code: "ERR-WEB-FETCH-RENDER-TIMEOUT", message: fmt.Sprintf("the page did not reach document_ready_state=complete and render text within %s; retry the fetch", bound)}
}

func renderComplete(page Page, interactive bool) bool {
	return (interactive || page.DocumentReadyState == "complete") && (strings.TrimSpace(page.Text) != "" || mediaType(page.ContentType) == pdfMIME)
}
