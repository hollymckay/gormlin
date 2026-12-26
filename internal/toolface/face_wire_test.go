package toolface

import ()

// The wire shapes a client decodes, declared for the tests only: the face's
// encoding belongs to the MCP SDK, and these read what it wrote.

// InitializeResult is the initialize result.
type InitializeResult struct {
	ProtocolVersion string `json:"protocolVersion"`
	Capabilities    struct {
		Tools *struct {
			ListChanged bool `json:"listChanged"`
		} `json:"tools"`
	} `json:"capabilities"`
	ServerInfo struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	} `json:"serverInfo"`
	Instructions string `json:"instructions"`
}
