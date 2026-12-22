package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/httpx"
)

type consoleFixtureEngine struct {
	engine.Engine
	opens atomic.Int32
}

func (e *consoleFixtureEngine) OpenContainerConsole(_ context.Context, _ string) (io.ReadWriteCloser, error) {
	e.opens.Add(1)
	client, daemon := net.Pipe()
	go func() { defer daemon.Close(); _, _ = io.Copy(daemon, daemon) }()
	return client, nil
}

func TestConsoleBrowserSessionBoundary(t *testing.T) {
	const password = "synthetic-console-login"
	a, err := auth.New(auth.Config{User: "admin", Password: password, APIToken: "synthetic-console-api"})
	if err != nil {
		t.Fatal(err)
	}
	e := &consoleFixtureEngine{}
	h := New(agent.NewLocalAgent(e, nil), nil, nil, nil, "docker", false, a, time.Second)
	r := chi.NewRouter()
	r.Use(a.Middleware)
	r.Post("/login", a.HandleLogin)
	r.Post("/logout", a.HandleLogout)
	r.Get("/test/csrf", func(w http.ResponseWriter, r *http.Request) { w.Header().Set("X-Test-CSRF", a.CSRFFor(r)) })
	s := httptest.NewUnstartedServer(r)
	origin := "http://" + s.Listener.Addr().String()
	h.EnableConsole(true, false)
	Mount(r, h, httpx.Timeouts{})
	s.Start()
	defer s.Close()
	defer h.CloseLocalConsole()

	login := func() (*http.Client, string) {
		t.Helper()
		jar, _ := cookiejar.New(nil)
		c := &http.Client{Jar: jar, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := c.PostForm(s.URL+"/login", url.Values{"user": {"admin"}, "password": {password}})
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 303 {
			t.Fatalf("login status = %d", resp.StatusCode)
		}
		resp, err = c.Get(s.URL + "/test/csrf")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		csrf := resp.Header.Get("X-Test-CSRF")
		if csrf == "" {
			t.Fatal("browser CSRF context unavailable")
		}
		return c, csrf
	}
	client, csrf := login()
	otherSession, _ := login()
	id := strings.Repeat("a", 64)
	endpoint := "/web/containers/" + id + "/console"
	post := func(c *http.Client, path, requestOrigin, token string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, s.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", requestOrigin)
		if token != "" {
			req.Header.Set("X-CSRF-Token", token)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	for _, bad := range []struct{ origin, csrf, path string }{
		{"https://untrusted.invalid", csrf, endpoint}, {origin, "", endpoint}, {origin, csrf, endpoint + "?ticket=unsafe"}, {origin, csrf, "/web/containers/by-name/console"},
	} {
		resp := post(client, bad.path, bad.origin, bad.csrf)
		resp.Body.Close()
		if resp.StatusCode != 403 {
			t.Fatalf("invalid launch status = %d, want 403", resp.StatusCode)
		}
	}
	resp := post(client, endpoint, origin, csrf)
	var launch struct{ Ticket string }
	if resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("launch status = %d", resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(&launch); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	dial := func(c *http.Client, requestOrigin string) (*websocket.Conn, *http.Response, error) {
		return websocket.Dial(ctx, "ws"+strings.TrimPrefix(s.URL, "http")+endpoint, &websocket.DialOptions{
			HTTPClient: c, HTTPHeader: http.Header{"Origin": {requestOrigin}}, Subprotocols: []string{consoleProtocol, "ticket." + launch.Ticket},
		})
	}
	for _, bad := range []struct {
		client *http.Client
		origin string
	}{{otherSession, origin}, {client, "https://untrusted.invalid"}} {
		ws, res, err := dial(bad.client, bad.origin)
		if ws != nil {
			_ = ws.CloseNow()
		}
		if err == nil || res == nil || res.StatusCode != 403 || e.opens.Load() != 0 {
			t.Fatal("attachment bypassed the session/origin boundary")
		}
	}
	ws, _, err := dial(client, origin)
	if err != nil {
		t.Fatal("valid console attach failed")
	}
	defer ws.CloseNow()
	if ws.Subprotocol() != consoleProtocol {
		t.Fatal("unexpected console protocol")
	}
	if kind, ready, err := ws.Read(ctx); err != nil || kind != websocket.MessageText || string(ready) != "ready" {
		t.Fatal("server did not confirm the engine attachment before forwarding terminal bytes")
	}
	payload := []byte("synthetic-echo")
	if err := ws.Write(ctx, websocket.MessageBinary, payload); err != nil {
		t.Fatal("write did not reach attachment")
	}
	kind, data, err := ws.Read(ctx)
	if err != nil || kind != websocket.MessageBinary || string(data) != string(payload) || e.opens.Load() != 1 {
		t.Fatal("attachment did not echo binary input exactly once")
	}
	replay, res, replayErr := dial(client, origin)
	if replay != nil {
		_ = replay.CloseNow()
	}
	if replayErr == nil || res == nil || res.StatusCode != 403 {
		t.Fatal("launch ticket replay was admitted")
	}

	// A console with nothing typed or printed is closed, and says so.
	ws.Close(websocket.StatusNormalClosure, "")
	saved := consoleIdle
	consoleIdle = 200 * time.Millisecond
	defer func() { consoleIdle = saved }()
	attach := func() *websocket.Conn {
		t.Helper()
		var again struct{ Ticket string }
		// The slot is free once the server has seen the last console end.
		for deadline := time.Now().Add(3 * time.Second); again.Ticket == "" && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			resp := post(client, endpoint, origin, csrf)
			_ = json.NewDecoder(resp.Body).Decode(&again)
			resp.Body.Close()
		}
		launch.Ticket = again.Ticket
		ws, _, err := dial(client, origin)
		if err != nil {
			t.Fatal(err)
		}
		if _, ready, err := ws.Read(ctx); err != nil || string(ready) != "ready" {
			t.Fatal("not ready", err)
		}
		return ws
	}
	idle := attach()
	defer idle.CloseNow()
	var closed websocket.CloseError
	if _, _, err := idle.Read(ctx); !errors.As(err, &closed) || closed.Code != websocket.StatusPolicyViolation || !strings.Contains(closed.Reason, "nothing typed or printed") {
		t.Fatalf("an idle console ended with %v", err)
	}
	consoleIdle = saved
	ws = attach()
	defer ws.CloseNow()

	resp = post(client, "/logout", origin, csrf)
	resp.Body.Close()
	if resp.StatusCode != 303 {
		t.Fatalf("logout status = %d", resp.StatusCode)
	}
	if _, _, err = ws.Read(ctx); err == nil || ctx.Err() != nil {
		t.Fatal("logout failed to revoke open attachment")
	}
}

func TestConsoleOriginIsExact(t *testing.T) {
	request := func(host string, origin ...string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "http://"+host+"/web/containers/x/console", nil)
		for _, o := range origin {
			r.Header.Add("Origin", o)
		}
		return r
	}
	https, plain := &localConsole{secure: true, ctx: context.Background()}, &localConsole{ctx: context.Background()}
	for name, c := range map[string]struct {
		console *localConsole
		r       *http.Request
		want    bool
	}{
		"HTTPS":                   {https, request("brine.example", "https://brine.example"), true},
		"HTTP origin on HTTPS":    {https, request("brine.example", "http://brine.example"), false},
		"another host":            {https, request("brine.example", "https://other.example"), false},
		"another port":            {https, request("brine.example", "https://brine.example:8443"), false},
		"two origins":             {https, request("brine.example", "https://brine.example", "https://brine.example"), false},
		"no origin":               {https, request("brine.example"), false},
		"loopback":                {plain, request("127.0.0.1:8080", "http://127.0.0.1:8080"), true},
		"IPv6 loopback":           {plain, request("[::1]:8080", "http://[::1]:8080"), true},
		"plain HTTP on a network": {plain, request("192.0.2.5:8080", "http://192.0.2.5:8080"), false},
		"plain HTTP by name":      {plain, request("nas.lan", "http://nas.lan"), false},
		"consoles off altogether": {nil, request("127.0.0.1", "http://127.0.0.1"), false},
	} {
		if got := c.console.allowsRequest(c.r); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestParseConsoleSizeAcceptsOnlyTheBrowsersForm(t *testing.T) {
	if size, ok := parseConsoleSize([]byte(`{"columns":500,"rows":200}`)); !ok || size != (consoleSize{500, 200}) {
		t.Fatalf("the largest size was refused: %v %v", size, ok)
	}
	for _, frame := range []string{
		`{"columns":120,"rows":40,"pad":"xxxxxxxx"}`,                          // another field
		`{"columns":120,"rows":40,"pad":"` + strings.Repeat("x", 4000) + `"}`, // padding past the bound
		`{"Columns":120,"rows":40}`, `{"COLUMNS":120,"ROWS":40}`,              // key case
		`{"rows":40,"columns":120}`, `{ "columns": 120, "rows": 40 }`, // order, spacing
		`{"columns":120,"rows":40,"columns":121}`,                   // a repeated key
		`{"columns":120.0,"rows":40}`, `{"columns":0120,"rows":40}`, // number forms
		`{"columns":501,"rows":40}`, `{"columns":120,"rows":0}`, `{}`, `null`, ``,
	} {
		if _, ok := parseConsoleSize([]byte(frame)); ok {
			t.Errorf("accepted %.60q", frame)
		}
	}
}
