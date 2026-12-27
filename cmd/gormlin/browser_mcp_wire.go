package main

// browser_mcp_wire.go covers protocol messages.

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jeffpierce/gormlin/internal/objects"
	"github.com/jeffpierce/gormlin/internal/tools"
)

const (
	// browserMCPIdentity is the origin kind, origin ID and standing agent of every call, and the key of its egress row.
	browserMCPIdentity   = "browser-mcp"
	browserMCPServerName = "gormlin-browser-mcp"
	// browserMCPMaxLine bounds one request line; a longer one ends the run, because the reader cannot find the next request.
	browserMCPMaxLine = 4 << 20
	// browserMCPMaxPending bounds the request lines read ahead of the one being answered; more ends the run, so the reader never blocks on a handoff and the end of input is always seen.
	browserMCPMaxPending = 4 * browserMCPMaxLine
	// browserMCPSettleTimeout is how long after the input or the run's context ends requests are still started, and how long a reply then has to be written.
	browserMCPSettleTimeout = 5 * time.Second
	// browserMCPResolveTimeout bounds one screenshot call from before its dispatch through its resolution, whether or not stdin is still open; it exceeds the worker's own 5 s waits so their typed errors arrive first.
	browserMCPResolveTimeout = 15 * time.Second
	browserMCPUndelivered    = "browser MCP: the screenshot could not be delivered"
	browserMCPScreenshotBusy = "browser MCP: an earlier screenshot on this tab has not finished; retry the screenshot after it does, other actions still run"
	browserMCPScreenshotMIME = "image/jpeg"
)

// browserMCPProtocols are the MCP revisions answered as asked; any other request gets the first.
// browserMCPURLElicitationProtocol is the one revision whose legacy URL elicitation (elicitationId and its completion notification) a parked takeover uses.
var browserMCPProtocols = []string{"2025-06-18", browserMCPURLElicitationProtocol, "2025-03-26", "2024-11-05"}

const browserMCPURLElicitationProtocol = "2025-11-25"

// JSON-RPC 2.0 error codes.
const (
	rpcParseError     = -32700
	rpcInvalidRequest = -32600
	rpcMethodNotFound = -32601
	rpcInvalidParams  = -32602
)

type browserMCPRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"` // absent on a notification, which gets no reply
	Method  *string         `json:"method"`
	Params  json.RawMessage `json:"params"`
	// Result and Error are set only on the client's reply to a request this server sent.
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

type browserMCPError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type browserMCPResponse struct {
	JSONRPC string           `json:"jsonrpc"`
	ID      json.RawMessage  `json:"id"`
	Result  any              `json:"result,omitempty"`
	Error   *browserMCPError `json:"error,omitempty"`
}

// browserMCPContent is one MCP content item: text, or an image whose Data goes out as base64.
type browserMCPContent struct {
	Type     string
	Text     string
	Data     []byte
	MIMEType string
}

func (c browserMCPContent) MarshalJSON() ([]byte, error) {
	if c.Type == tools.BlockTypeImage {
		return json.Marshal(struct {
			Type     string `json:"type"`
			Data     []byte `json:"data"`
			MIMEType string `json:"mimeType"`
		}{c.Type, c.Data, c.MIMEType})
	}
	return json.Marshal(struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}{c.Type, c.Text})
}

type browserMCPCallResult struct {
	Content []browserMCPContent `json:"content"`
	IsError bool                `json:"isError"`
}

type browserMCPTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// browserMCPResultAdapter turns a screenshot's object-backed result into one
// that carries the image bytes. It has no method here: a screenshot is refused
// as unavailable until cmd/gormlin/browser_mcp_result.go gives it resolveScreenshot.
type browserMCPResultAdapter struct{}

// browserMCPScreenshotResolver is the method the server looks for on a session's resolver.
type browserMCPScreenshotResolver interface {
	resolveScreenshot(ctx context.Context, store *objects.Store, result tools.ToolResult) (tools.ToolResult, error)
}
