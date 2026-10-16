// Package mcp implements mom's MCP (Model Context Protocol) server
// (mom-5w5.1, MOM_IMPLEMENTATION_PLAN_v2.md §25 "MCP Server", §3.3 "MCP is
// for deeper interaction"). Where hooks handle mandatory, automatic
// behavior, MCP exposes a small, deliberate set of tools an agent can call
// explicitly: deeper search, loading a full memory, recording a decision,
// inspecting history, superseding a memory, and recording a handoff.
//
// # Transport
//
// The real MCP spec's stdio transport frames messages as newline-delimited
// JSON-RPC 2.0 objects on stdin/stdout (each message is a single line, no
// embedded newlines) — as opposed to the HTTP/SSE transport variant, which
// this package does not implement. That is the framing used here: Server
// reads one JSON-RPC request per line from stdin and writes one JSON-RPC
// response per line to stdout. This is deliberately hand-rolled rather than
// pulled in via an external MCP SDK: at the time of writing there is no Go
// MCP SDK already vendored in this module (see go.mod), the wire subset
// actually needed here — "initialize", "tools/list", "tools/call" — is
// small, and this module otherwise favors minimal dependencies. If a
// well-maintained official Go MCP SDK becomes a hard dependency of a later
// task, this file is the seam to replace.
//
// This file defines only the generic JSON-RPC 2.0 envelope; MCP-specific
// method payloads (initialize/tools-list/tools-call shapes) live in
// server.go, and the tool registry/schemas live in tools.go.
package mcp

import "encoding/json"

// jsonRPCVersion is the fixed "jsonrpc" field value for JSON-RPC 2.0.
const jsonRPCVersion = "2.0"

// Standard JSON-RPC 2.0 error codes (https://www.jsonrpc.org/specification
// §5.1). This server only ever produces codeParseError (malformed JSON),
// codeMethodNotFound (unknown method), and codeInvalidParams (a
// tools/call whose params don't decode); it has no case that would need
// codeInvalidRequest or codeInternalError today, but they are defined for
// completeness and left available to future callers in this package.
const (
	codeParseError     = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
	codeInternalError  = -32603
)

// rpcRequest is the wire shape of one incoming JSON-RPC 2.0 request or
// notification. ID is kept as raw JSON (rather than decoded into a Go
// type) so it can be echoed back byte-for-byte in the response regardless
// of whether the caller used a string or a number id, and so its absence
// (a notification, e.g. MCP's "notifications/initialized") can be
// distinguished from a present-but-null id.
type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// isNotification reports whether req carries no id at all, per JSON-RPC
// 2.0: a request without an "id" member is a notification and must not
// receive a response, even an error response.
func (r rpcRequest) isNotification() bool {
	return len(r.ID) == 0
}

// rpcError is the JSON-RPC 2.0 "error" member of a response.
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// rpcResponse is the wire shape of one outgoing JSON-RPC 2.0 response.
// Exactly one of Result/Error is set, matching the spec's requirement that
// a response carry one or the other, never both, never neither.
type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// nullID is the id used for a response to a request whose own id could not
// be determined (e.g. the incoming line was not valid JSON at all), per
// JSON-RPC 2.0 §5: "If it was not possible to detect the id... it MUST be
// Null."
var nullID = json.RawMessage("null")

func newResultResponse(id json.RawMessage, result any) rpcResponse {
	return rpcResponse{JSONRPC: jsonRPCVersion, ID: id, Result: result}
}

func newErrorResponse(id json.RawMessage, code int, message string) rpcResponse {
	return rpcResponse{JSONRPC: jsonRPCVersion, ID: id, Error: &rpcError{Code: code, Message: message}}
}
