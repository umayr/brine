package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/store"
)

const inventoryDiagnostic = "synthetic-sensitive-diagnostic"

// inventoryEngine is this machine's engine as far as listing goes; a failing or
// changing answer is set by the test. Nothing here touches a real engine.
type inventoryEngine struct {
	engine.Engine
	list []engine.ContainerInfo
	err  error
}

func (e *inventoryEngine) ListContainers(context.Context) ([]engine.ContainerInfo, error) {
	return e.list, e.err
}

func stackInventoryFixture(t *testing.T) *store.FSStore {
	t.Helper()
	st, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Create("demo", "config { name = \"demo\" }"); err != nil {
		t.Fatal(err)
	}
	return st
}

// stackInventoryRoute reads this machine's engine directly, as a Brine without
// its own agent does.
func stackInventoryRoute(t *testing.T, st *store.FSStore, eng engine.Engine) http.Handler {
	r := chi.NewRouter()
	newHandler(t, Deps{Stacks: st, Agent: agent.NewLocalAgent(eng, nil), Timeouts: httpx.Timeouts{Default: 3 * time.Second}}).Mount(r)
	return r
}

func requestStackInventory(t *testing.T, route http.Handler) string {
	t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/web/stacks/demo/containers", nil)
	r.Header.Set("HX-Request", "true")
	route.ServeHTTP(w, r)
	if w.Code != http.StatusOK || !strings.Contains(w.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("expected swappable HTML partial: %d %s", w.Code, w.Body.String())
	}
	return w.Body.String()
}

func assertInventoryUnavailable(t *testing.T, body string) {
	t.Helper()
	for _, want := range []string{"role=\"alert\"", "Stack container inventory is unavailable.", "Retry", "hx-get=\"/web/stacks/demo/containers\"", "hx-target=\"#stack-containers\"", "hx-sync=\"#stack-containers:replace\"", "hx-disabled-elt=\"this\"", "10000", "aria-label=\"Retry stack container inventory\""} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in %s", want, body)
		}
	}
	for _, forbidden := range []string{"No containers in this stack.", inventoryDiagnostic, "<table", "synthetic.sock", "compose.pkl"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("unavailable inventory contains %q: %s", forbidden, body)
		}
	}
}

func TestStackContainersInventoryEngineStates(t *testing.T) {
	running := engine.ContainerInfo{ID: "abc123", Name: "web", State: "running", Status: "Up", Image: "example:test", Ports: []string{"8080:80"}, Stack: "demo"}
	for _, tc := range []struct {
		name string
		eng  engine.Engine
		want string
	}{
		{"empty", &inventoryEngine{}, "No containers in this stack."},
		{"another stack's containers are not this stack's", &inventoryEngine{list: []engine.ContainerInfo{{ID: "zzz999", Name: "other", State: "running", Stack: "elsewhere"}}}, "No containers in this stack."},
		{"populated", &inventoryEngine{list: []engine.ContainerInfo{running}}, "web"},
		{"engine unavailable", &inventoryEngine{err: errors.New("cannot connect " + inventoryDiagnostic)}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := requestStackInventory(t, stackInventoryRoute(t, stackInventoryFixture(t), tc.eng))
			if tc.want == "" {
				assertInventoryUnavailable(t, body)
				return
			}
			if !strings.Contains(body, tc.want) || strings.Contains(body, "unavailable") {
				t.Fatalf("expected successful %s: %s", tc.name, body)
			}
			if tc.name == "populated" {
				for _, want := range []string{"<table", "abc123", "running", "8080:80", ">Stop</button>"} {
					if !strings.Contains(body, want) {
						t.Errorf("missing %q: %s", want, body)
					}
				}
				if strings.Contains(body, "No containers in this stack.") || strings.Contains(body, "zzz999") {
					t.Fatal("populated inventory displayed the empty state or another stack's container")
				}
			}
		})
	}
}

// With Brine's own agent the inventory is what the agent lists; an agent that
// cannot be reached leaves it unavailable, never empty, and recovers.
func TestStackContainersInventoryAgentStates(t *testing.T) {
	st := stackInventoryFixture(t)
	host := &hosttest.DeployHost{}
	dir := &localDir{host: host}
	h := newHandler(t, Deps{Stacks: st, Agent: agent.NewLocalAgent(nil, nil)})
	enableDeploys(t, h, hosttest.Requests(dir, hostdeploy.NewStore(t.TempDir())), true)
	route := chi.NewRouter()
	h.Timeouts = httpx.Timeouts{Default: 3 * time.Second}
	h.Mount(route)
	if body := requestStackInventory(t, route); !strings.Contains(body, "No containers in this stack.") || strings.Contains(body, "unavailable") {
		t.Fatalf("empty: %s", body)
	}
	dir.down = true
	assertInventoryUnavailable(t, requestStackInventory(t, route))
	dir.down = false
	host.Existing = []*agentapi.Container{{Id: strings.Repeat("a", 64), Name: "demo-recovered", State: "running", Stack: "demo"}}
	if body := requestStackInventory(t, route); !strings.Contains(body, "demo-recovered") || strings.Contains(body, "unavailable") {
		t.Fatalf("inventory did not recover: %s", body)
	}
}

func TestStackContainersInventoryWorkspaceFailuresAndRecovery(t *testing.T) {
	for _, kind := range []string{"missing metadata", "corrupt metadata", "unsafe workspace"} {
		t.Run(kind, func(t *testing.T) {
			st := stackInventoryFixture(t)
			eng := &inventoryEngine{}
			stack, err := st.Get("demo")
			if err != nil {
				t.Fatal(err)
			}
			var restore func() error
			switch kind {
			case "missing metadata", "corrupt metadata":
				meta := filepath.Join(filepath.Dir(stack.PklPath), "meta.json")
				original, err := os.ReadFile(meta)
				if err != nil {
					t.Fatal(err)
				}
				if kind == "missing metadata" {
					err = os.Rename(meta, meta+".saved")
				} else {
					err = os.WriteFile(meta, []byte(inventoryDiagnostic), 0600)
				}
				if err != nil {
					t.Fatal(err)
				}
				restore = func() error { return os.WriteFile(meta, original, 0600) }
			case "unsafe workspace":
				path := filepath.Dir(stack.PklPath)
				if err := os.Rename(path, path+".saved"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(path+".saved", path); err != nil {
					t.Fatal(err)
				}
				// A directory cannot replace a symlink atomically; retain the
				// unsafe fixture and put the safe workspace back.
				restore = func() error {
					if err := os.Rename(path, path+".link"); err != nil {
						return err
					}
					return os.Rename(path+".saved", path)
				}
			}
			route := stackInventoryRoute(t, st, eng)
			assertInventoryUnavailable(t, requestStackInventory(t, route))
			if err := restore(); err != nil {
				t.Fatal(err)
			}
			body := requestStackInventory(t, route)
			if !strings.Contains(body, "No containers in this stack.") || strings.Contains(body, "unavailable") {
				t.Fatalf("inventory did not recover: %s", body)
			}
		})
	}
}

func TestStackContainersInventoryEngineFailureRecovers(t *testing.T) {
	eng := &inventoryEngine{err: errors.New(inventoryDiagnostic)}
	route := stackInventoryRoute(t, stackInventoryFixture(t), eng)
	assertInventoryUnavailable(t, requestStackInventory(t, route))
	eng.err = nil
	if body := requestStackInventory(t, route); !strings.Contains(body, "No containers in this stack.") || strings.Contains(body, "unavailable") {
		t.Fatalf("inventory did not recover: %s", body)
	}
	eng.list = []engine.ContainerInfo{{ID: "recovered123", Name: "recovered", State: "running", Stack: "demo"}}
	if body := requestStackInventory(t, route); strings.Contains(body, "unavailable") || !strings.Contains(body, "recovered") {
		t.Fatalf("inventory did not recover: %s", body)
	}
	eng.err = errors.New(inventoryDiagnostic)
	assertInventoryUnavailable(t, requestStackInventory(t, route))
}
