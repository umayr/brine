//go:build linux || darwin

package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agents"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/pkl"
)

// The server is off until an owner turned it on, and whenever its settings are
// missing, damaged or not private to Brine.
func TestMCPIsOffUnlessItsSettingsSayOn(t *testing.T) {
	rig := newProposeRig(t)
	token := rig.agent("bot", auth.Proposal{Stacks: rig.bound("app")})
	file := filepath.Join(rig.dir, agents.SettingsFile)
	expect := func(what string, on bool) {
		t.Helper()
		rig.unlimited()
		for _, method := range []string{"POST", "GET", "DELETE"} {
			w := rig.do(token, method, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"initialize"}`)
			want := 404
			if on {
				want = map[string]int{"POST": 200}[method]
				if want == 0 {
					want = 405
				}
			}
			if w.Code != want {
				t.Errorf("%s: %s is %d, want %d", what, method, w.Code, want)
			}
		}
	}
	expect("no settings", false)
	rig.mcpOn("guide")
	expect("on", true)
	good, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(file); info.Mode().Perm() != 0o600 {
		t.Error(info.Mode())
	}
	for what, text := range map[string]string{
		"empty": "", "not JSON": "on", "another version": `{"version":2,"on":true,"tools":[]}`, "an unknown field": `{"version":1,"on":true,"tools":[],"all":true}`,
		"an unknown tool": `{"version":1,"on":true,"tools":["deploy"]}`, "a tool twice": `{"version":1,"on":true,"tools":["guide","guide"]}`, "more after it": string(good) + "{}", "switched off": `{"version":1,"on":false,"tools":["guide"]}`,
	} {
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		expect(what, false)
	}
	if err := os.WriteFile(file, good, 0o600); err != nil {
		t.Fatal(err)
	}
	expect("restored", true)
	for _, mode := range []os.FileMode{0o622, 0o000} {
		if os.Getuid() == 0 && mode == 0 {
			continue
		}
		if err := os.Chmod(file, mode); err != nil {
			t.Fatal(err)
		}
		expect(fmt.Sprintf("mode %o", mode), false)
	}
	if err := os.Rename(file, file+".aside"); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file+".aside", 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file+".aside", file); err != nil {
		t.Fatal(err)
	}
	expect("a link", false)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	expect("removed", false)
}

func (rig *proposeRig) tools(token string) (names []string) {
	rig.t.Helper()
	var out struct {
		Result struct {
			ResultType, CacheScope string
			TTL                    *int `json:"ttlMs"`
			Tools                  []struct {
				Name, Description string
				InputSchema       struct {
					Type                 string
					AdditionalProperties *bool
				}
			}
		}
	}
	w := rig.rpc(token, "tools/list", nil, nil)
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Result.ResultType != "complete" || out.Result.CacheScope != "private" || out.Result.TTL == nil {
		rig.t.Fatal(w.Code, w.Body, err)
	}
	for _, tool := range out.Result.Tools {
		if tool.Description == "" || tool.InputSchema.Type != "object" || tool.InputSchema.AdditionalProperties == nil || *tool.InputSchema.AdditionalProperties {
			rig.t.Errorf("%+v", tool)
		}
		names = append(names, tool.Name)
	}
	return names
}

// The guide is the same for every Brine, so its answer says what this one uses.
func TestTheGuideNamesThisBrinesSchema(t *testing.T) {
	rig := newProposeRig(t)
	token := rig.agent("bot", auth.Proposal{New: true})
	rig.mcpOn("guide")
	if text, failed := rig.tool(token, "guide", nil); failed || !strings.Contains(text, pkl.SchemaURI) || !strings.Contains(text, "Do not deploy") {
		t.Fatal(text)
	}
}

// A tool that is off is not listed and cannot be called.
func TestAToolThatIsOffIsNotThere(t *testing.T) {
	rig := newProposeRig(t)
	token := rig.agent("bot", auth.Proposal{Stacks: rig.bound("app"), Logs: true})
	args := map[string]any{
		"guide": map[string]any{}, "list_stacks": map[string]any{}, "read_stack": map[string]any{"stack": "app"},
		"read_logs":   map[string]any{"stack": "app", "container": "app-web"},
		"check_draft": draftOf("app", map[string]string{"compose.pkl": proposeRecipe(`"x"`)}),
		"save_draft":  draftOf("app", map[string]string{"compose.pkl": proposeRecipe(`"x"`)}),
		"plan_draft":  map[string]any{"draft": ""},
	}
	if len(args) != len(allTools()) {
		t.Fatal("a tool is not covered here")
	}
	for _, off := range allTools() {
		rig.unlimited()
		on := slices.DeleteFunc(allTools(), func(name string) bool { return name == off })
		rig.mcpOn(on...)
		if got := rig.tools(token); !slices.Equal(got, on) {
			t.Errorf("without %s: %v", off, got)
		}
		unknown, _ := rig.tool(token, "deploy", nil)
		if text, failed := rig.tool(token, off, args[off]); !failed || text != unknown {
			t.Errorf("%s is off and answers %q", off, text)
		}
		// Switched on, it answers.
		rig.mcpOn(off)
		if args[off].(map[string]any)["draft"] == "" {
			args[off].(map[string]any)["draft"] = rig.ok(token, "POST", "/api/agent/drafts", args["save_draft"])["id"]
		}
		if text, failed := rig.tool(token, off, args[off]); failed || text == "" {
			t.Errorf("%s is on and answers %q", off, text)
		}
	}
	// Nothing there does more than its name says.
	for _, tool := range agents.Tools() {
		for _, word := range []string{"deploy", "apply", "start", "stop", "remove", "restart", "exec", "secret"} {
			if strings.Contains(tool.Name, word) {
				t.Errorf("a tool named %s", tool.Name)
			}
		}
	}
}

// Only a token that proposes gets in; everyone else is refused, on or off.
func TestMCPTakesNoOtherCredential(t *testing.T) {
	rig := newProposeRig(t)
	rig.mcpOn(allTools()...)
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize"}`
	for who, token := range map[string]string{
		"the owner's API token": rig.ownerToken, "an owner's token": rig.token(t, "o", auth.RoleOwner), "a deployer's token": rig.token(t, "d", auth.RoleDeployer),
		"a viewer's token": rig.token(t, "v", auth.RoleViewer), "the metrics key": rig.metricsKey,
	} {
		if w := rig.do(token, "POST", "/mcp", body); w.Code != 403 {
			t.Errorf("%s: %d %s", who, w.Code, w.Body)
		}
	}
	for _, token := range []string{"", "nothing"} {
		if w := rig.do(token, "POST", "/mcp", body); w.Code != 401 {
			t.Errorf("a stranger: %d", w.Code)
		}
	}
	r := rig.as(rig.owner, true, "POST", "/mcp")
	w := httptest.NewRecorder()
	rig.s.router.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Errorf("a session: %d", w.Code)
	}
}

func TestMCPProtocol(t *testing.T) {
	rig := newProposeRig(t)
	rig.mcpOn(allTools()...)
	token := rig.agent("bot", auth.Proposal{Stacks: rig.bound("app")})
	header := func(name string, values ...string) func(*http.Request) {
		return func(r *http.Request) {
			r.Header.Del(name)
			for _, v := range values {
				r.Header.Add(name, v)
			}
		}
	}
	guide := map[string]any{"name": "guide"}
	with := func(meta map[string]any) map[string]any { return map[string]any{"_meta": meta} }
	const version, capabilities = "io.modelcontextprotocol/protocolVersion", "io.modelcontextprotocol/clientCapabilities"
	for what, c := range map[string]struct {
		method string
		params map[string]any
		change func(*http.Request)
		status int
		code   int
	}{
		"discover":                 {"server/discover", nil, nil, 200, 0},
		"call":                     {"tools/call", guide, nil, 200, 0},
		"encoded name":             {"tools/call", guide, header("Mcp-Name", "=?base64?Z3VpZGU=?="), 200, 0},
		"no version header":        {"tools/list", nil, header("MCP-Protocol-Version"), 400, -32020},
		"two version headers":      {"tools/list", nil, header("MCP-Protocol-Version", mcpNow, mcpNow), 400, -32020},
		"another version header":   {"tools/list", nil, header("MCP-Protocol-Version", "2025-11-25"), 400, -32020},
		"no method header":         {"tools/list", nil, header("Mcp-Method"), 400, -32020},
		"another method header":    {"tools/list", nil, header("Mcp-Method", "tools/call"), 400, -32020},
		"no name header":           {"tools/call", guide, header("Mcp-Name"), 400, -32020},
		"another name header":      {"tools/call", guide, header("Mcp-Name", "read_logs"), 400, -32020},
		"no version in the body":   {"tools/list", with(map[string]any{capabilities: map[string]any{}}), nil, 400, -32602},
		"no capabilities":          {"tools/list", with(map[string]any{version: mcpNow}), nil, 400, -32602},
		"a version it lacks":       {"tools/list", with(map[string]any{version: "2099-01-01", capabilities: map[string]any{}}), header("MCP-Protocol-Version", "2099-01-01"), 400, -32022},
		"a method it lacks":        {"resources/list", nil, nil, 404, -32601},
		"subscriptions":            {"subscriptions/listen", nil, nil, 404, -32601},
		"initialize, now gone":     {"initialize", nil, nil, 404, -32601},
		"not JSON":                 {"tools/list", nil, header("Content-Type", "text/plain"), 415, -32600},
		"a web page":               {"tools/list", nil, header("Origin", "https://evil.example"), 403, -32600},
		"a page of a rebound name": {"tools/list", nil, func(r *http.Request) { r.Host = "evil.example"; r.Header.Set("Origin", "http://evil.example") }, 403, -32600},
		"a page without an origin": {"tools/list", nil, header("Origin", "null"), 403, -32600},
		"two origins":              {"tools/list", nil, header("Origin", "http://localhost", "http://localhost"), 403, -32600},
		"localhost":                {"tools/list", nil, func(r *http.Request) { r.Host = "localhost:8080"; r.Header.Set("Origin", "http://localhost:8080") }, 200, 0},
	} {
		rig.unlimited()
		w := rig.rpc(token, c.method, c.params, c.change)
		var out struct {
			JSONRPC string
			Error   struct{ Code int }
		}
		if json.Unmarshal(w.Body.Bytes(), &out) != nil || w.Code != c.status || out.Error.Code != c.code || out.JSONRPC != "2.0" {
			t.Errorf("%s: %d %s", what, w.Code, w.Body)
		}
	}

	rig.unlimited()
	w := rig.rpc(token, "server/discover", nil, nil)
	for _, want := range []string{`"supportedVersions":["2026-07-28","2025-11-25","2025-06-18"]`, `"ttlMs":0`, `"cacheScope":"private"`, `"resultType":"complete"`, `"name":"brine"`} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("discover lacks %s: %s", want, w.Body)
		}
	}
	if w.Header().Get("Content-Type") != "application/json" || w.Header().Get("Mcp-Session-Id") != "" {
		t.Error(w.Header())
	}

	// Clients that still start with initialize.
	old := func(version, body string) *httptest.ResponseRecorder {
		r := fixtureRequest("POST", "/mcp", body)
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		if version != "" {
			r.Header.Set("MCP-Protocol-Version", version)
		}
		w := httptest.NewRecorder()
		rig.s.router.ServeHTTP(w, r)
		return w
	}
	for _, c := range []struct {
		version, body string
		status        int
		want          string
	}{
		{"", `{"jsonrpc":"2.0","id":"a","method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"x","version":"1"}}}`, 200, `"protocolVersion":"2025-06-18"`},
		{"", `{"jsonrpc":"2.0","id":"a","method":"initialize","params":{"protocolVersion":"2024-11-05"}}`, 200, `"protocolVersion":"2025-11-25"`},
		{"2025-11-25", `{"jsonrpc":"2.0","method":"notifications/initialized"}`, 202, ""},
		{"2025-11-25", `{"jsonrpc":"2.0","id":2,"method":"ping"}`, 200, `"result":{}`},
		{"2025-11-25", `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, 200, `"name":"guide"`},
		{"2025-06-18", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_stacks"}}`, 200, `app`},
		{"2025-11-25", `{"jsonrpc":"2.0","id":2,"method":"server/discover"}`, 200, `-32601`},
		{"2025-03-26", `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, 400, `-32022`},
		{"", `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, 400, `-32020`},
		{"2025-11-25", `[{"jsonrpc":"2.0","id":2,"method":"tools/list"}]`, 400, `-32600`},
		{"2025-11-25", `{"jsonrpc":"2.0","id":null,"method":"tools/list"}`, 400, `-32600`},
		{"2025-11-25", `{"jsonrpc":"2.0","id":1.5,"method":"tools/list"}`, 400, `-32600`},
		{"2025-11-25", `{"jsonrpc":"2.0","id":2,"result":{}}`, 400, `-32600`},
		{"2025-11-25", `{`, 400, `-32700`},
	} {
		rig.unlimited()
		if w := old(c.version, c.body); w.Code != c.status || !strings.Contains(w.Body.String(), c.want) {
			t.Errorf("%s: %d %s", c.body, w.Code, w.Body)
		}
	}
}
