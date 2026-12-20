//go:build unix

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/dill"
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
	router  chi.Router
	startup *Startup
	ag      agent.Agent
	eng     *managedEngine
	st      *store.FSStore
	fake    *fakeHostStacks
}

func newManagedFixture(t *testing.T, run HostRun) *managedFixture {
	t.Helper()
	st, err := store.NewFSStore(filepath.Join(t.TempDir(), "stacks"))
	if err != nil {
		t.Fatal(err)
	}
	stack, err := st.Create("demo", `config { engine = "docker" }`)
	if err != nil {
		t.Fatal(err)
	}
	runner := dill.New()
	runner.ResolveStack = func(path string) (string, error) {
		if path == stack.PklPath {
			return "demo", nil
		}
		return "", dill.ErrSecretUnavailable
	}
	eng := &managedEngine{info: &engine.ContainerInfo{ID: "cid", Stack: "demo", Labels: map[string]string{"dill.managed": "true", "dill.stack": "demo", "dill.service": "web"}}}
	f := &managedFixture{ag: agent.NewLocalAgent(eng, runner), eng: eng, st: st, fake: &fakeHostStacks{run: run}}
	f.mount(st)
	f.startup.SetHostStacks(f.fake)
	f.startup.EnableLocalDeploys()
	return f
}

func (f *managedFixture) mount(st store.StackStore) {
	f.router = chi.NewRouter()
	f.startup = MountObservingSourceSaves(f.router, f.ag, st, nil, nil, "docker", httpx.Timeouts{}, time.Second, nil)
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

var okRun = HostRun{Outcome: "success", RequestID: "abc"}

func TestManagedContainerRemoteStackRefused(t *testing.T) {
	for _, action := range []string{"start", "stop", "restart"} {
		f := newManagedFixture(t, okRun)
		f.mount(remoteStore{f.st})
		f.startup.SetHostStacks(f.fake)
		f.startup.EnableLocalDeploys()
		if w := f.post(action, ""); w.Code == http.StatusOK || f.eng.mutations() != 0 || len(f.fake.calls) != 0 {
			t.Fatalf("%s: remote stack executed locally (%d)", action, w.Code)
		}
	}
}

func (f *managedFixture) post(action, query string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/containers/cid/"+action+query, nil))
	return w
}

func TestManagedContainerActionsGoThroughTheAgentForOneService(t *testing.T) {
	for _, action := range []string{"start", "stop", "restart"} {
		t.Run(action, func(t *testing.T) {
			f := newManagedFixture(t, okRun)
			w := f.post(action, "")
			if w.Code != http.StatusOK || len(f.fake.calls) != 1 || f.eng.mutations() != 0 {
				t.Fatalf("status %d calls %q engine mutations %d body %s", w.Code, f.fake.calls, f.eng.mutations(), w.Body)
			}
			if f.fake.calls[0] != "service:"+action+":demo:web" {
				t.Fatalf("call %q", f.fake.calls[0])
			}
		})
	}
}

// With Brine's own agent unavailable, a managed container's action is refused
// and neither the agent nor the engine is touched.
func TestManagedContainerRefusedWhenLocalDeploysAreOff(t *testing.T) {
	for _, action := range []string{"start", "stop", "restart"} {
		f := newManagedFixture(t, okRun)
		f.startup.SetLocalDeploysOff("Local deploys are off")
		w := f.post(action, "")
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "local_deploys_off") || f.eng.mutations() != 0 || len(f.fake.calls) != 0 {
			t.Fatalf("%s: %d %s mutations=%d calls=%q", action, w.Code, w.Body, f.eng.mutations(), f.fake.calls)
		}
	}
}

func TestManagedContainerEmergencyStopIsDirect(t *testing.T) {
	f := newManagedFixture(t, okRun)
	if w := f.post("stop", "?emergency=true"); w.Code != http.StatusOK || f.eng.stops != 1 || len(f.fake.calls) != 0 {
		t.Fatalf("emergency stop: %d stops=%d calls=%q", w.Code, f.eng.stops, f.fake.calls)
	}
	// The flag never turns start/restart into a direct engine call.
	for _, action := range []string{"start", "restart"} {
		f.post(action, "?emergency=true")
	}
	if f.eng.starts+f.eng.restarts != 0 || len(f.fake.calls) != 2 {
		t.Fatal("emergency flag bypassed the agent for start/restart")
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
				f := newManagedFixture(t, okRun)
				tc.mutate(f)
				w := f.post(action, "")
				if w.Code == http.StatusOK || f.eng.mutations() != 0 || len(f.fake.calls) != 0 {
					t.Fatalf("status %d mutations %d calls %q", w.Code, f.eng.mutations(), f.fake.calls)
				}
			})
		}
	}
}

func TestManagedContainerFailureAndUnknownOutcome(t *testing.T) {
	f := newManagedFixture(t, HostRun{Outcome: "failure", Reason: "execution_failed", RequestID: "abc"})
	w := f.post("restart", "")
	if w.Code != http.StatusBadGateway || f.eng.mutations() != 0 {
		t.Fatalf("failure: %d %s", w.Code, w.Body)
	}
	// An unconfirmed outcome is unknown, never success or a definite failure.
	f = newManagedFixture(t, HostRun{Outcome: "unknown", Reason: "execution_unconfirmed"})
	if w = f.post("restart", ""); w.Code == http.StatusOK || !strings.Contains(w.Body.String(), `"status":"unknown"`) || f.eng.mutations() != 0 {
		t.Fatalf("unknown rendered as %d %s", w.Code, w.Body)
	}
	// A refusal sends nothing and is not success.
	f = newManagedFixture(t, HostRun{Refused: "stack_busy"})
	if w = f.post("restart", ""); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "Nothing was sent") || f.eng.mutations() != 0 {
		t.Fatalf("refusal rendered as %d %s", w.Code, w.Body)
	}
}

func TestUnmanagedContainerKeepsDirectEngine(t *testing.T) {
	f := newManagedFixture(t, okRun)
	f.eng.info = &engine.ContainerInfo{ID: "cid"}
	for _, action := range []string{"start", "stop", "restart"} {
		if w := f.post(action, ""); w.Code != http.StatusOK {
			t.Fatalf("%s: %d", action, w.Code)
		}
	}
	if f.eng.starts != 1 || f.eng.stops != 1 || f.eng.restarts != 1 || len(f.fake.calls) != 0 {
		t.Fatal("unmanaged container did not use the direct engine path")
	}
}

// A stack action whose outcome the agent did not establish ends with neither
// terminal marker, which the browser reports as unknown. A reported failure ends
// with the error marker, and a clean success with the done marker.
func TestStackActionMarkersFollowTheReportedOutcome(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		run        HostRun
		absent     []string
	}{
		{"unknown", "[brine:unknown] restart outcome unknown", HostRun{Outcome: "unknown", Reason: "execution_unconfirmed"}, []string{"[brine:error]", "[brine:done]"}},
		{"failed", "[brine:error] restart failed", HostRun{Outcome: "failure", Reason: "execution_failed"}, []string{"[brine:unknown]", "[brine:done]"}},
		{"succeeded", "[brine:done] restart complete", okRun, []string{"[brine:unknown]", "[brine:error]"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newManagedFixture(t, tc.run)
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
