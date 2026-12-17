//go:build unix

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/dill/dilltest"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/store"
)

type managedEngine struct {
	engine.Engine
	info                    *engine.ContainerInfo
	starts, stops, restarts int
}

func (e *managedEngine) InspectContainer(context.Context, string) (*engine.ContainerInfo, error) {
	c := *e.info
	return &c, nil
}
func (e *managedEngine) StartContainer(context.Context, string) error   { e.starts++; return nil }
func (e *managedEngine) StopContainer(context.Context, string) error    { e.stops++; return nil }
func (e *managedEngine) RestartContainer(context.Context, string) error { e.restarts++; return nil }
func (e *managedEngine) mutations() int                                 { return e.starts + e.stops + e.restarts }

type managedFixture struct {
	router chi.Router
	ag     agent.Agent
	eng    *managedEngine
	st     *store.FSStore
	log    string
	pkl    string
}

// defaultSuccess answers any operation with a clean success.
const defaultSuccess = `[ "$1" = operation ] && op_result succeeded complete`

func newManagedFixture(t *testing.T, script string, timeout time.Duration) *managedFixture {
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
	if err = os.WriteFile(bin, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> '"+log+"'\n"+dilltest.Operation+"\n"+script+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	runner := dill.New(bin)
	runner.Engine = "docker"
	runner.Socket = "/synthetic/target.sock"
	runner.ResolveStack = func(path string) (string, error) {
		if path == stack.PklPath {
			return "demo", nil
		}
		return "", dill.ErrSecretUnavailable
	}
	eng := &managedEngine{info: &engine.ContainerInfo{ID: "cid", Stack: "demo", Labels: map[string]string{"dill.managed": "true", "dill.stack": "demo", "dill.service": "web"}}}
	ag := agent.NewLocalAgent(eng, runner)
	f := &managedFixture{ag: ag, eng: eng, st: st, log: log, pkl: stack.PklPath}
	f.mount(st, timeout)
	return f
}

func (f *managedFixture) mount(st store.StackStore, timeout time.Duration) {
	f.router = chi.NewRouter()
	Mount(f.router, f.ag, st, nil, nil, "docker", httpx.Timeouts{}, timeout)
}

// remoteStore reports every stack as executing on an enrolled remote target.
type remoteStore struct{ store.StackStore }

func (r remoteStore) Get(name string) (*store.Stack, error) {
	s, err := r.StackStore.Get(name)
	if s != nil {
		c := *s
		c.RemoteGit = &store.RemoteGitPolicy{Enabled: true, Host: "remote", Phase: "idle"}
		s = &c
	}
	return s, err
}

func TestManagedContainerRemoteStackRefused(t *testing.T) {
	for _, action := range []string{"start", "stop", "restart"} {
		f := newManagedFixture(t, defaultSuccess, 0)
		f.mount(remoteStore{f.st}, 0)
		if w := f.post(action, ""); w.Code == http.StatusOK || f.eng.mutations() != 0 || len(f.calls()) != 0 {
			t.Fatalf("%s: remote stack executed locally (%d)", action, w.Code)
		}
	}
}

func (f *managedFixture) post(action, query string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/containers/cid/"+action+query, nil))
	return w
}

func (f *managedFixture) calls() []string {
	data, _ := os.ReadFile(f.log)
	if len(data) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func TestManagedContainerActionsRunDillForOneService(t *testing.T) {
	for _, action := range []string{"start", "stop", "restart"} {
		t.Run(action, func(t *testing.T) {
			f := newManagedFixture(t, defaultSuccess, 0)
			w := f.post(action, "")
			calls := f.calls()
			if w.Code != http.StatusOK || len(calls) != 1 || f.eng.mutations() != 0 {
				t.Fatalf("status %d calls %q engine mutations %d body %s", w.Code, calls, f.eng.mutations(), w.Body)
			}
			// A scoped action runs the operation contract against the stack file.
			if !strings.HasPrefix(calls[0], "operation "+action+" --contract dill.operation/1 ") || !strings.Contains(calls[0], " -f "+f.pkl+" ") || !strings.Contains(calls[0], " -p demo ") || !strings.HasSuffix(calls[0], " web") || strings.Contains(calls[0], "--no-deps") {
				t.Fatalf("argv %q", calls[0])
			}
		})
	}
}

func TestManagedContainerEmergencyStopIsDirect(t *testing.T) {
	f := newManagedFixture(t, defaultSuccess, 0)
	if w := f.post("stop", "?emergency=true"); w.Code != http.StatusOK || f.eng.stops != 1 || len(f.calls()) != 0 {
		t.Fatalf("emergency stop: %d stops=%d calls=%q", w.Code, f.eng.stops, f.calls())
	}
	// The flag never turns start/restart into a direct engine call.
	for _, action := range []string{"start", "restart"} {
		f.post(action, "?emergency=true")
	}
	if f.eng.starts+f.eng.restarts != 0 || len(f.calls()) != 2 {
		t.Fatal("emergency flag bypassed Dill for start/restart")
	}
}

func TestManagedContainerRefusalsDoNotMutate(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*managedFixture)
	}{
		{"secret-enabled", func(f *managedFixture) { f.eng.info.Labels["dill.secret-enabled"] = "true" }},
		{"label mismatch", func(f *managedFixture) { f.eng.info.Stack = "other" }},
		{"missing service", func(f *managedFixture) { delete(f.eng.info.Labels, "dill.service") }},
		{"option-like service", func(f *managedFixture) { f.eng.info.Labels["dill.service"] = "--all" }},
		{"foreign stack", func(f *managedFixture) {
			f.eng.info.Stack, f.eng.info.Labels["dill.stack"] = "foreign", "foreign"
		}},
	} {
		for _, action := range []string{"start", "stop", "restart"} {
			t.Run(tc.name+"/"+action, func(t *testing.T) {
				f := newManagedFixture(t, defaultSuccess, 0)
				tc.mutate(f)
				w := f.post(action, "")
				if w.Code == http.StatusOK || f.eng.mutations() != 0 || len(f.calls()) != 0 {
					t.Fatalf("status %d mutations %d calls %q", w.Code, f.eng.mutations(), f.calls())
				}
			})
		}
	}
}

func TestManagedContainerFailureAndUnknownOutcome(t *testing.T) {
	f := newManagedFixture(t, `echo PRIVATE_DILL_DETAIL >&2; op_result failed none '{"code":"OPERATION_FAILED","message":"Operation failed."}'; exit 1`, 0)
	w := f.post("restart", "")
	if w.Code != http.StatusBadGateway || strings.Contains(w.Body.String(), "PRIVATE_DILL_DETAIL") || f.eng.mutations() != 0 {
		t.Fatalf("failure: %d %s", w.Code, w.Body)
	}
	// Missing terminal output is unknown, never success or a definite failure.
	f = newManagedFixture(t, "echo PRIVATE_DILL_DETAIL >&2; exit 1", 0)
	if w = f.post("restart", ""); w.Code == http.StatusOK || !strings.Contains(w.Body.String(), `"status":"unknown"`) || strings.Contains(w.Body.String(), "PRIVATE_DILL_DETAIL") {
		t.Fatalf("no output rendered as %d %s", w.Code, w.Body)
	}
	// A run cut off by its deadline is unknown, never success or a definite failure.
	f = newManagedFixture(t, "sleep 5", 200*time.Millisecond)
	w = f.post("restart", "")
	if w.Code == http.StatusOK || !strings.Contains(w.Body.String(), `"status":"unknown"`) {
		t.Fatalf("unknown outcome rendered as %d %s", w.Code, w.Body)
	}
}

func TestUnmanagedContainerKeepsDirectEngine(t *testing.T) {
	f := newManagedFixture(t, defaultSuccess, 0)
	f.eng.info = &engine.ContainerInfo{ID: "cid"}
	for _, action := range []string{"start", "stop", "restart"} {
		if w := f.post(action, ""); w.Code != http.StatusOK {
			t.Fatalf("%s: %d", action, w.Code)
		}
	}
	if f.eng.starts != 1 || f.eng.stops != 1 || f.eng.restarts != 1 || len(f.calls()) != 0 {
		t.Fatal("unmanaged container did not use the direct engine path")
	}
}

// A stack action whose operation result Dill did not establish ends with neither
// terminal marker, which the browser reports as unknown. A reported failure ends
// with the error marker, and a clean success with the done marker.
func TestStackActionMarkersFollowTheReportedOperation(t *testing.T) {
	for _, tc := range []struct {
		name, script, want string
		absent             []string
	}{
		{"no result", `exit 1`, "[brine:unknown] restart outcome unknown", []string{"[brine:error]", "[brine:done]"}},
		{"unknown effects", `op_result unknown unknown '{"code":"OPERATION_FAILED","message":"Operation failed."}'; exit 1`, "[brine:unknown] restart outcome unknown", []string{"[brine:error]", "[brine:done]"}},
		{"failed with partial effects", `op_result failed partial '{"code":"OPERATION_FAILED","message":"Operation failed."}'; exit 1`, "[brine:error] restart failed", []string{"[brine:unknown]", "[brine:done]"}},
		{"succeeded", defaultSuccess, "[brine:done] restart complete", []string{"[brine:unknown]", "[brine:error]"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newManagedFixture(t, tc.script, 0)
			w := httptest.NewRecorder()
			f.router.ServeHTTP(&deadlineRecorder{w}, httptest.NewRequest(http.MethodPost, "/api/stacks/demo/restart", nil))
			body := w.Body.String()
			if w.Code != http.StatusOK || !strings.Contains(body, tc.want) {
				t.Fatalf("%d %q lacks %q", w.Code, body, tc.want)
			}
			for _, marker := range tc.absent {
				if strings.Contains(body, marker) {
					t.Fatalf("%q contains %q", body, marker)
				}
			}
		})
	}
}
