package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"mom/internal/version"
)

// protocolVersion is the MCP protocol revision this server speaks in its
// "initialize" response. MCP negotiates a protocol version per session;
// this server does not attempt to negotiate down to an older version a
// client might request in its own "initialize" params — it always answers
// with this fixed version, which is sufficient for the three methods
// implemented here (initialize/tools-list/tools-call have been stable
// across MCP revisions).
const protocolVersion = "2024-11-05"

// serverName/serverVersion identify this server in its "initialize"
// response's serverInfo.
const serverName = "mom"

// defaultDaemonTimeout bounds how long a tool call waits on the daemon
// over its Unix socket before treating it as unreachable (matches the
// timeout scale internal/daemon's own tests use for a live local socket
// call: a couple of seconds is generous for a same-host round trip while
// still keeping a single tools/call from hanging indefinitely).
const defaultDaemonTimeout = 2 * time.Second

// maxLineSize bounds one JSON-RPC message read from stdin. MCP messages
// are typically small (tool args, short results); this generously covers
// e.g. a large mom_remember body without letting a hostile/broken client
// exhaust memory with an unbounded line.
const maxLineSize = 10 * 1024 * 1024

// Server is a minimal stdio JSON-RPC 2.0 server implementing the subset of
// MCP needed to handshake and expose mom's six MVP tools (see tools.go).
// It talks to the mom daemon over its Unix socket via internal/daemon's
// fail-open client rather than opening its own database connection: unlike
// a hook invocation, the MCP server is long-lived, but per this task's
// framing it should still go through the daemon so a daemon-unreachable
// tool call fails as a clean structured MCP tool error instead of the MCP
// process racing the daemon for the SQLite file.
type Server struct {
	in  io.Reader
	out io.Writer

	socketPath    string
	daemonTimeout time.Duration
	ensureDaemon  func()

	tools     map[string]registeredTool
	toolOrder []string
}

// NewServer builds a Server that reads JSON-RPC requests from in and
// writes JSON-RPC responses to out, dispatching daemon-backed tool calls
// against the Unix socket at socketPath.
func NewServer(in io.Reader, out io.Writer, socketPath string) *Server {
	s := &Server{
		in:            in,
		out:           out,
		socketPath:    socketPath,
		daemonTimeout: defaultDaemonTimeout,
		tools:         make(map[string]registeredTool),
	}
	s.registerTools()
	return s
}

// Run reads newline-delimited JSON-RPC requests from the server's input
// until EOF or ctx is canceled, dispatching each one and writing back a
// response (except for notifications, which get none). A malformed line
// (invalid JSON, or JSON that isn't a valid JSON-RPC request) is answered
// with a JSON-RPC error and does not stop the loop — the whole point of
// this server sitting between a harness and mom is that neither a bad
// client message nor an unreachable daemon should ever take the process
// down. Run returns nil on a clean EOF, or a non-nil error if the
// underlying reader itself fails.
func (s *Server) Run(ctx context.Context) error {
	scanner := bufio.NewScanner(s.in)
	scanner.Buffer(make([]byte, 0, 64*1024), maxLineSize)

	for scanner.Scan() {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}

		// Copy the line: scanner.Bytes() is only valid until the next
		// Scan() call, and handleLine's error path may retain it.
		s.handleLine(ctx, append([]byte(nil), line...))
	}
	return scanner.Err()
}

// handleLine decodes and dispatches one JSON-RPC message, writing a
// response unless the message is a notification (no "id").
func (s *Server) handleLine(ctx context.Context, line []byte) {
	var req rpcRequest
	if err := json.Unmarshal(line, &req); err != nil {
		s.writeResponse(newErrorResponse(nullID, codeParseError, fmt.Sprintf("parse error: %v", err)))
		return
	}

	var result any
	var callErr *rpcError

	switch req.Method {
	case "initialize":
		result = s.handleInitialize()
	case "notifications/initialized":
		// Client acknowledging the handshake is complete; nothing to do.
		return
	case "tools/list":
		result = s.handleToolsList()
	case "tools/call":
		result, callErr = s.handleToolsCall(ctx, req.Params)
	default:
		callErr = &rpcError{Code: codeMethodNotFound, Message: fmt.Sprintf("method not found: %s", req.Method)}
	}

	if req.isNotification() {
		return
	}
	if callErr != nil {
		s.writeResponse(rpcResponse{JSONRPC: jsonRPCVersion, ID: req.ID, Error: callErr})
		return
	}
	s.writeResponse(newResultResponse(req.ID, result))
}

// initializeResult is the "result" payload of an "initialize" response.
type initializeResult struct {
	ProtocolVersion string         `json:"protocolVersion"`
	Capabilities    map[string]any `json:"capabilities"`
	ServerInfo      serverInfo     `json:"serverInfo"`
	Instructions    string         `json:"instructions,omitempty"`
}

type serverInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// serverInstructions is the MCP "instructions" string: server-level
// guidance on when a client should reach for these tools at all, which no
// individual tool description can express because none of them is read
// until the client has already decided to look.
//
// Client support for this field varies, and it is worth being explicit
// about the limit: Claude Code reads instructions but does not inject them
// into the model's context, so on that client this text buys nothing and
// the working equivalent is mom's SessionStart hook plus the project's own
// CLAUDE.md/AGENTS.md. Other MCP clients do surface it. It is a few lines
// either way.
const serverInstructions = `Mom is this project's long-term memory across sessions and agents.

Search before you build: call mom_search before planning non-trivial work or
changing code whose history you do not know. A decision already made and
recorded is cheaper to reuse than to rediscover, and much cheaper than to
contradict by accident. mom_handoff is the equivalent when picking up work a
previous session left unfinished.

Record as you go: call mom_remember once something is settled — a decision and
its reasoning, a constraint, a convention, an approach deliberately rejected.
Record only what a later reader could not reconstruct from the repository
itself. When new knowledge replaces something already recorded, use
mom_supersede rather than recording a second memory that disagrees with the
first.`

// handleInitialize answers the MCP handshake. Capabilities advertises only
// "tools" (with no sub-capabilities such as list-changed notifications,
// which this server does not send — its tool list is fixed for the
// process lifetime).
func (s *Server) handleInitialize() initializeResult {
	return initializeResult{
		ProtocolVersion: protocolVersion,
		Capabilities:    map[string]any{"tools": map[string]any{}},
		ServerInfo:      serverInfo{Name: serverName, Version: version.String()},
		Instructions:    serverInstructions,
	}
}

// toolsListResult is the "result" payload of a "tools/list" response.
type toolsListResult struct {
	Tools []toolDef `json:"tools"`
}

func (s *Server) handleToolsList() toolsListResult {
	return toolsListResult{Tools: s.toolDefs()}
}

// toolCallParams is the "params" payload of a "tools/call" request.
type toolCallParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// handleToolsCall dispatches a tools/call request to the named tool's
// handler. A JSON-RPC-level error (*rpcError) is returned only for a
// malformed call itself — bad params JSON, or a tool name that isn't one
// of the six registered tools; the tool's own handler-level failures (e.g.
// daemon unreachable) come back inside the successful ToolCallResult with
// IsError set, per MCP's tool-error convention (see ToolCallResult's doc
// comment in tools.go).
func (s *Server) handleToolsCall(ctx context.Context, params json.RawMessage) (ToolCallResult, *rpcError) {
	var p toolCallParams
	if err := json.Unmarshal(params, &p); err != nil {
		return ToolCallResult{}, &rpcError{Code: codeInvalidParams, Message: fmt.Sprintf("invalid tools/call params: %v", err)}
	}

	tool, ok := s.tools[p.Name]
	if !ok {
		return ToolCallResult{}, &rpcError{Code: codeInvalidParams, Message: fmt.Sprintf("unknown tool: %q", p.Name)}
	}

	if s.ensureDaemon != nil {
		s.ensureDaemon()
	}
	return tool.handler(ctx, s, p.Arguments), nil
}

// writeResponse encodes resp as JSON and writes it followed by a newline,
// matching the newline-delimited framing Run's scanner reads on the way
// in. A write failure has nowhere useful to be reported to (stdout is
// gone, so there is no channel left back to the client) and is
// deliberately ignored rather than panicking the server loop.
func (s *Server) writeResponse(resp rpcResponse) {
	data, err := json.Marshal(resp)
	if err != nil {
		data, _ = json.Marshal(newErrorResponse(resp.ID, codeInternalError, "failed to encode response"))
	}
	data = append(data, '\n')
	_, _ = s.out.Write(data)
}
