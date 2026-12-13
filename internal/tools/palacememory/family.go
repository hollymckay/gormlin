// Package palacememory exposes the bounded Palace memory CRUD/find tool.
package palacememory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

const FamilyName = "palace_memory"

const schema = `{"type":"object","additionalProperties":false,"required":["action"],"properties":{"action":{"type":"string","enum":["query","get","save","delete","databases","edit","copy_forward"]},"database":{"type":"string"},"text":{"type":"string"},"archive":{"type":"string","enum":["active","archived","all"]},"offset":{"type":"integer"},"limit":{"type":"integer"},"memory_id":{"type":"integer","minimum":0},"offset_bytes":{"type":"integer","minimum":0},"max_bytes":{"type":"integer","minimum":1,"maximum":65536},"edits":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["search"],"properties":{"search":{"type":"string","minLength":1},"replace":{"type":"string"}}}},"memory":{"type":"object","additionalProperties":false,"properties":{"memory_id":{"type":"integer","minimum":0},"memory_type":{"type":"string"},"subject":{"type":"string"},"content":{"type":"string"},"keywords":{"type":"array","items":{"type":"string"}},"tags":{"type":"array","items":{"type":"string"}},"foundational":{"type":"boolean"},"archived":{"type":"boolean"}}}}}`

type Error struct {
	Code    seam.Code
	Message string
	Cause   error
}

func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Message == "" {
		return string(e.Code)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

func (e *Error) Unwrap() error { return e.Cause }

type Config struct{ Service seam.PalaceMemoryService }

func Definition() tools.ToolDefinition {
	return tools.ToolDefinition{
		Name: FamilyName,
		Description: "Find and manage Palace memories. databases lists the databases and your default (takes no database). query searches with text (archive: active, archived or all). get reads one memory by memory_id. save writes one. edit applies ordered exact search/replace edits to the current content by memory_id; replace omitted deletes the match. copy_forward duplicates a memory byte-for-byte into a new entry by memory_id. delete removes one by memory_id. " +
			"Omit database to use your personal database, then the global default. Saving to a database name that does not exist creates it (1-64 letters, digits, _ or -, starting with a letter or digit). " +
			"save without memory_id creates a memory and returns its id; content is required. save with memory_id updates it: subject, memory_type, content, keywords, tags and foundational you leave out stay as they are. archived is always applied (leaving it out saves false). Send an empty list to clear keywords or tags, foundational false to unset it. Content may not be empty and may be up to 8 MiB. " +
			"get returns up to max_bytes (default 65536) of content from offset_bytes, with the total size and the next offset. " +
			"A new memory may come back linked occurrence_of an existing one (keyword and meaning agreed) or with possible occurrences listed; unlink with palace graph if the link is wrong.",
		InputSchema: []byte(schema),
	}
}

func Register(registry *tools.Registry, service seam.PalaceMemoryService) {
	if registry != nil {
		registry.RegisterRich(Definition(), Handler(service))
	}
}

func Handler(service seam.PalaceMemoryService) tools.RichHandler {
	return func(ctx context.Context, call tools.ToolCall) (tools.ToolResult, error) {
		if service == nil {
			err := &Error{Code: seam.CodeRouteUnavailable, Message: "Palace memory authority is unavailable"}
			warnUnparsedActionRefusal(ctx, call.Arguments, err)
			return tools.ToolResult{}, err
		}
		p, err := decode(call.Arguments)
		if err != nil {
			warnUnparsedActionRefusal(ctx, call.Arguments, err)
			return tools.ToolResult{}, err
		}
		if p.Action != "databases" {
			p.Database = tools.ResolvePalaceDatabase(ctx, p.Database)
		}
		if p.Action != "databases" && p.Database == "" {
			err := invalid("database is required when neither a captured personal database nor a configured global default is available")
			warnActionRefusal(ctx, p.Action, p.Database, requestMemoryID(p), err)
			return tools.ToolResult{}, err
		}
		if err := ctx.Err(); err != nil {
			refusal := &Error{Code: seam.CodeCancelled, Message: "Palace memory operation was cancelled", Cause: err}
			warnActionRefusal(ctx, p.Action, p.Database, requestMemoryID(p), refusal)
			return tools.ToolResult{}, refusal
		}
		if err := authorize(ctx, p); err != nil {
			warnActionRefusal(ctx, p.Action, p.Database, requestMemoryID(p), err)
			return tools.ToolResult{}, err
		}
		slog.DebugContext(ctx, "Palace memory tool dispatch", "module", "tools", "family", FamilyName, "action", p.Action, "database", p.Database)
		switch p.Action {
		case "databases":
			return listDatabases(ctx, service)
		case "query":
			page, callErr := service.QueryMemories(ctx, p.Query())
			if callErr != nil {
				return tools.ToolResult{}, serviceErrorFor(ctx, service, callErr)
			}
			return boundedJSON(queryResult{Database: page.Database, Memories: page.Memories, Total: page.Total, Offset: page.Offset, Limit: page.Limit})
		case "get":
			memory, callErr := service.ReadMemory(ctx, p.Database, *p.MemoryID)
			if callErr != nil {
				return tools.ToolResult{}, serviceErrorFor(ctx, service, callErr)
			}
			offset, max := p.Range()
			memory, contentRange, err := rangeMemory(memory, offset, max)
			if err != nil {
				return tools.ToolResult{}, err
			}
			return boundedJSON(getResult{Database: p.Database, Memory: memory, ContentRange: contentRange})
		case "save", "delete", "edit", "copy_forward":
			// The role guard needs provenance, not just the principal: a DAG task or
			// spawned agent can run as Prime (gormlin_bugs:258).
			ctx = tools.WithPrimeProvenance(ctx)
			receipt, callErr := service.MutateMemory(ctx, p.Mutation())
			if callErr != nil {
				if p.Action == "edit" || p.Action == "copy_forward" {
					warnActionRefusal(ctx, p.Action, p.Database, *p.MemoryID, callErr)
				}
				return tools.ToolResult{}, serviceErrorFor(ctx, service, callErr)
			}
			if p.Action != "edit" && p.Action != "copy_forward" {
				return boundedJSON(mutationResult{Database: receipt.Database, MemoryID: receipt.Memory.ID, CitationEdges: receipt.CitationEdges, Occurrence: receipt.Occurrence})
			}
			before := len([]byte(receipt.Memory.Content))
			prior := receipt.ReplacedUpdatedAt
			edits := p.editList()
			if p.Action == "edit" {
				before = contentBytesBefore(receipt.Memory.Content, edits)
			}
			editsApplied := 0
			if p.Action == "edit" {
				editsApplied = len(edits)
			}
			slog.InfoContext(ctx, "Palace memory tool receipt", "module", "tools", "family", FamilyName, "receipt", true, "action", p.Action, "database", receipt.Database, "memory_id", *p.MemoryID, "new_memory_id", receipt.Memory.ID, "edits_applied", editsApplied, "content_bytes_before", before, "content_bytes_after", len([]byte(receipt.Memory.Content)), "prior_version", prior)
			sourceID := int64(0)
			if p.Action == "copy_forward" {
				sourceID = *p.MemoryID
			}
			return boundedJSON(editCopyResult{Database: receipt.Database, MemoryID: receipt.Memory.ID, SourceMemoryID: sourceID, EditsApplied: editsApplied, ContentBytesBefore: before, ContentBytesAfter: len([]byte(receipt.Memory.Content)), PriorVersion: prior, CitationEdges: receipt.CitationEdges})
		default:
			return tools.ToolResult{}, &Error{Code: seam.CodeProtocolUnqualified, Message: "unknown Palace memory action"}
		}
	}
}

func warnUnparsedActionRefusal(ctx context.Context, raw []byte, err error) {
	var request struct {
		Action   string          `json:"action"`
		Database string          `json:"database"`
		MemoryID json.RawMessage `json:"memory_id"`
	}
	if json.Unmarshal(raw, &request) == nil && (request.Action == "edit" || request.Action == "copy_forward") {
		var id int64
		_ = json.Unmarshal(request.MemoryID, &id)
		warnActionRefusal(ctx, request.Action, request.Database, id, err)
	}
}

func warnActionRefusal(ctx context.Context, action, database string, id int64, err error) {
	if action != "edit" && action != "copy_forward" {
		return
	}
	cause := string(seam.CodeProtocolUnqualified)
	var typed seam.TypedError
	if errors.As(err, &typed) && typed.UnderlyingCause.Type != "" {
		cause = typed.UnderlyingCause.Type
	} else {
		var toolError *Error
		if errors.As(err, &toolError) && toolError.Code != "" {
			cause = string(toolError.Code)
		}
	}
	slog.WarnContext(ctx, "Palace memory tool refusal", "receipt", true, "action", action, "database", database, "memory_id", id, "cause", cause)
}

type queryResult struct {
	Database string                     `json:"database"`
	Memories []seam.PalaceMemorySummary `json:"memories"`
	Total    int                        `json:"total"`
	Offset   int                        `json:"offset"`
	Limit    int                        `json:"limit"`
}

type getResult struct {
	Database     string            `json:"database"`
	Memory       seam.PalaceMemory `json:"memory"`
	ContentRange contentRange      `json:"content_range"`
}

// mutationResult is all a save or delete tells the caller: where it landed
// and which memory it is.
// CitationEdges reports the citation edges the write kept in step; outcome
// pending means some have not landed yet and the store is retrying them.
type mutationResult struct {
	Database      string                          `json:"database"`
	MemoryID      int64                           `json:"memory_id"`
	CitationEdges *seam.PalaceCitationEdgeOutcome `json:"citation_edges,omitempty"`
	// Occurrence is what the save-time occurrence check decided for a new
	// memory (see internal/toolface/occurrence_on_save.go); absent on delete.
	Occurrence *seam.PalaceOccurrenceOutcome `json:"occurrence,omitempty"`
}

type editCopyResult struct {
	Database           string                          `json:"database"`
	MemoryID           int64                           `json:"memory_id"`
	SourceMemoryID     int64                           `json:"source_memory_id,omitempty"`
	EditsApplied       int                             `json:"edits_applied"`
	ContentBytesBefore int                             `json:"content_bytes_before"`
	ContentBytesAfter  int                             `json:"content_bytes_after"`
	PriorVersion       string                          `json:"prior_version,omitempty"`
	CitationEdges      *seam.PalaceCitationEdgeOutcome `json:"citation_edges,omitempty"`
}

func contentBytesBefore(after string, edits []seam.PalaceMemoryEdit) int {
	n := len([]byte(after))
	for _, edit := range edits {
		n += len([]byte(edit.Search))
		if edit.Replace != nil {
			n -= len([]byte(*edit.Replace))
		}
	}
	return n
}

type contentRange struct {
	OffsetBytes     int  `json:"offset_bytes"`
	ReturnedBytes   int  `json:"returned_bytes"`
	TotalBytes      int  `json:"total_bytes"`
	NextOffsetBytes int  `json:"next_offset_bytes"`
	Complete        bool `json:"complete"`
	EOF             bool `json:"eof"`
}

func rangeMemory(memory seam.PalaceMemory, offset, max int) (seam.PalaceMemory, contentRange, error) {
	content := []byte(memory.Content)
	if !utf8.Valid(content) {
		return seam.PalaceMemory{}, contentRange{}, invalid("memory content is not valid UTF-8")
	}
	if offset < 0 || offset > len(content) {
		return seam.PalaceMemory{}, contentRange{}, invalid("offset_bytes is outside the content or not a UTF-8 boundary")
	}
	if offset < len(content) && offset > 0 && !utf8.RuneStart(content[offset]) {
		return seam.PalaceMemory{}, contentRange{}, invalid("offset_bytes is not a UTF-8 boundary")
	}
	end := offset + max
	if end > len(content) {
		end = len(content)
	}
	rawEnd := end
	for end > offset && end < len(content) && !utf8.RuneStart(content[end]) {
		end--
	}
	if rawEnd > offset && end == offset {
		return seam.PalaceMemory{}, contentRange{}, invalid("max_bytes is smaller than the next UTF-8 rune")
	}
	memory.Content = string(content[offset:end])
	return memory, contentRange{OffsetBytes: offset, ReturnedBytes: end - offset, TotalBytes: len(content), NextOffsetBytes: end,
		Complete: offset == 0 && end == len(content), EOF: end == len(content)}, nil
}

func boundedJSON(value any) (tools.ToolResult, error) {
	raw, err := tools.MarshalResult(value)
	if err != nil {
		return tools.ToolResult{}, &Error{Code: seam.CodeProtocolUnqualified, Message: "Palace memory result could not be encoded", Cause: err}
	}
	if len(raw) > 768<<10 {
		return tools.ToolResult{}, &Error{Code: seam.CodeProtocolUnqualified, Message: "Palace memory result exceeds the 768 KiB tool bound"}
	}
	return tools.JSONResult(value)
}

func serviceError(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return &Error{Code: seam.CodeCancelled, Message: "Palace memory operation was cancelled", Cause: err}
	}
	var typed seam.TypedError
	if errors.As(err, &typed) && typed.Code != "" {
		message := typed.Message
		if message == "" {
			message = "Palace memory operation failed"
		}
		return &Error{Code: typed.Code, Message: message, Cause: err}
	}
	var typedPtr *seam.TypedError
	if errors.As(err, &typedPtr) && typedPtr != nil && typedPtr.Code != "" {
		message := typedPtr.Message
		if message == "" {
			message = "Palace memory operation failed"
		}
		return &Error{Code: typedPtr.Code, Message: message, Cause: err}
	}
	return &Error{Code: seam.CodeRouteUnavailable, Message: err.Error(), Cause: err}
}
