package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/server"
	"github.com/umayr/brine/internal/store"
)

func TestTwoEndpointRoutes(t *testing.T) {
	for _, kind := range []string{"docker", "podman"} {
		t.Run(kind, func(t *testing.T) { testTargetRoutes(t, kind) })
	}
}

func testTargetRoutes(t *testing.T, kind string) {
	// Short socket paths also work on Darwin's sockaddr_un limit.
	root, err := os.MkdirTemp("/tmp", "brine-target-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	sockets := [2]string{filepath.Join(root, "wrong.sock"), filepath.Join(root, "selected.sock")}
	var mu sync.Mutex
	calls := [2][]string{}
	for i, p := range sockets {
		listener, e := net.Listen("unix", p)
		if e != nil {
			t.Fatal(e)
		}
		idx := i
		srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			calls[idx] = append(calls[idx], r.Method+" "+r.URL.Path)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.URL.Path == "/_ping":
				w.Header().Set("API-Version", "1.47")
				fmt.Fprint(w, "OK")
			case strings.HasSuffix(r.URL.Path, "/containers/ordinary/json"):
				fmt.Fprint(w, `{"Id":"ordinary","Name":"/ordinary","Config":{"Image":"synthetic","Tty":true,"Labels":{}},"State":{"Status":"exited"},"NetworkSettings":{"Ports":{}}}`)
			case strings.HasSuffix(r.URL.Path, "/containers/json"), strings.HasSuffix(r.URL.Path, "/images/json"):
				fmt.Fprint(w, `[]`)
			case strings.HasSuffix(r.URL.Path, "/containers/ordinary/logs"):
				fmt.Fprint(w, "synthetic log\n")
			case r.Method == "DELETE" && strings.Contains(r.URL.Path, "/images/"):
				fmt.Fprint(w, `[]`)
			case r.URL.Path == "/target/plan":
				fmt.Fprint(w, `{"changes":[],"summary":{"create":0,"recreate":0,"remove":0,"noop":0}}`)
			case r.URL.Path == "/target/validate":
				fmt.Fprint(w, `{"valid":true}`)
			case r.URL.Path == "/target/ps":
				fmt.Fprint(w, `[]`)
			case strings.HasPrefix(r.URL.Path, "/target/"):
				fmt.Fprint(w, `{}`)
			default:
				w.WriteHeader(204)
			}
		})}
		go srv.Serve(listener)
		t.Cleanup(func() { _ = srv.Close() })
	}
	t.Setenv("DOCKER_HOST", "unix://"+sockets[0])
	t.Setenv("PODMAN_SOCKET", sockets[0])
	cfg := config.Default()
	cfg.Engine = kind
	cfg.EngineSocket = sockets[1]
	cfg.DataDir = filepath.Join(root, "data")
	if err = cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	st, err := store.NewFSStore(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	// Recipe name must never replace the store's demo alias as deployment identity.
	if _, err = st.Create("demo", `config { engine = "`+kind+`"; name = "wrong-recipe-target" }`); err != nil {
		t.Fatal(err)
	}
	recipes, err := store.NewFSRecipeStore(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	runner, err := localRunner(cfg, effectiveEngineHost(cfg), st)
	if err != nil {
		t.Fatal(err)
	}
	eng, err := engine.NewDockerEngineWithHost(effectiveEngineHost(cfg))
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	authn, err := auth.New(auth.Config{User: "admin", Password: "synthetic-target-password", APIToken: "synthetic-target-token"})
	if err != nil {
		t.Fatal(err)
	}
	srv, err := server.New(server.Deps{Config: cfg, Agent: agent.NewLocalAgent(eng, runner), Stacks: st, Recipes: recipes, Git: git.New(), Auth: authn, Hosts: &deploys.Hosts{}})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- srv.Run(ctx, listener) }()
	defer func() {
		stop()
		if err := <-ended; err != nil {
			t.Error(err)
		}
	}()
	send := func(method, path, body, token string) *httptest.ResponseRecorder {
		t.Helper()
		req, err := http.NewRequest(method, "http://"+listener.Addr().String()+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Authorization", token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		w := httptest.NewRecorder()
		w.Code = resp.StatusCode
		if _, err := w.Body.ReadFrom(resp.Body); err != nil {
			t.Fatal(err)
		}
		return w
	}
	call := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		return send(method, path, body, "Bearer synthetic-target-token")
	}
	// Cleanup is still a mutation and must not be accessible without
	// authentication merely because it needs no recipe.
	for _, action := range []string{"stop", "down", "up"} {
		w := send("POST", "/api/stacks/demo/"+action, "", "")
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated %s: %d %s", action, w.Code, w.Body.String())
		}
	}
	for _, path := range []string{"/stacks/demo", "/containers/ordinary", "/images"} {
		w := call("GET", path, "")
		if w.Code != 200 || !strings.Contains(w.Body.String(), sockets[1]) || strings.Contains(w.Body.String(), sockets[0]) || !strings.Contains(w.Body.String(), ">Unknown</span>") {
			t.Fatalf("identity %s: %d %s", path, w.Code, w.Body.String())
		}
	}
	for _, action := range []string{"up", "start", "restart", "teardown", "stop", "down"} {
		body := ""
		if action == "teardown" {
			body = `{"confirm":"demo"}`
		}
		// Without Brine's own agent nothing on this machine can be run, and
		// no engine is asked.
		w := call("POST", "/api/stacks/demo/"+action, body)
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "Nothing was run") {
			t.Fatalf("lifecycle %s: %d %s", action, w.Code, w.Body.String())
		}
	}
	for _, p := range []string{"/api/containers/ordinary/start", "/api/containers/ordinary/stop", "/api/containers/ordinary/restart", "/web/containers/ordinary/start", "/web/containers/ordinary/stop", "/web/containers/ordinary/restart", "/api/images/pull", "/web/images/pull", "/api/images/synthetic?force=true"} {
		method, body := "POST", ""
		if strings.Contains(p, "images/pull") {
			body = `{"ref":"synthetic:only"}`
			if strings.HasPrefix(p, "/web") {
				body = "ref=synthetic%3Aonly"
			}
		} else if strings.Contains(p, "images/") {
			method = "DELETE"
		}
		w := call(method, p, body)
		if w.Code >= 400 {
			t.Fatalf("direct %s: %d %s", p, w.Code, w.Body.String())
		}
	}
	for _, route := range []struct{ method, path, body string }{{"GET", "/web/stacks/demo/containers", ""}, {"GET", "/api/containers", ""}, {"GET", "/api/images", ""}, {"GET", "/api/containers/ordinary/logs", ""}, {"GET", "/web/containers/ordinary/logs", ""}} {
		w := call(route.method, route.path, route.body)
		if w.Code != 200 {
			t.Fatalf("read %s: %d %s", route.path, w.Code, w.Body.String())
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls[0]) != 0 {
		t.Fatalf("wrong endpoint requests (including writes): %v", calls[0])
	}
	t.Logf("selected=%d wrong=0 requests", len(calls[1]))
}
