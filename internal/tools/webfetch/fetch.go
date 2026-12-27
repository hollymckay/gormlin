package webfetch

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/browser/dom"
	"github.com/jeffpierce/gormlin/internal/neterr"
)

// maxLoads bounds how many main-frame loads (a redirect or script navigation
// after the first) each restart the settle wait.
const maxLoads = 5

// failure is a refusal that names its cause; code is the stable ERR- code,
// or the shared read-snapshot code (cursor_stale, size_limit, ...) with its
// detail.
type failure struct {
	code    string
	message string
	detail  refusalDetail
}

func (f *failure) Error() string { return f.code + ": " + f.message }

// outcome is what a completed fetch observed besides the page itself.
type outcome struct {
	page          Page
	httpStatus    int  // of the last load event; 0 = none came
	unfinished    bool // read without a load event
	loads         int
	interactive   bool // read without the load event (loadWait)
	popupsRefused int
	loadMS        int64
	settleMS      int64
	readMS        int64
	renderWaitMS  int64
	extract       dom.Extraction // the whole text; empty for a PDF
	extractMS     int64
}

// run loads the page in an already-open session: it waits for load
// completion, then a settle during which later events still count, then
// probes until the page has rendered, then extracts the whole text once.
// ctx carries the total deadline.
func run(ctx context.Context, s Session, selector, fetchID, target string) (outcome, *failure) {
	var out outcome
	events := s.Events()
	began := time.Now()
	wait := loadWait{began: began, lastLog: began}
	probe := time.NewTicker(loadProbeInterval)
	defer probe.Stop()
	for out.loads == 0 && !out.interactive {
		select {
		case ev := <-events:
			if f := out.apply(ev); f != nil {
				return out, f
			}
		case <-probe.C:
			out.interactive = wait.probe(ctx, s)
			wait.progress(ctx, fetchID, target)
			if !out.interactive && time.Since(began) >= noTextLimit { // the probe has read any page with text by now
				return out, &failure{code: "ERR-WEB-FETCH-NO-TEXT", message: fmt.Sprintf("the page showed no text in %s and had not finished loading", noTextLimit)}
			}
		case <-ctx.Done():
			return out, timeoutFailure(ctx, "loading the page")
		}
	}
	out.loadMS = time.Since(began).Milliseconds()
	settleBegan := time.Now()
	settle := time.NewTimer(settleAfterLoad)
	defer settle.Stop()
	for settled := false; !settled; {
		select {
		case ev := <-events:
			if ev.Kind == EventSiteRefused {
				continue // the page is loaded; where it wanted to go on to never was
			}
			before := out.loads
			if f := out.apply(ev); f != nil {
				return out, f
			}
			if out.loads > before && out.loads <= maxLoads {
				if !settle.Stop() {
					select {
					case <-settle.C:
					default:
					}
				}
				settle.Reset(settleAfterLoad)
			}
		case <-settle.C:
			settled = true
		case <-ctx.Done():
			return out, timeoutFailure(ctx, "settling after load")
		}
	}
	out.settleMS = time.Since(settleBegan).Milliseconds()
	out.unfinished = out.loads == 0
	page, readMS, waitMS, f := readRenderedPage(ctx, s, renderWait, renderPoll, out.interactive)
	out.readMS, out.renderWaitMS = readMS, waitMS
	if f != nil {
		return out, f
	}
	out.page = page
	if pdfFailure(page) != nil {
		return out, nil // refused by the caller; the viewer has no text to extract
	}
	extractBegan := time.Now()
	extracted, err := s.Extract(ctx, selector)
	out.extract = extracted
	out.extractMS = time.Since(extractBegan).Milliseconds()
	if err != nil {
		if ctx.Err() != nil {
			return out, timeoutFailure(ctx, "extracting the page text")
		}
		return out, extractFailure(err, selector)
	}
	return out, nil
}

func (o *outcome) apply(ev Event) *failure {
	switch ev.Kind {
	case EventLoadEnd:
		o.loads++
		o.httpStatus = ev.Aux
	case EventLoadError:
		return &failure{code: "ERR-WEB-FETCH-LOAD", message: "the page failed to load: " + neterr.Text(ev.Aux)}
	case EventDownload:
		return &failure{code: "ERR-WEB-FETCH-DOWNLOAD", message: "the URL is a download; downloads are refused"}
	case EventPopup:
		o.popupsRefused++
	case EventSiteRefused:
		code := codeEgressCheck
		if ev.Aux != 0 {
			code = codeEgressRefused
		}
		return &failure{code: code, message: ev.Text}
	case EventRenderGone:
		return &failure{code: "ERR-WEB-FETCH-RENDERER", message: fmt.Sprintf("the page renderer process died (termination status %d)", ev.Aux)}
	}
	return nil
}

func timeoutFailure(ctx context.Context, stage string) *failure {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return &failure{code: "ERR-WEB-FETCH-TIMEOUT", message: "the caller's deadline ended the call while " + stage}
	}
	return &failure{code: "ERR-WEB-FETCH-CANCELLED", message: "the call was cancelled while " + stage}
}
