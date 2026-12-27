package main

// browser_mcp_result_fixture_test.go covers screenshot response fixtures.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/objects"
	"github.com/jeffpierce/gormlin/internal/tools"
)

// browserMCPWireReply is one tools/call reply as the MCP client decodes it; an image's base64 data decodes into Data.
type browserMCPWireReply struct {
	Result struct {
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Data     []byte `json:"data"`
			MIMEType string `json:"mimeType"`
		} `json:"content"`
		IsError bool `json:"isError"`
	} `json:"result"`
	Error *browserMCPError `json:"error"`
}

// browserMCPResultCall sends one tools/call line through the server's stdio loop and decodes its one reply, bounded by a 5 s context.
func browserMCPResultCall(t *testing.T, s *browserMCPServer, arguments string) browserMCPWireReply {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"browser","arguments":` + arguments + "}}\n"
	var out bytes.Buffer
	if err := s.serve(ctx, strings.NewReader(line), &out); err != nil {
		t.Fatalf("serve: %v", err)
	}
	var reply browserMCPWireReply
	if err := json.Unmarshal(out.Bytes(), &reply); err != nil {
		t.Fatalf("reply is not one tools/call result: %d undecodable bytes (%s)", out.Len(), browserMCPDecodeLabel(err))
	}
	if reply.Error != nil {
		t.Fatalf("reply is not one tools/call result: rpc error %s with a %d-byte message", browserMCPRPCLabel(reply.Error.Code), len(reply.Error.Message))
	}
	return reply
}

// browserMCPDecodeLabel names a decode failure by its error type alone, because a decoder's message can quote wire bytes.
func browserMCPDecodeLabel(err error) string {
	var syntax *json.SyntaxError
	var mistyped *json.UnmarshalTypeError
	var corrupt base64.CorruptInputError
	switch {
	case errors.As(err, &syntax):
		return "syntax"
	case errors.As(err, &mistyped):
		return "type"
	case errors.As(err, &corrupt):
		return "base64"
	}
	return "other"
}

// browserMCPRPCLabel names a JSON-RPC error code by its standard name, or "other", so a failure never echoes the error's message.
func browserMCPRPCLabel(code int) string {
	switch code {
	case -32700:
		return "parse"
	case -32600:
		return "invalid-request"
	case -32601:
		return "method-not-found"
	case -32602:
		return "invalid-params"
	case -32603:
		return "internal"
	}
	return "other"
}

// browserMCPTypeLabel is a wire item type when it is one the client knows, else "other", so a failure never echoes an arbitrary string.
func browserMCPTypeLabel(typ string) string {
	if typ == "text" || typ == "image" {
		return typ
	}
	return "other"
}

// browserMCPMIMELabel is a MIME type when it is absent or the screenshot's, else "other", so a failure never echoes an arbitrary string.
func browserMCPMIMELabel(mime string) string {
	switch mime {
	case "":
		return "none"
	case browserMCPScreenshotMIME:
		return mime
	}
	return "other"
}

// browserMCPReplyShape describes a reply by its error flag, type labels and byte counts, because a failing assertion must print no reply text, MIME or image data.
func browserMCPReplyShape(reply browserMCPWireReply) string {
	items := make([]string, 0, len(reply.Result.Content))
	for _, item := range reply.Result.Content {
		items = append(items, fmt.Sprintf("%s(text=%dB data=%dB mime=%s/%dB)",
			browserMCPTypeLabel(item.Type), len(item.Text), len(item.Data), browserMCPMIMELabel(item.MIMEType), len(item.MIMEType)))
	}
	return fmt.Sprintf("isError=%v content=[%s]", reply.Result.IsError, strings.Join(items, " "))
}

// browserMCPResultServer substitutes a fake worker for the browser MCP server's CEF pool.
func browserMCPResultServer(store *objects.Store, resolver any, worker tools.RichHandler) *browserMCPServer {
	server := &browserMCPServer{store: store, resolver: resolver}
	server.mountBrowser(worker)
	return server
}

func browserMCPResultStore(t *testing.T, limit int64) *objects.Store {
	t.Helper()
	return &objects.Store{Root: filepath.Join(t.TempDir(), "objects"), Limit: limit}
}

func browserMCPResultJPEG(t *testing.T) []byte {
	t.Helper()
	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, image.NewRGBA(image.Rect(0, 0, 4, 4)), nil); err != nil {
		t.Fatal(err)
	}
	return encoded.Bytes()
}

// browserMCPProducerShot stores data and returns the result the browser family's screenshot returns for it:
// a URI-backed image block with nil Data and the family's untrusted-content note, between text and the JSON metadata.
func browserMCPProducerShot(t *testing.T, store *objects.Store, data []byte) (tools.ToolResult, objects.Ref) {
	t.Helper()
	ref, err := store.Put(context.Background(), data, browserMCPScreenshotMIME)
	if err != nil {
		t.Fatalf("put fixture object: %v", err)
	}
	shot := tools.ImageResult(data, browserMCPScreenshotMIME)
	shot.Blocks[0].URI, shot.Blocks[0].Filename, shot.Blocks[0].Data = store.URI(ref), "call.jpg", nil
	shot.Blocks[0].Text = "untrusted page image"
	meta, err := tools.JSONResult(map[string]any{"action": "screenshot", "uri": store.URI(ref)})
	if err != nil {
		t.Fatal(err)
	}
	result := meta
	result.Blocks = append([]tools.Block{{Type: tools.BlockTypeText, Text: "captured"}, shot.Blocks[0]}, meta.Blocks...)
	return result, ref
}

// browserMCPResolverOf is the method the server finds on resolver; nil means the build has none.
func browserMCPResolverOf(resolver any) browserMCPScreenshotResolver {
	found, _ := resolver.(browserMCPScreenshotResolver)
	return found
}
