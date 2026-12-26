package mcpresult

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/imageprep"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// fitImage scales an MCP image over the size a chat takes (imageprep.MaxSide)
// and returns the note that tells the model both sizes, since a server may take
// clicks in its own pixels. The complete original result keeps the full picture.
func fitImage(ctx context.Context, call seam.MCPCallResult, source remoteBlock) (remoteBlock, string) {
	if source.Type != "image" || !supportedImage(source.MIMEType) {
		return source, ""
	}
	data, err := base64.StdEncoding.DecodeString(source.Data)
	if err != nil {
		return source, ""
	}
	width, height, err := imageprep.HeaderSize(bytes.NewReader(data))
	if err != nil || max(width, height) <= imageprep.MaxSide {
		return source, ""
	}
	fields := []any{"module", "mcp", "server", call.Server, "tool", call.Tool, "source_width", width, "source_height", height}
	sent, err := imageprep.Prepare(data)
	if err != nil {
		slog.WarnContext(ctx, "MCP image could not be scaled", append(fields, "cause", err, "effect", "the image is kept at its full size")...)
		return source, ""
	}
	source.Data, source.MIMEType = base64.StdEncoding.EncodeToString(sent.Data), sent.MediaType
	slog.InfoContext(ctx, "MCP image scaled", append(fields, "width", sent.Width, "height", sent.Height, "receipt", true)...)
	return source, fmt.Sprintf("[Gormlin: the tool's %d x %d image is shown here at %d x %d.]", width, height, sent.Width, sent.Height)
}
