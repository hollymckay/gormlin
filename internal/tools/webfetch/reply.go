package webfetch

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/browser/readsnap"
	"github.com/jeffpierce/gormlin/internal/tools"
	"github.com/jeffpierce/gormlin/internal/untrustedcontent"
)

// finalURL is the document whose text is returned: the extraction's, or the
// probe's when the page was not extracted (a PDF).
func (o outcome) finalURL() string {
	if o.extract.URL != "" {
		return o.extract.URL
	}
	return o.page.URL
}

// unfinishedNote is for a page that was read without its load event.
const unfinishedNote = "This page had not finished loading when it was read; it may be incomplete."

// statusField is empty when no status is known: a 0 is not a status.
func statusField(status int) string {
	if status == 0 {
		return ""
	}
	return fmt.Sprintf(" http_status=%d", status)
}

// succeed stores the extracted text as a snapshot and returns its first (or,
// with from_end, last) page. The fetch page is already closed.
func succeed(ctx context.Context, store *readsnap.Store, fetchID, host, agent string, req request, out outcome, began time.Time) (tools.ToolResult, error) {
	if f := pdfFailure(out.page); f != nil {
		slog.InfoContext(ctx, "web_fetch pdf not extracted", "module", module, "fetch_id", fetchID, "host", host,
			"http_status", out.httpStatus, "content_type", mediaType(out.page.ContentType), "body_bytes", out.page.BodyBytes, "text_chars", len([]rune(out.page.Text)))
		return refuse(ctx, fetchID, host, f, began)
	}
	languageCheck := checkLanguage(req.Language, out.page.NavigatorLanguage)
	ex := out.extract
	title := ex.Title
	if title == "" {
		title = out.page.Title
	}
	meta := readsnap.Meta{URL: out.finalURL(), Title: title, Selector: req.Selector, MatchCount: ex.MatchCount, TakenAt: ex.TakenAt, LoadUnfinished: out.unfinished,
		Walk: readsnap.WalkStats{VisitedNodes: ex.Stats.VisitedNodes, WalkMs: ex.Stats.WalkMS}}
	p, err := store.PutText(readsnap.PutRequest{Owner: snapshotOwner(agent, fetchID), Kind: snapshotKind, Meta: meta,
		FromEnd: req.FromEnd, Limit: req.Limit}, ex.Text)
	if err != nil {
		return refuse(ctx, fetchID, host, snapFailure(err), began)
	}
	slog.InfoContext(ctx, "web_fetch finished", "module", module, "fetch_id", fetchID, "host", host,
		"outcome", "ok", "source", "fetch", "fetch_slot", "taken", "snapshot_id", p.SnapshotID,
		"position", p.Position, "end", p.End, "page_chars", p.Count, "total_chars", p.Total,
		"page_bytes", p.ContentBytes, "snapshot_bytes", len(ex.Text), "from_end", req.FromEnd, "limit", p.Limit, "language", languageForLog(req.Language), "language_check", languageCheck, "navigator_language", languageForLog(out.page.NavigatorLanguage),
		"selector_present", req.Selector != "", "match_count", ex.MatchCount, "has_next", p.NextCursor != "", "has_prev", p.PrevCursor != "",
		"walk_ms", ex.Stats.WalkMS, "visited_nodes", ex.Stats.VisitedNodes, "deep_text_nodes_skipped", ex.Stats.DeepTextNodesSkipped,
		"chunks", ex.Stats.Chunks, "transfer_ms", ex.Stats.TransferMS, "extract_ms", out.extractMS,
		"http_status", out.httpStatus, "unfinished", out.unfinished, "loads", out.loads, "read_without_load_event", out.interactive, "popups_refused", out.popupsRefused,
		"document_ready_state", readyState(out.page.DocumentReadyState), "content_type", mediaType(out.page.ContentType),
		"load_ms", out.loadMS, "settle_ms", out.settleMS, "render_wait_ms", out.renderWaitMS, "read_ms", out.readMS,
		"duration_ms", time.Since(began).Milliseconds())
	head := fmt.Sprintf("source=fetch%s popups_refused=%d", statusField(out.httpStatus), out.popupsRefused)
	if req.Language != "" {
		head += " language=" + languageForLog(req.Language) + " language_check=" + languageCheck + " navigator_language=" + languageForLog(out.page.NavigatorLanguage)
	}
	note := ""
	if p.Total == 0 {
		note = emptyNote(out.page)
		slog.DebugContext(ctx, "web_fetch page empty after render wait", "module", module, "fetch_id", fetchID, "host", host,
			"document_ready_state", readyState(out.page.DocumentReadyState), "render_wait_ms", out.renderWaitMS, "effect", "agent_received_empty_page_note")
	}
	return pageResult(ctx, fetchID, p, head, note)
}

// pageResult is one page as the model sees it: the paging facts (all values
// Gormlin made, outside the frame), then URL, title and the page text inside
// the untrusted frame.
func pageResult(ctx context.Context, fetchID string, p readsnap.Page, head, note string) (tools.ToolResult, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "%s ok: fetch_id=%s snapshot_id=%s %s position=%d end=%d page_chars=%d page_size=%d total_chars=%d snapshot_taken_at=%s snapshot_age_ms=%d",
		actionName, fetchID, p.SnapshotID, head, p.Position, p.End, p.Count, p.Limit, p.Total,
		p.TakenAt.UTC().Format(time.RFC3339Nano), p.AgeMs)
	if p.Meta.Selector != "" {
		fmt.Fprintf(&b, "\nselector: %q match_count=%d (this snapshot holds the first match only)", p.Meta.Selector, p.Meta.MatchCount)
	}
	if p.NextCursor != "" {
		b.WriteString("\nnext_cursor: " + wrapCursor(fetchID, p.NextCursor))
	} else {
		b.WriteString("\nlast_page: true")
	}
	if p.PrevCursor != "" {
		b.WriteString("\nprev_cursor: " + wrapCursor(fetchID, p.PrevCursor))
	}
	if p.Meta.LoadUnfinished {
		b.WriteString("\nnote: " + unfinishedNote)
	}
	if note != "" {
		b.WriteString("\nnote: " + note)
	}
	frame, err := untrustedcontent.Text(actionName, "URL: "+p.Meta.URL+"\nTitle: "+p.Meta.Title+"\n\n"+p.Text)
	if err != nil {
		return refuse(ctx, fetchID, "", &failure{code: "ERR-WEB-FETCH-FRAME", message: "the page could not be safely framed, so Gormlin withheld it"}, time.Now())
	}
	execution := tools.ExecutionContextFrom(ctx)
	untrustedcontent.Receipt(ctx, module, string(execution.OperationID), module, "frame", "fetched page content is untrusted", frame)
	return tools.TextResult(b.String() + "\n" + frame.Text), nil
}
