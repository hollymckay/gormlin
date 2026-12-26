// Package mcpresult joins an observed remote MCP result to canonical tool
// content and immutable object storage. It never executes or retries a call.
package mcpresult

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/jsonsame"
	"github.com/jeffpierce/gormlin/internal/objects"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
	"github.com/jeffpierce/gormlin/internal/untrustedcontent"
)

const inlineBytes = 256 << 10

// knownResultTypes are the unfinished MCP result types an error may name.
// Any other resultType is the server's own text and is never repeated.
var knownResultTypes = map[string]bool{"input_required": true}

type Mapper struct{ Objects objects.Store }

type remoteEnvelope struct {
	Content           []json.RawMessage `json:"content"`
	StructuredContent json.RawMessage   `json:"structuredContent"`
	Meta              json.RawMessage   `json:"_meta"`
	IsError           bool              `json:"isError"`
	ResultType        string            `json:"resultType"`
}

func (m Mapper) Map(ctx context.Context, call seam.MCPCallResult) (tools.ToolResult, error) {
	if err := ctx.Err(); err != nil {
		return tools.ToolResult{}, err
	}
	if !json.Valid(call.Result) {
		return tools.ToolResult{}, errors.New("MCP returned an invalid result envelope")
	}
	original, err := m.put(ctx, call.Result, "application/json")
	if err != nil {
		return tools.ToolResult{}, fmt.Errorf("retain complete MCP result: %w", err)
	}
	var remote remoteEnvelope
	if err := json.Unmarshal(call.Result, &remote); err != nil {
		return tools.ToolResult{}, fmt.Errorf("MCP result fields are invalid; original retained at %s", original.URI)
	}
	if remote.ResultType != "" && remote.ResultType != "complete" {
		kind := "unrecognized result type"
		if knownResultTypes[remote.ResultType] {
			kind = remote.ResultType
		}
		return tools.ToolResult{}, fmt.Errorf("MCP returned an unfinished result (%s); it was retained at %s and was not retried", kind, original.URI)
	}
	metadata := map[string]any{"source": "mcp", "server": call.Server, "tool": call.Tool,
		"generation": call.Generation, "content_block_count": len(remote.Content), "is_error": remote.IsError,
		"original_result": original, "untrusted_data": true, "security_notice": untrustedcontent.Notice}
	canonical := &seam.ToolResult{IsError: remote.IsError, OriginalResult: &original}
	var structuredValue json.RawMessage
	hasFrame := false
	textOnly := true
	remaining := inlineBytes
	frames := make([]untrustedcontent.Frame, 0, len(remote.Content)+2)
	textSidecars := make([]seam.ContentBlock, 0, 2)
	if len(remote.StructuredContent) > 0 && string(remote.StructuredContent) != "null" {
		structured, frame, frameErr := frameJSON("mcp."+call.Server+"."+call.Tool+".structured_content", remote.StructuredContent)
		if frameErr != nil {
			return tools.ToolResult{}, fmt.Errorf("frame MCP structured content: %w", frameErr)
		}
		textBlock := framedJSONText("Structured content (JSON):", frame.Text)
		if len(structured)+len(textBlock.Text) <= remaining {
			canonical.StructuredContent = structured
			structuredValue = remote.StructuredContent
			remaining -= len(structured) + len(textBlock.Text)
			textSidecars = append(textSidecars, textBlock)
			frames = append(frames, frame)
		} else {
			metadata["structured_content_retained_in"] = original
		}
	}
	if len(remote.Meta) > 0 && string(remote.Meta) != "null" {
		remoteMeta, frame, frameErr := frameJSON("mcp."+call.Server+"."+call.Tool+".remote_meta", remote.Meta)
		if frameErr != nil {
			return tools.ToolResult{}, fmt.Errorf("frame MCP remote metadata: %w", frameErr)
		}
		visible, err := modelMeta(remoteMeta)
		if err != nil {
			return tools.ToolResult{}, fmt.Errorf("filter MCP metadata: %w", err)
		}
		var textBlock seam.ContentBlock
		if len(visible) > 0 {
			textBlock = framedJSONText("Remote metadata (JSON):", frame.Wrap(string(visible)))
		}
		if len(remoteMeta)+len(textBlock.Text) <= remaining {
			metadata["remote_meta"] = remoteMeta
			remaining -= len(remoteMeta) + len(textBlock.Text)
			if len(visible) > 0 {
				textSidecars = append(textSidecars, textBlock)
			}
			frames = append(frames, frame)
		} else {
			metadata["remote_meta_retained_in"] = original
		}
	}
	for index, raw := range remote.Content {
		var source remoteBlock
		if err := json.Unmarshal(raw, &source); err != nil {
			source = remoteBlock{Type: "invalid"}
		}
		// Check the original before dedup or projection drops block fields.
		// Only bare text is guaranteed to travel inside frames on every route.
		textOnly = textOnly && onlyFramedText(raw, source)
		// A compatibility copy doesn't consume inline space or become a
		// spurious attachment. Still scan and count it in the frame receipt.
		// Compare the original values before invisible-character removal.
		if structuredValue != nil && source.Type == "text" && jsonsame.Same([]byte(source.Text), structuredValue) {
			data := blockMetadata(source, index, original, &remaining)
			if !retainedFields(data) {
				_, scanned, err := frameBlock(fmt.Sprintf("mcp.%s.%s.block.%d", call.Server, call.Tool, index), seam.ContentBlock{Type: seam.ContentBlockText, Text: source.Text, Data: data})
				if err != nil {
					return tools.ToolResult{}, fmt.Errorf("frame MCP block %d: %w", index, err)
				}
				frames = append(frames, scanned...)
				structuredValue = nil
				continue
			}
		}
		if remaining < 2048 {
			retained := opaqueBlock("remaining content", index, original)
			retained.Text = fmt.Sprintf("Result blocks %d–%d remain in the complete original result.", index+1, len(remote.Content))
			canonical.Content.Blocks = append(canonical.Content.Blocks, retained)
			metadata["content_blocks_retained_from"] = index
			break
		}
		source, scaled, leftOut := fitImage(ctx, call, source, original.URI)
		if leftOut {
			remaining -= len(scaled)
			canonical.Content.Blocks = append(canonical.Content.Blocks, seam.ContentBlock{Type: seam.ContentBlockText, Text: scaled})
			continue
		}
		block, mapErr := m.block(ctx, source, index, original, &remaining)
		if mapErr != nil {
			return tools.ToolResult{}, fmt.Errorf("MCP block %d could not be retained; complete result remains at %s: %w", index, original.URI, mapErr)
		}
		framed, blockFrames, frameErr := frameBlock(fmt.Sprintf("mcp.%s.%s.block.%d", call.Server, call.Tool, index), block)
		if frameErr != nil {
			return tools.ToolResult{}, fmt.Errorf("frame MCP block %d: %w", index, frameErr)
		}
		block = framed
		encoded, _ := json.Marshal(block)
		if len(encoded) > remaining {
			block = opaqueBlock("content projection exceeds inline bound", index, original)
			encoded, _ = json.Marshal(block)
		} else {
			// Count only frames kept inline, never metadata or replacement labels.
			hasFrame = hasFrame || block.Text != ""
			frames = append(frames, blockFrames...)
		}
		remaining -= len(encoded)
		canonical.Content.Blocks = append(canonical.Content.Blocks, block)
		if scaled != "" {
			remaining -= len(scaled)
			textSidecars = append(textSidecars, seam.ContentBlock{Type: seam.ContentBlockText, Text: scaled})
		}
	}
	canonical.Content.Blocks = append(canonical.Content.Blocks, textSidecars...)
	if len(canonical.Content.Blocks) == 0 {
		canonical.Content = seam.TextContent("")
	}
	metadata["model_view"] = modelView(canonical.Content.Blocks, metadata, hasFrame || len(textSidecars) != 0, textOnly)
	canonical.Metadata, err = json.Marshal(metadata)
	if err != nil {
		return tools.ToolResult{}, err
	}
	recordFrames(ctx, call, frames...)
	return tools.ToolResult{Content: string(canonical.Metadata), IsError: remote.IsError, Canonical: canonical}, nil
}

func framedJSONText(label, framed string) seam.ContentBlock {
	return seam.ContentBlock{Type: seam.ContentBlockText, Text: label + "\n" + framed}
}

func (m Mapper) put(ctx context.Context, data []byte, mediaType string) (seam.ToolResultArtifactRef, error) {
	ref, err := m.Objects.Put(ctx, data, mediaType)
	if err != nil {
		return seam.ToolResultArtifactRef{}, err
	}
	return seam.ToolResultArtifactRef{URI: m.Objects.URI(ref), MediaType: ref.MediaType, Size: ref.Size, SHA256: ref.Digest}, nil
}
