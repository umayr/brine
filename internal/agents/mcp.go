package agents

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
)

// The MCP server: the Streamable HTTP transport of the Model Context Protocol,
// without sessions and with one JSON answer to each POST. It has tools and
// nothing else. Clients of the current revision say their version in every
// request; those of the two before it start with "initialize", which needs no
// session either, since nothing is kept between requests.
// https://modelcontextprotocol.io/specification/2026-07-28/basic/transports/streamable-http
const mcpVersion = "2026-07-28"

// mcpInitialized are the revisions that start with "initialize", newest first.
var mcpInitialized = []string{"2025-11-25", "2025-06-18"}

const (
	metaVersion      = "io.modelcontextprotocol/protocolVersion"
	metaCapabilities = "io.modelcontextprotocol/clientCapabilities"
	metaServer       = "io.modelcontextprotocol/serverInfo"

	rpcParse          = -32700
	rpcInvalidRequest = -32600
	rpcNoMethod       = -32601
	rpcInvalidParams  = -32602
	rpcInternal       = -32603
	rpcHeaderMismatch = -32020
	rpcVersion        = -32022
)

const mcpInstructions = "Read the guide first. You can read the stacks your token is for and leave drafts of changes. You cannot deploy, start, stop, remove or run anything: a person reviews each draft in Brine and deploys it."

type rpcRequest struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcParams struct {
	Name            string                     `json:"name"`
	Arguments       json.RawMessage            `json:"arguments"`
	ProtocolVersion string                     `json:"protocolVersion"` // of initialize
	Meta            map[string]json.RawMessage `json:"_meta"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

// mcp serves the endpoint.
func (s *Server) mcp(w http.ResponseWriter, r *http.Request) {
	audit.NoteObject(r.Context(), "mcp")
	p, ok := auth.ProposerOf(r.Context())
	on, err := s.Settings.Load()
	if !ok || err != nil || !on.On {
		http.NotFound(w, r)
		return
	}
	if !s.allowedOrigin(r) {
		writeRPC(w, http.StatusForbidden, nil, nil, &rpcError{Code: rpcInvalidRequest, Message: "web pages may not use this server"})
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "this server answers only POST", http.StatusMethodNotAllowed)
		return
	}
	if err := s.limits.call(p.TokenID); err != nil {
		w.Header().Set("Retry-After", "5")
		writeRPC(w, http.StatusTooManyRequests, nil, nil, &rpcError{Code: rpcInvalidRequest, Message: err.Error()})
		return
	}
	if kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || kind != "application/json" {
		writeRPC(w, http.StatusUnsupportedMediaType, nil, nil, &rpcError{Code: rpcInvalidRequest, Message: "send application/json"})
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		writeRPC(w, http.StatusRequestEntityTooLarge, nil, nil, &rpcError{Code: rpcInvalidRequest, Message: errBody.Why})
		return
	}
	var req rpcRequest
	if !json.Valid(body) {
		writeRPC(w, http.StatusBadRequest, nil, nil, &rpcError{Code: rpcParse, Message: "the body is not JSON"})
		return
	}
	if json.Unmarshal(body, &req) != nil || req.Version != "2.0" || req.Method == "" || !validID(req.ID) {
		writeRPC(w, http.StatusBadRequest, nil, nil, &rpcError{Code: rpcInvalidRequest, Message: "the body is not one JSON-RPC request"})
		return
	}
	if req.ID == nil {
		// A notification. None of them asks for anything here.
		audit.Quiet(r.Context())
		w.WriteHeader(http.StatusAccepted)
		return
	}
	var params rpcParams
	if len(req.Params) > 0 && json.Unmarshal(req.Params, &params) != nil {
		writeRPC(w, http.StatusBadRequest, req.ID, nil, &rpcError{Code: rpcInvalidParams, Message: "the params are not valid"})
		return
	}
	current, wrong := protocol(r.Header, req.Method, params)
	if wrong != nil {
		writeRPC(w, http.StatusBadRequest, req.ID, nil, wrong)
		return
	}
	s.answer(w, r, p, on, req, params, current)
}

// answer serves a request whose version is known. current is whether it is of
// the current revision, not of one that starts with "initialize".
func (s *Server) answer(w http.ResponseWriter, r *http.Request, p auth.Proposer, on Settings, req rpcRequest, params rpcParams, current bool) {
	server := map[string]string{"name": "brine", "version": s.Version()}
	result := func(out map[string]any) {
		if current {
			out["resultType"] = "complete"
			out["_meta"] = map[string]any{metaServer: server}
		}
		writeRPC(w, http.StatusOK, req.ID, out, nil)
	}
	// Tools are switched on and off, so nothing of this is worth keeping.
	uncached := func(out map[string]any) map[string]any {
		if current {
			out["ttlMs"], out["cacheScope"] = 0, "private"
		}
		return out
	}
	capabilities := map[string]any{"tools": map[string]any{}}
	switch {
	case req.Method == "server/discover" && current:
		audit.Quiet(r.Context())
		result(uncached(map[string]any{"supportedVersions": append([]string{mcpVersion}, mcpInitialized...), "capabilities": capabilities, "instructions": mcpInstructions}))
	case req.Method == "initialize" && !current:
		audit.Quiet(r.Context())
		version := mcpInitialized[0]
		if slices.Contains(mcpInitialized, params.ProtocolVersion) {
			version = params.ProtocolVersion
		}
		result(map[string]any{"protocolVersion": version, "capabilities": capabilities, "serverInfo": server, "instructions": mcpInstructions})
	case req.Method == "ping" && !current:
		audit.Quiet(r.Context())
		result(map[string]any{})
	case req.Method == "tools/list":
		audit.Quiet(r.Context())
		list := []map[string]any{}
		for _, t := range available(on, p) {
			list = append(list, map[string]any{"name": t.Name, "title": t.Title, "description": t.description, "inputSchema": json.RawMessage(t.schema),
				"annotations": map[string]bool{"readOnlyHint": !t.writes, "destructiveHint": false, "openWorldHint": false}})
		}
		result(uncached(map[string]any{"tools": list}))
	case req.Method == "tools/call":
		if t := toolNamed(params.Name); t != nil {
			audit.NoteObject(r.Context(), t.Name)
			if !t.writes {
				audit.Repeats(r.Context())
			}
		} else {
			audit.NoteObject(r.Context(), "unknown tool")
		}
		i := slices.IndexFunc(available(on, p), func(t *Tool) bool { return t.Name == params.Name })
		if i < 0 {
			audit.Failed(w)
			writeRPC(w, http.StatusOK, req.ID, nil, &rpcError{Code: rpcInvalidParams, Message: "there is no such tool here; list the tools again"})
			return
		}
		out, err := available(on, p)[i].call(s.Service, r.Context(), p, params.Arguments, s.Address)
		text, failed := "", err != nil
		if failed {
			audit.Failed(w)
			text = problem(err).Why
		} else if text, err = asText(out); err != nil {
			writeRPC(w, http.StatusOK, req.ID, nil, &rpcError{Code: rpcInternal, Message: errUnavailable.Why})
			return
		}
		result(map[string]any{"content": []map[string]string{{"type": "text", "text": text}}, "isError": failed})
	default:
		status := http.StatusOK
		if current {
			status = http.StatusNotFound
		}
		audit.Failed(w)
		writeRPC(w, status, req.ID, nil, &rpcError{Code: rpcNoMethod, Message: "this server has no such method"})
	}
}

// protocol checks which revision a request is of. The current one says it in
// the body and again in headers, which must agree.
func protocol(h http.Header, method string, params rpcParams) (current bool, wrong *rpcError) {
	header, sent := one(h, "Mcp-Protocol-Version")
	mismatch := func(what string) *rpcError {
		return &rpcError{Code: rpcHeaderMismatch, Message: "Header mismatch: " + what}
	}
	unsupported := func(version string) *rpcError {
		return &rpcError{Code: rpcVersion, Message: "Unsupported protocol version", Data: map[string]any{"supported": append([]string{mcpVersion}, mcpInitialized...), "requested": version}}
	}
	inBody, isCurrent := params.Meta[metaVersion]
	if !isCurrent {
		switch {
		case method == "initialize" && (!sent || header != mcpVersion), slices.Contains(mcpInitialized, header):
			return false, nil
		case !sent:
			return false, mismatch("MCP-Protocol-Version is missing")
		case header == mcpVersion:
			return false, &rpcError{Code: rpcInvalidParams, Message: "_meta lacks " + metaVersion}
		}
		return false, unsupported(header)
	}
	var version string
	if json.Unmarshal(inBody, &version) != nil {
		return false, &rpcError{Code: rpcInvalidParams, Message: metaVersion + " is not a string"}
	}
	if !sent || header != version {
		return false, mismatch("MCP-Protocol-Version does not match the body")
	}
	if version != mcpVersion {
		return false, unsupported(version)
	}
	var capabilities map[string]json.RawMessage
	if json.Unmarshal(params.Meta[metaCapabilities], &capabilities) != nil || capabilities == nil {
		return false, &rpcError{Code: rpcInvalidParams, Message: "_meta lacks " + metaCapabilities}
	}
	if got, ok := one(h, "Mcp-Method"); !ok || got != method {
		return false, mismatch("Mcp-Method does not match the body")
	}
	if method == "tools/call" {
		if got, ok := one(h, "Mcp-Name"); !ok || plainHeader(got) != params.Name {
			return false, mismatch("Mcp-Name does not match the body")
		}
	}
	return true, nil
}

// one is a header that was sent exactly once.
func one(h http.Header, name string) (string, bool) {
	values := h.Values(name)
	if len(values) != 1 {
		return "", false
	}
	return values[0], true
}

// plainHeader undoes the encoding of a value that a header cannot hold as it is.
func plainHeader(value string) string {
	inner, ok := strings.CutPrefix(value, "=?base64?")
	if inner, closed := strings.CutSuffix(inner, "?="); ok && closed {
		if plain, err := base64.StdEncoding.DecodeString(inner); err == nil {
			return string(plain)
		}
	}
	return value
}

// validID accepts what a request may be named by, or nothing for a notification.
func validID(id json.RawMessage) bool {
	if id == nil {
		return true
	}
	if id[0] == '"' {
		return len(id) <= 256
	}
	_, err := strconv.ParseInt(string(id), 10, 64)
	return err == nil
}

// allowedOrigin refuses requests that a web page makes. No page of Brine's calls
// this server and a browser never has the token, so this only keeps out a page
// that reaches a Brine on its reader's own network. The request's own Host is no
// proof of anything there unless it is an address or localhost, which no name
// server can point elsewhere.
func (s *Server) allowedOrigin(r *http.Request) bool {
	origins := r.Header.Values("Origin")
	if len(origins) == 0 {
		return true
	}
	if len(origins) > 1 {
		return false
	}
	if s.Address != "" && strings.EqualFold(origins[0], s.Address) {
		return true
	}
	u, err := url.Parse(origins[0])
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !strings.EqualFold(u.Host, r.Host) {
		return false
	}
	return strings.EqualFold(u.Hostname(), "localhost") || net.ParseIP(u.Hostname()) != nil
}

// asText is a tool's answer as the text a model reads.
func asText(out any) (string, error) {
	if text, ok := out.(string); ok {
		return text, nil
	}
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	err := e.Encode(out)
	return strings.TrimSpace(b.String()), err
}

func writeRPC(w http.ResponseWriter, status int, id json.RawMessage, result any, wrong *rpcError) {
	out := map[string]any{"jsonrpc": "2.0"}
	if id != nil {
		out["id"] = id
	}
	if wrong != nil {
		out["error"] = wrong
	} else {
		out["result"] = result
	}
	writeJSON(w, status, out)
}
