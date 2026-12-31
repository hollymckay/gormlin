package conversation

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type conversationCursor struct {
	Revision       int64         `json:"revision"`
	UpdatedAt      string        `json:"updated_at"`
	ConversationID seam.OpaqueID `json:"conversation_id"`
	Month          string        `json:"month,omitempty"` // the archived list's month group (conversation_archive_page.go)
}

func parseConversationCursor(raw string) (conversationCursor, error) {
	var c conversationCursor
	if raw == "" {
		return c, nil
	}
	if len(raw) > 2048 {
		return c, catalogError(seam.CodeCatalogStale, "cursor_invalid", "The catalog cursor is invalid; refresh the catalog.")
	}
	body, err := base64.RawURLEncoding.DecodeString(raw)
	if err == nil {
		err = json.Unmarshal(body, &c)
	}
	if err == nil {
		_, err = time.Parse(time.RFC3339Nano, c.UpdatedAt)
	}
	if err != nil || c.Revision < 1 || c.ConversationID == "" {
		return c, catalogError(seam.CodeCatalogStale, "cursor_invalid", "The catalog cursor is invalid; refresh the catalog.")
	}
	return c, nil
}

// newer reports whether a sorts before b in the catalog's order: most
// recently active first, ties by conversation ID.
func newer(a, b conversationFacts) bool {
	if !a.UpdatedAt.Equal(b.UpdatedAt) {
		return a.UpdatedAt.After(b.UpdatedAt)
	}
	return a.ConversationID > b.ConversationID
}

// QueryConversations joins the standing route and every conversation's
// transcript facts. The cursor is a keyset coordinate within one in-process
// catalog revision; a changed revision refuses the page.
func (s *Store) QueryConversations(ctx context.Context, query seam.ConversationCatalogQuery) (out seam.ConversationCatalog, err error) {
	started, trace := time.Now(), &catalogTrace{}
	defer func() { s.logCatalogRead(query, out, trace, started, err) }()
	out.Conversations = []seam.ConversationCatalogEntry{}
	limit := query.Limit
	if limit == 0 {
		limit = 25
	}
	if limit < 1 || limit > 100 {
		return out, catalogError(seam.CodeProtocolUnqualified, "catalog_limit", "Catalog page size must be between 1 and 100.")
	}
	cursor, err := parseConversationCursor(query.Cursor)
	if err != nil {
		return out, err
	}
	out.Revision = hub.catalogRevision()
	out.StandingRoute, err = readStandingRoute(ctx)
	if errors.Is(err, errNotFound) {
		return out, catalogError(seam.CodeStandingRouteStale, "route_not_initialized", "The standing route has not been initialized.")
	}
	if err != nil {
		return out, err
	}
	all, err := listConversationFactsTraced(ctx, trace)
	if err != nil {
		return out, err
	}
	sort.Slice(all, func(i, j int) bool { return newer(all[i], all[j]) })
	// The cursor is a keyset coordinate (last activity, ID): a conversation that
	// took a turn between pages moves in the order but never breaks the page.
	start := 0
	if query.Cursor != "" {
		after, _ := time.Parse(time.RFC3339Nano, cursor.UpdatedAt)
		anchor := conversationFacts{ConversationID: cursor.ConversationID, UpdatedAt: after}
		for start < len(all) && !newer(anchor, all[start]) {
			start++
		}
	}
	for i := start; i < len(all); i++ {
		f := all[i]
		if len(out.Conversations) == limit {
			last := out.Conversations[len(out.Conversations)-1]
			body, marshalErr := json.Marshal(conversationCursor{Revision: out.Revision,
				UpdatedAt: last.UpdatedAt.UTC().Format(time.RFC3339Nano), ConversationID: last.ConversationID})
			if marshalErr != nil {
				return out, marshalErr
			}
			next := base64.RawURLEncoding.EncodeToString(body)
			out.NextCursor = &next
			break
		}
		entry := seam.ConversationCatalogEntry{
			ConversationCoordinate: seam.ConversationCoordinate{ConversationID: f.ConversationID,
				StandingAgentID: f.StandingAgentID, HeadID: f.HeadID, Generation: f.Generation},
			Title: f.Title, MetadataRevision: f.MetadataRevision, RootConversationID: f.Root,
			ParentConversationID: f.Parent, BranchHeadID: f.BranchHead, CreatedAt: f.CreatedAt, UpdatedAt: f.UpdatedAt, MessageCount: f.MessageCount}
		entry.IsCurrentMain = entry.ConversationID == out.StandingRoute.Target.ConversationID
		entry.SpawnedChild, err = s.spawnedChildConversation(ctx, entry.ConversationID)
		if err != nil {
			return out, err
		}
		entry.IsCurrentAgentMain, err = agentMain(ctx, entry.StandingAgentID, entry.ConversationID)
		if err != nil {
			return out, err
		}
		out.Conversations = append(out.Conversations, entry)
	}
	return out, nil
}

// logCatalogRead writes the list read's one line: at debug always, at INFO
// when it took longer than slowListRead. It names counts and identities only.
func (s *Store) logCatalogRead(query seam.ConversationCatalogQuery, out seam.ConversationCatalog, trace *catalogTrace, started time.Time, err error) {
	if s == nil || s.log == nil {
		return
	}
	elapsed := time.Since(started)
	level := slog.LevelDebug
	if elapsed >= slowListRead {
		level = slog.LevelInfo
	}
	outcome, cause, causeType := "served", "", ""
	if err != nil {
		// A list that was not served is a fault whatever the debug selection:
		// its line names the step's own error.
		outcome, cause, causeType, level = "failed", err.Error(), fmt.Sprintf("%T", err), slog.LevelWarn
	}
	limit := query.Limit
	if limit == 0 {
		limit = 25
	}
	s.log.Log(context.Background(), level, "conversation: catalog read", "module", string(seam.ModuleConversation), "outcome", outcome,
		"limit", limit, "cursor_present", query.Cursor != "", "rows", len(out.Conversations), "has_next", out.NextCursor != nil,
		"transcripts_known", trace.listed, "transcripts_parsed", trace.loaded, "conversations_derived", trace.computed, "conversations_kept", trace.kept,
		"conversations_from_summaries", trace.summaries,
		"catalog_revision", out.Revision, "standing_route_id", out.StandingRoute.RouteID, "route_revision", out.StandingRoute.Revision,
		"main_conversation_id", out.StandingRoute.Target.ConversationID, "elapsed_ms", elapsed.Milliseconds(),
		"error_type", causeType, "cause", cause)
}
