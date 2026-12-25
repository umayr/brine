package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/httpx"
)

func consoleBox(name string) engine.ContainerInfo {
	c := running(name)
	c.ID = hosttest.ContainerID(name)
	return c
}

// socketBox is a container that may not have a console.
func socketBox() engine.ContainerInfo {
	c := consoleBox("socket")
	c.Mounts = []engine.MountAttachment{{Destination: "/var/run/docker.sock", Type: "bind"}}
	return c
}

// lockedBuffer is a log destination that the handler and the test both touch.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuffer) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

type hostConsoleRig struct {
	t      *testing.T
	server *httptest.Server
	origin string
	host   string
	engine *hosttest.Engine
	rig    *hostsRig
	client *http.Client
	csrf   string
}

func newHostConsoleRig(t *testing.T, access agentapi.Access, allow bool, features []agentapi.Feature, containers ...engine.ContainerInfo) *hostConsoleRig {
	t.Helper()
	rig := newHostsRig(t, true)
	h := rig.handler
	h.Agent = hosttest.Local(t, agent.NewLocalAgent(hosttest.NewEngine("local-engine", running("local-web")), nil), h.Stacks, t.TempDir())
	router := chi.NewRouter()
	router.Use(h.Auth.Middleware)
	router.Post("/login", h.Auth.HandleLogin)
	router.Get("/test/csrf", func(w http.ResponseWriter, r *http.Request) { w.Header().Set("X-Test-CSRF", h.Auth.CSRFFor(r)) })
	s := httptest.NewUnstartedServer(router)
	origin := "http://" + s.Listener.Addr().String()
	// Without the switch for Brine's own machine: a host needs only its own.
	h.console.local = newLocalConsole(Console{Local: false, Secure: false}, h.Agent.Engine())
	if h.console.local == nil {
		t.Fatal("consoles are off")
	}
	h.Timeouts = httpx.Timeouts{Default: 5 * time.Second}
	h.Mount(router)
	s.Start()
	t.Cleanup(s.Close)
	t.Cleanup(h.CloseLocalConsole)

	eng := hosttest.NewEngine("remote-engine", containers...)
	svc := service(engineID("eng-nas"), false)
	svc.Engine = eng
	svc.AllowConsole = allow
	svc.Description.Features = features
	if _, err := rig.lab.Pair("nas", access, svc); err != nil {
		t.Fatal(err)
	}
	var id string
	for _, host := range rig.lab.Manager().List() {
		id = host.ID
	}
	r := &hostConsoleRig{t: t, server: s, origin: origin, host: id, engine: eng, rig: rig}
	r.client, r.csrf = r.login()
	return r
}

func (r *hostConsoleRig) login() (*http.Client, string) {
	r.t.Helper()
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.PostForm(r.server.URL+"/login", url.Values{"user": {"admin"}, "password": {"synthetic-password"}})
	if err != nil {
		r.t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 303 {
		r.t.Fatalf("login status %d", resp.StatusCode)
	}
	resp, err = c.Get(r.server.URL + "/test/csrf")
	if err != nil {
		r.t.Fatal(err)
	}
	resp.Body.Close()
	return c, resp.Header.Get("X-Test-CSRF")
}

func (r *hostConsoleRig) path(id string) string {
	return "/web/hosts/" + r.host + "/containers/" + id + "/console"
}

func (r *hostConsoleRig) launch(c *http.Client, path, origin, csrf string) (int, string) {
	r.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, r.server.URL+path, nil)
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	resp, err := c.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct{ Ticket string }
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out.Ticket
}

func (r *hostConsoleRig) dial(ctx context.Context, c *http.Client, path, origin, ticket string) (*websocket.Conn, *http.Response, error) {
	return websocket.Dial(ctx, "ws"+strings.TrimPrefix(r.server.URL, "http")+path, &websocket.DialOptions{
		HTTPClient: c, HTTPHeader: http.Header{"Origin": {origin}}, Subprotocols: []string{consoleProtocol, "ticket." + ticket},
	})
}

var consoleOffered = []agentapi.Feature{agentapi.Feature_FEATURE_CONSOLE}

func TestHostConsoleRelaysAndIsAudited(t *testing.T) {
	var logs lockedBuffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	box := consoleBox("box")
	r := newHostConsoleRig(t, agentapi.Access_ACCESS_DEPLOY, true, consoleOffered, box)
	code, ticket := r.launch(r.client, r.path(box.ID), r.origin, r.csrf)
	if code != 200 || len(ticket) != 43 {
		t.Fatalf("launch %d %q", code, ticket)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ws, _, err := r.dial(ctx, r.client, r.path(box.ID), r.origin, ticket)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	if _, ready, err := ws.Read(ctx); err != nil || string(ready) != "ready" {
		t.Fatalf("not ready: %q %v", ready, err)
	}
	if err := ws.Write(ctx, websocket.MessageBinary, []byte("typed-secret-text")); err != nil {
		t.Fatal(err)
	}
	_, data, err := ws.Read(ctx)
	if err != nil || string(data) != "TYPED-SECRET-TEXT" {
		t.Fatalf("answer %q %v", data, err)
	}
	if opens := r.engine.ConsoleOpens(); len(opens) != 1 || opens[0] != box.ID {
		t.Fatalf("opens %v", opens)
	}
	// The ticket is single use.
	if ws2, res, err := r.dial(ctx, r.client, r.path(box.ID), r.origin, ticket); err == nil || res == nil || res.StatusCode != 403 {
		if ws2 != nil {
			ws2.CloseNow()
		}
		t.Fatal("a ticket was used twice")
	}
	// Closing the browser ends the attachment on the host.
	_ = ws.Close(websocket.StatusNormalClosure, "")
	deadline := time.Now().Add(5 * time.Second)
	for r.engine.ConsoleClosed() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if r.engine.ConsoleClosed() != 1 {
		t.Fatal("the host's attachment stayed open after the browser closed")
	}
	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(logs.String(), "attachment closed") && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if got := logs.String(); !strings.Contains(got, "host console host="+r.host+" launch") || strings.Contains(got, "typed-secret-text") || strings.Contains(got, "TYPED-SECRET-TEXT") || strings.Contains(got, ticket) || strings.Contains(got, r.csrf) {
		t.Fatalf("the log carries the session: %s", got)
	}
}

// TestHostConsoleResizes sends the browser's size frames through Brine and the
// agent to the shell. An agent without FEATURE_CONSOLE_RESIZE is never sent one,
// so its console keeps working at a fixed size.
func TestHostConsoleResizes(t *testing.T) {
	attach := func(r *hostConsoleRig, id, want string) (*websocket.Conn, context.Context) {
		code, ticket := r.launch(r.client, r.path(id), r.origin, r.csrf)
		if code != 200 {
			t.Fatalf("launch %d", code)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		t.Cleanup(cancel)
		ws, _, err := r.dial(ctx, r.client, r.path(id), r.origin, ticket)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ws.CloseNow() })
		if _, ready, err := ws.Read(ctx); err != nil || string(ready) != want {
			t.Fatalf("not ready: %q %v", ready, err)
		}
		return ws, ctx
	}
	echoes := func(ws *websocket.Conn, ctx context.Context) {
		t.Helper()
		if err := ws.Write(ctx, websocket.MessageBinary, []byte("ls")); err != nil {
			t.Fatal(err)
		}
		if _, data, err := ws.Read(ctx); err != nil || string(data) != "LS" {
			t.Fatalf("answer %q %v", data, err)
		}
	}
	box := consoleBox("box")
	resizing := []agentapi.Feature{agentapi.Feature_FEATURE_CONSOLE, agentapi.Feature_FEATURE_CONSOLE_RESIZE}

	r := newHostConsoleRig(t, agentapi.Access_ACCESS_DEPLOY, true, resizing, box)
	ws, ctx := attach(r, box.ID, "ready resizable")
	// The same size twice is relayed once.
	for _, frame := range []string{`{"columns":120,"rows":40}`, `{"columns":120,"rows":40}`, `{"columns":100,"rows":30}`} {
		if err := ws.Write(ctx, websocket.MessageText, []byte(frame)); err != nil {
			t.Fatal(err)
		}
	}
	// Input after the sizes is answered only once they have been relayed in order.
	echoes(ws, ctx)
	if got := r.engine.ConsoleSizes(); !slices.Equal(got, []string{"120x40", "100x30"}) {
		t.Fatalf("sizes %v", got)
	}

	old := newHostConsoleRig(t, agentapi.Access_ACCESS_DEPLOY, true, consoleOffered, box)
	ws, ctx = attach(old, box.ID, "ready")
	if err := ws.Write(ctx, websocket.MessageText, []byte(`{"columns":120,"rows":40}`)); err != nil {
		t.Fatal(err)
	}
	echoes(ws, ctx)
	if got := old.engine.ConsoleSizes(); len(got) != 0 {
		t.Fatalf("an agent without resizing was sent sizes %v", got)
	}

	padded := `{"columns":120,"rows":40,"pad":"` + strings.Repeat("x", 4000) + `"}`
	for _, frame := range []string{`{"columns":0,"rows":40}`, `{"columns":501,"rows":40}`, `not json`, padded, `{"Columns":120,"ROWS":40}`} {
		r := newHostConsoleRig(t, agentapi.Access_ACCESS_DEPLOY, true, resizing, box)
		ws, ctx := attach(r, box.ID, "ready resizable")
		if err := ws.Write(ctx, websocket.MessageText, []byte(frame)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := ws.Read(ctx); err == nil {
			t.Fatalf("%.40s: the console did not end", frame)
		}
		if got := r.engine.ConsoleSizes(); len(got) != 0 {
			t.Fatalf("%.40s: sizes %v", frame, got)
		}
	}
}

func TestHostConsoleRefusals(t *testing.T) {
	box := consoleBox("box")
	socket := socketBox()
	stopped := consoleBox("stopped")
	stopped.State = "exited"
	r := newHostConsoleRig(t, agentapi.Access_ACCESS_DEPLOY, true, consoleOffered, box, socket, stopped)
	other, otherCSRF := r.login()
	_ = other
	good := r.path(box.ID)
	for name, c := range map[string]struct {
		client       *http.Client
		path, origin string
		csrf         string
	}{
		"no csrf":      {r.client, good, r.origin, ""},
		"wrong csrf":   {r.client, good, r.origin, otherCSRF},
		"wrong origin": {r.client, good, "https://untrusted.invalid", r.csrf},
		"no origin":    {r.client, good, "", r.csrf},
		"query string": {r.client, good + "?x=1", r.origin, r.csrf},
		"short id":     {r.client, r.path(box.ID[:12]), r.origin, r.csrf},
		"unknown host": {r.client, "/web/hosts/nope/containers/" + box.ID + "/console", r.origin, r.csrf},
		"anonymous":    {&http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, good, r.origin, r.csrf},
	} {
		if code, _ := r.launch(c.client, c.path, c.origin, c.csrf); code == 200 {
			t.Errorf("%s: a ticket was issued", name)
		}
	}
	// A bearer token is not a browser session.
	req, _ := http.NewRequest(http.MethodPost, r.server.URL+good, nil)
	req.Header.Set("Authorization", "Bearer "+hostsToken)
	req.Header.Set("Origin", r.origin)
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode == 200 {
		t.Errorf("an API token launched a console: %v", err)
	}
	// Eligibility is the agent's: a ticket is issued, the shell is not, and the
	// browser is told why.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for c, want := range map[*engine.ContainerInfo]engine.ConsoleRefusal{&socket: engine.ErrConsoleEngineSocket, &stopped: engine.ErrConsoleNotRunning} {
		code, ticket := r.launch(r.client, r.path(c.ID), r.origin, r.csrf)
		if code != 200 {
			t.Fatalf("%s: launch %d", c.Name, code)
		}
		ws, _, err := r.dial(ctx, r.client, r.path(c.ID), r.origin, ticket)
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = ws.Read(ctx)
		var closed websocket.CloseError
		if !errors.As(err, &closed) || closed.Code != websocket.StatusPolicyViolation || closed.Reason != string(want) {
			t.Errorf("%s: got %v, want %q", c.Name, err, want)
		}
		ws.CloseNow()
	}
	if opens := r.engine.ConsoleOpens(); len(opens) != 0 {
		t.Fatalf("the engine opened %v", opens)
	}
	// A bad ticket and another session's ticket.
	code, ticket := r.launch(r.client, good, r.origin, r.csrf)
	if code != 200 {
		t.Fatal(code)
	}
	if ws, res, err := r.dial(ctx, other, good, r.origin, ticket); err == nil || res == nil || res.StatusCode != 403 {
		if ws != nil {
			ws.CloseNow()
		}
		t.Error("another session used the ticket")
	}
	if ws, res, err := r.dial(ctx, r.client, good, r.origin, strings.Repeat("A", 43)); err == nil || res == nil || res.StatusCode != 403 {
		if ws != nil {
			ws.CloseNow()
		}
		t.Error("a made-up ticket was accepted")
	}
}

func TestHostConsoleNeedsTheHostToOfferIt(t *testing.T) {
	box := consoleBox("box")
	detail := func(r *hostConsoleRig) string {
		return string(mustGet(t, r.client, r.server.URL+"/hosts/"+r.host+"/containers/"+box.ID))
	}
	for name, c := range map[string]struct {
		access   agentapi.Access
		allow    bool
		features []agentapi.Feature
	}{
		"read-only host":       {agentapi.Access_ACCESS_READ_ONLY, true, consoleOffered},
		"agent not allowed":    {agentapi.Access_ACCESS_DEPLOY, false, nil},
		"feature not reported": {agentapi.Access_ACCESS_DEPLOY, true, nil},
	} {
		t.Run(name, func(t *testing.T) {
			r := newHostConsoleRig(t, c.access, c.allow, c.features, box)
			if code, _ := r.launch(r.client, r.path(box.ID), r.origin, r.csrf); code == 200 {
				t.Fatal("a ticket was issued")
			}
			if page := detail(r); strings.Contains(page, "data-console-open") || !strings.Contains(page, "No console here") {
				t.Fatal("the page offers a console, or does not say why not")
			}
		})
	}
	t.Run("offered", func(t *testing.T) {
		r := newHostConsoleRig(t, agentapi.Access_ACCESS_DEPLOY, true, consoleOffered, box)
		page := detail(r)
		want := `data-console-url="/web/hosts/` + r.host + `/containers/` + box.ID + `/console"`
		if !strings.Contains(page, "data-console-open") || !strings.Contains(page, want) || !strings.Contains(page, "does not stop commands") {
			t.Fatal("the page does not offer the console with its warning")
		}
	})
	t.Run("a stopped container", func(t *testing.T) {
		stopped := consoleBox("stopped")
		stopped.State = "exited"
		r := newHostConsoleRig(t, agentapi.Access_ACCESS_DEPLOY, true, consoleOffered, stopped)
		if page := string(mustGet(t, r.client, r.server.URL+"/hosts/"+r.host+"/containers/"+stopped.ID)); strings.Contains(page, "data-console-open") {
			t.Fatal("a stopped container offers a console")
		}
	})
	t.Run("removing the host closes the console", func(t *testing.T) {
		r := newHostConsoleRig(t, agentapi.Access_ACCESS_DEPLOY, true, consoleOffered, box)
		_, ticket := r.launch(r.client, r.path(box.ID), r.origin, r.csrf)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		ws, _, err := r.dial(ctx, r.client, r.path(box.ID), r.origin, ticket)
		if err != nil {
			t.Fatal(err)
		}
		defer ws.CloseNow()
		if _, m, err := ws.Read(ctx); err != nil || string(m) != "ready" {
			t.Fatalf("not ready %q %v", m, err)
		}
		if err := r.rig.lab.Manager().Revoke(t.Context(), r.host); err != nil {
			t.Fatal(err)
		}
		if _, _, err := ws.Read(ctx); err == nil || ctx.Err() != nil {
			t.Fatal("the console outlived the host")
		}
	})
}

func mustGet(t *testing.T, c *http.Client, u string) []byte {
	t.Helper()
	resp, err := c.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var b bytes.Buffer
	_, _ = b.ReadFrom(resp.Body)
	return b.Bytes()
}

// Each machine has one switch: a host's permission does not turn consoles on
// for Brine's own machine.
func TestHostConsoleDoesNotTurnOnBrinesOwn(t *testing.T) {
	box := consoleBox("box")
	r := newHostConsoleRig(t, agentapi.Access_ACCESS_DEPLOY, true, consoleOffered, box)
	if code, _ := r.launch(r.client, r.path(box.ID), r.origin, r.csrf); code != 200 {
		t.Fatalf("no ticket for a host console: %d", code)
	}
	if code, _ := r.launch(r.client, "/web/containers/"+box.ID+"/console", r.origin, r.csrf); code != 404 {
		t.Fatalf("Brine's own console answered %d with its switch off", code)
	}
}

// Whoever sees a console end may start the next one at once: the slot is free
// before the refusal or the close reaches them, not when the handler returns.
func TestHostConsoleSlotIsFreeWhenARefusalReachesTheBrowser(t *testing.T) {
	plain := socketBox()
	r := newHostConsoleRig(t, agentapi.Access_ACCESS_DEPLOY, true, consoleOffered, plain)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	for i := range 100 {
		code, ticket := r.launch(r.client, r.path(plain.ID), r.origin, r.csrf)
		if code != 200 {
			t.Fatalf("launch %d answered %d right after a refusal", i, code)
		}
		ws, _, err := r.dial(ctx, r.client, r.path(plain.ID), r.origin, ticket)
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = ws.Read(ctx)
		if websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
			t.Fatalf("attempt %d was not refused: %v", i, err)
		}
		ws.CloseNow()
	}
}
