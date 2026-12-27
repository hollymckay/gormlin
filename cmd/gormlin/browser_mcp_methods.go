package main

// browser_mcp_methods.go covers protocol methods.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	browsertools "github.com/jeffpierce/gormlin/internal/tools/browser"
)

func (s *browserMCPServer) listedTools() []browserMCPTool {
	def := browsertools.OnePageDefinition(s.takeover != nil, s.bound)
	list := []browserMCPTool{{Name: def.Name, Description: def.Description, InputSchema: def.InputSchema}}
	if s.image != nil && s.image.wiring != nil {
		list = append(list, browserMCPImageTool())
	}
	return list
}

func (s *browserMCPServer) toolHint() string {
	list := s.listedTools()
	if len(list) == 1 {
		return fmt.Sprintf("the tool is %q", list[0].Name)
	}
	return fmt.Sprintf("the tools are %q and %q", list[0].Name, list[1].Name)
}

// handle returns nil for notifications, blank lines and calls that will answer through flush.
func (s *browserMCPServer) handle(ctx context.Context, stop <-chan struct{}, line []byte, call *browserMCPCallSlot) *browserMCPResponse {
	fail := func(id json.RawMessage, code int, message string) *browserMCPResponse {
		return &browserMCPResponse{JSONRPC: "2.0", ID: id, Error: &browserMCPError{Code: code, Message: message}}
	}
	null := json.RawMessage("null")
	if len(bytes.TrimSpace(line)) == 0 {
		return nil
	}
	if !json.Valid(line) {
		return fail(null, rpcParseError, "parse error: the line is not JSON")
	}
	var request browserMCPRequest
	err := json.Unmarshal(line, &request)
	if err != nil || request.JSONRPC != "2.0" || request.Method == nil {
		return fail(null, rpcInvalidRequest, "invalid request: one JSON-RPC 2.0 object with a method per line")
	}
	if len(request.ID) == 0 {
		return nil
	}
	if first := request.ID[0]; first != '"' && first != '-' && (first < '0' || first > '9') {
		return fail(null, rpcInvalidRequest, "invalid request: id must be a string or a number")
	}
	ok := func(result any) *browserMCPResponse {
		return &browserMCPResponse{JSONRPC: "2.0", ID: request.ID, Result: result}
	}
	switch *request.Method {
	case "initialize":
		// protocolVersion stays raw because a Go string decodes JSON null as "", which would read as an absent field.
		var params struct {
			ProtocolVersion json.RawMessage `json:"protocolVersion"`
			Capabilities    json.RawMessage `json:"capabilities"`
		}
		var asked string
		if trimmed := bytes.TrimSpace(request.Params); len(trimmed) == 0 || trimmed[0] != '{' || json.Unmarshal(trimmed, &params) != nil ||
			(len(params.ProtocolVersion) != 0 && (params.ProtocolVersion[0] != '"' || json.Unmarshal(params.ProtocolVersion, &asked) != nil)) {
			return fail(request.ID, rpcInvalidParams, "invalid params: initialize needs params as an object, with protocolVersion as a string when given")
		}
		protocol := browserMCPProtocols[0]
		for _, known := range browserMCPProtocols {
			if asked == known {
				protocol = known
			}
		}
		if conn := browserMCPConnFrom(ctx); conn != nil {
			conn.urlElicitation.Store(protocol == browserMCPURLElicitationProtocol && browserMCPAdvertisesURL(params.Capabilities))
		}
		return ok(map[string]any{"protocolVersion": protocol, "capabilities": map[string]any{"tools": map[string]any{}},
			"serverInfo": map[string]any{"name": browserMCPServerName, "version": version}})
	case "tools/list":
		return ok(map[string]any{"tools": s.listedTools()})
	case "tools/call":
		var params struct {
			Name      *string         `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(request.Params, &params); err != nil || params.Name == nil {
			return fail(request.ID, rpcInvalidParams, "invalid params: tools/call needs a name; "+s.toolHint())
		}
		switch *params.Name {
		case browsertools.FamilyName, browserMCPImageToolName:
			s.browserCall(ctx, stop, request.ID, params.Arguments, call, *params.Name == browserMCPImageToolName)
			return nil
		}
		return fail(request.ID, rpcInvalidParams, fmt.Sprintf("invalid params: unknown tool %q; %s", *params.Name, s.toolHint()))
	}
	return fail(request.ID, rpcMethodNotFound, fmt.Sprintf("method not found: %q", *request.Method))
}

// Parked takeover calls and their URL elicitation. This section is the park
// lifetime and the elicitation correlation; ordinary dispatch above only
// starts a browser call and writes what this section queues.
