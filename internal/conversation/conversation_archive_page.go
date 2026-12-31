package conversation

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"sort"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

const archivePageSize = 100

// ListArchivedConversationPage sorts all retained entries before applying a
// keyset cursor. A cursor from an earlier list is answered from the archive as
// it is now, starting after the cursor's position (its month, updated time and
// conversation id); the catalog revision it carries is not compared.
//
// The rows are grouped by month, newest month first (ruling gormlin:198): a row's month is the month folder its
// transcript is in (transcript_archive_months.go), or, for one still flat, the month of its last activity, which
// is where the boot mover files it. Within a month the most recently active comes first. Each row also says when
// it was archived (the compressed file's time, written once when it was archived).
//
// It holds no store-wide lock: each archived chat is read under its own transcript lock only
// (readArchivedRow), so a person's archive, restore or delete of another chat never waits for the
// list. A chat that cannot be read (half copied, damaged, deleted meanwhile) is left out of the
// list and logged; every other chat is still listed.
func (s *Store) ListArchivedConversationPage(ctx context.Context, raw string) (out seam.ArchivedConversationList, err error) {
	out.Conversations = []seam.ArchivedConversation{}
	cursor, cursorErr := parseConversationCursor(raw)
	if raw != "" && (cursorErr != nil || !jobfiles.IsArchiveMonth(cursor.Month)) {
		cause := "archive cursor has no valid month"
		if cursorErr != nil {
			cause = cursorErr.Error()
		}
		s.log.Info("conversation archive restarted from the first page", "module", "conversation", "cause", cause)
		out.CursorReset = true
		raw = ""
	}
	revision := hub.catalogRevision()
	if raw != "" && cursor.Revision != revision {
		s.log.Debug("conversation: archive page continues on the current archive", "module", "conversation",
			"cursor_revision", cursor.Revision, "catalog_revision", revision, "decision", "page_after_cursor_position",
			"cause", "archive_changed_since_cursor")
	}
	files, err := s.archiveFiles()
	if err != nil {
		return out, err
	}
	view, err := files.archiveView()
	if err != nil {
		return out, err
	}
	ids, err := view.ConversationIDs(ctx)
	if err != nil {
		return out, err
	}
	rows := make([]archivedRow, 0, len(ids))
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		row, ok := s.readArchivedRow(ctx, files, view, id)
		if ok {
			rows = append(rows, row)
		}
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].before(rows[j]) })
	if raw != "" {
		t, _ := time.Parse(time.RFC3339Nano, cursor.UpdatedAt)
		at := archivedRow{month: cursor.Month, facts: conversationFacts{UpdatedAt: t, ConversationID: cursor.ConversationID}}
		n := 0
		for n < len(rows) && !at.before(rows[n]) {
			n++
		}
		rows = rows[n:]
	}
	if len(rows) > archivePageSize {
		rows = rows[:archivePageSize]
		last := rows[len(rows)-1]
		b, _ := json.Marshal(conversationCursor{Revision: revision, UpdatedAt: last.facts.UpdatedAt.UTC().Format(time.RFC3339Nano), ConversationID: last.facts.ConversationID, Month: last.month})
		out.NextCursor = base64.RawURLEncoding.EncodeToString(b)
		out.Truncated = true
	}
	for _, r := range rows {
		f := r.facts
		out.Conversations = append(out.Conversations, seam.ArchivedConversation{ConversationID: f.ConversationID, StandingAgentID: f.StandingAgentID, Title: f.Title, Kind: s.conversationKind(ctx, f),
			Generation: f.Generation, CreatedAt: f.CreatedAt.UTC().Format(time.RFC3339Nano), Month: r.month, ArchivedAt: r.archivedAt})
	}
	return out, nil
}

// archivedRow is one archived chat of the list: its facts, its month group and when it was archived.
type archivedRow struct {
	facts      conversationFacts
	month      string
	archivedAt string
}

// archivedRowOf reads where the chat lies now: its month folder (else its last activity's month) and the time of
// its compressed file (empty for a plain archive made before compression: that file's time is its last append).
func archivedRowOf(files *TranscriptFiles, facts conversationFacts) archivedRow {
	month, archivedAt := files.archiveMetadata(string(facts.ConversationID), facts)
	return archivedRow{facts: facts, month: month, archivedAt: archivedAt}
}

// before orders the list: newest month first, then the most recently active, then by id.
func (r archivedRow) before(o archivedRow) bool {
	if r.month != o.month {
		return r.month > o.month
	}
	return newer(r.facts, o.facts)
}
