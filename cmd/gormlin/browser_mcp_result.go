package main

// browser_mcp_result.go -- the `--browser-mcp` screenshot resolver: it reads
// the JPEG the worker stored back from that worker's own object store,
// verified, so the MCP reply alone carries the image bytes.

import (
	"context"
	"errors"
	"strings"

	"github.com/jeffpierce/gormlin/internal/objects"
	"github.com/jeffpierce/gormlin/internal/tools"
)

// errBrowserMCPUnresolved carries no cause, URI or path, because the seam answers every resolver error with the same undelivered text.
var errBrowserMCPUnresolved = errors.New("browser MCP: the screenshot could not be resolved")

// resolveScreenshot returns a copy of result whose one image block holds the
// stored JPEG's bytes. The block must be the producer's shape: nil Data,
// image/jpeg, a size in 1..objects.MaxSize, and a URI equal to store.URI of
// the reference it names, so a foreign or non-canonical URI is never read.
// store.Read checks the file is regular, its length and its SHA-256, and
// reads at most size plus one byte. result itself is not changed.
func (browserMCPResultAdapter) resolveScreenshot(ctx context.Context, store *objects.Store, result tools.ToolResult) (tools.ToolResult, error) {
	if store == nil || result.IsError || (result.Failure != nil && result.Failure.Withheld != nil) {
		return tools.ToolResult{}, errBrowserMCPUnresolved
	}
	image := -1
	for i, block := range result.Blocks {
		if block.Type != tools.BlockTypeImage {
			continue
		}
		if image >= 0 {
			return tools.ToolResult{}, errBrowserMCPUnresolved
		}
		image = i
	}
	if image < 0 {
		return tools.ToolResult{}, errBrowserMCPUnresolved
	}
	block := result.Blocks[image]
	if block.Data != nil || block.MediaType != browserMCPScreenshotMIME || block.Size < 1 || block.Size > objects.MaxSize {
		return tools.ToolResult{}, errBrowserMCPUnresolved
	}
	ref := objects.Ref{Digest: block.URI[strings.LastIndexByte(block.URI, '/')+1:], MediaType: block.MediaType, Size: block.Size}
	if uri := store.URI(ref); uri == "" || uri != block.URI {
		return tools.ToolResult{}, errBrowserMCPUnresolved
	}
	data, err := store.Read(ctx, ref)
	if err != nil || int64(len(data)) != block.Size {
		return tools.ToolResult{}, errBrowserMCPUnresolved
	}
	resolved := result
	resolved.Blocks = append([]tools.Block(nil), result.Blocks...)
	resolved.Blocks[image].Data = data
	return resolved, nil
}
