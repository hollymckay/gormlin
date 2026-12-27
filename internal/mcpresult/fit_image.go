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
// A picture over MaxToolPixels or MaxToolSide is not decoded: leftOut says that the
// note, with the picture's size and that result's reference, takes its place.
func fitImage(ctx context.Context, call seam.MCPCallResult, source remoteBlock, original string) (fitted remoteBlock, note string, leftOut bool) {
	if source.Type != "image" || !supportedImage(source.MIMEType) {
		return source, "", false
	}
	data, err := base64.StdEncoding.DecodeString(source.Data)
	if err != nil {
		return source, "", false
	}
	width, height, err := imageprep.HeaderSize(bytes.NewReader(data))
	if err != nil || max(width, height) <= imageprep.MaxSide {
		return source, "", false
	}
	fields := []any{"module", "mcp", "server", call.Server, "tool", call.Tool, "source_width", width, "source_height", height}
	// Divided, not multiplied: a header can state sides whose product overflows.
	if max(width, height) > imageprep.MaxToolSide || width > imageprep.MaxToolPixels/max(height, 1) {
		slog.WarnContext(ctx, "MCP image not decoded", append(fields, "cause", "over the size limit for tool images", "limit_pixels", imageprep.MaxToolPixels, "limit_side", imageprep.MaxToolSide,
			"original_result", original, "effect", "the model gets a text line instead of the image")...)
		return source, fmt.Sprintf("[Gormlin: the tool's %d x %d image is not shown: it is over the limit of %d million pixels, or %d pixels a side, for a picture from a tool. It is kept in the original result %s.]",
			width, height, imageprep.MaxToolPixels/1_000_000, imageprep.MaxToolSide, original), true
	}
	sent, err := imageprep.Prepare(data)
	if err != nil {
		slog.WarnContext(ctx, "MCP image could not be scaled", append(fields, "cause", err, "effect", "the image is kept at its full size")...)
		return source, "", false
	}
	source.Data, source.MIMEType = base64.StdEncoding.EncodeToString(sent.Data), sent.MediaType
	slog.InfoContext(ctx, "MCP image scaled", append(fields, "width", sent.Width, "height", sent.Height, "receipt", true)...)
	return source, fmt.Sprintf("[Gormlin: the tool's %d x %d image is shown here at %d x %d.]", width, height, sent.Width, sent.Height), false
}
