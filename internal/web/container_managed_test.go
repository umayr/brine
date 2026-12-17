//go:build unix

package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/dill/dilltest"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/store"
)

type managedWebEngine struct {
	engine.Engine
	info    engine.ContainerInfo
	directs int
}

func (e *managedWebEngine) InspectContainer(context.Context, string) (*engine.ContainerInfo, error) {
	c := e.info
	return &c, nil
}
func (e *managedWebEngine) StopContainer(context.Context, string) error    { e.directs++; return nil }
func (e *managedWebEngine) StartContainer(context.Context, string) error   { e.directs++; return nil }
func (e *managedWebEngine) RestartContainer(context.Context, string) error { e.directs++; return nil }

func managedWebHandler(t *testing.T, script string) (*Handler, *managedWebEngine, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.NewFSStore(filepath.Join(dir, "stacks"))
	if err != nil {
		t.Fatal(err)
	}
	stack, err := st.Create("demo", `config { engine = "docker" }`)
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "calls")
	bin := filepath.Join(dir, "dill")
	if script == "" {
		script = `[ "$1" = operation ] && op_result succeeded complete`
	}
	if err = os.WriteFile(bin, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> '"+log+"'\n"+dilltest.Operation+"\n"+script+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	runner := dill.New(bin)
	runner.Engine, runner.Socket = "docker", "/synthetic/target.sock"
	runner.ResolveStack = func(path string) (string, error) {
		if path == stack.PklPath {
			return "demo", nil
		}
		return "", dill.ErrSecretUnavailable
	}
	eng := &managedWebEngine{info: engine.ContainerInfo{ID: "cid", State: "running", Stack: "demo", Labels: map[string]string{"dill.managed": "true", "dill.stack": "demo", "dill.service": "web"}}}
	return &Handler{agent: agent.NewLocalAgent(eng, runner), store: st}, eng, log
}

func webPost(h http.HandlerFunc, form string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(form))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rc := chi.NewRouteContext()
	rc.URLParams.Add("id", "cid")
	r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rc))
	w := httptest.NewRecorder()
	h(w, r)
	return w
}

func TestManagedContainerActionsUseDillUnlessEmergency(t *testing.T) {
	h, eng, log := managedWebHandler(t, "")
	for _, tc := range []struct {
		name string
		h    http.HandlerFunc
	}{{"start", h.containerStart}, {"stop", h.containerStop}, {"restart", h.containerRestart}} {
		if w := webPost(tc.h, ""); w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", tc.name, w.Code, w.Body)
		}
	}
	data, _ := os.ReadFile(log)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if eng.directs != 0 || len(lines) != 3 || !strings.HasPrefix(lines[0], "operation start ") || !strings.HasSuffix(lines[0], " web") || !strings.HasPrefix(lines[1], "operation stop ") || !strings.HasSuffix(lines[1], " web") || !strings.HasPrefix(lines[2], "operation restart ") || !strings.HasSuffix(lines[2], " web") {
		t.Fatalf("direct=%d calls=%q", eng.directs, lines)
	}
	if w := webPost(h.containerStop, url.Values{"emergency": {"1"}}.Encode()); w.Code != http.StatusOK || eng.directs != 1 {
		t.Fatalf("emergency stop: %d direct=%d", w.Code, eng.directs)
	}
	if data, _ = os.ReadFile(log); strings.Count(string(data), "\n") != 3 {
		t.Fatal("emergency stop invoked Dill")
	}
}

func TestManagedContainerWebRefusalAndUnknown(t *testing.T) {
	h, eng, log := managedWebHandler(t, "")
	eng.info.Labels["dill.secret-enabled"] = "true"
	if w := webPost(h.containerRestart, ""); w.Code == http.StatusOK || eng.directs != 0 {
		t.Fatalf("secret-enabled restart: %d", w.Code)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatal("refused action ran Dill")
	}
	h, _, _ = managedWebHandler(t, `echo PRIVATE >&2; op_result failed none '{"code":"OPERATION_FAILED","message":"Operation failed."}'; exit 1`)
	if w := webPost(h.containerRestart, ""); w.Code != http.StatusBadGateway || strings.Contains(w.Body.String(), "PRIVATE") {
		t.Fatalf("failure: %d %s", w.Code, w.Body)
	}
}

func TestEmergencyStopButtonsSendExplicitField(t *testing.T) {
	for _, f := range []string{"templates/partials/container-rows.html", "templates/containers/detail.html"} {
		data, err := os.ReadFile(f)
		if err != nil || !strings.Contains(string(data), `hx-vals='{"emergency":"1"}'`) {
			t.Fatalf("%s lacks the explicit emergency field", f)
		}
	}
	data, _ := os.ReadFile("templates/partials/stack-containers.html")
	if strings.Contains(string(data), "emergency") {
		t.Fatal("stack page Stop must go through Dill")
	}
}
