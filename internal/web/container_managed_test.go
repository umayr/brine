//go:build unix

package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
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

func managedWebHandler(t *testing.T) (*Handler, *managedWebEngine) {
	t.Helper()
	dir := t.TempDir()
	st := testutil.Stacks(t, filepath.Join(dir, "stacks"))
	stack, err := st.Create("demo", `engine = "docker"`)
	if err != nil {
		t.Fatal(err)
	}
	runner := dill.New()
	runner.Engine, runner.Socket = "docker", "/synthetic/target.sock"
	runner.ResolveStack = func(path string) (store.StackID, string, error) {
		if path == stack.PklPath {
			return "demo", "demo", nil
		}
		return "", "", dill.ErrStackUnresolved
	}
	eng := &managedWebEngine{info: engine.ContainerInfo{ID: "cid", State: "running", Stack: "demo", Labels: map[string]string{"dill.managed": "true", "dill.stack": "demo", "dill.service": "web"}}}
	return newHandler(t, Deps{Agent: agent.NewLocalAgent(eng, runner), Stacks: st}), eng
}

// managedAgent turns local deploys on over a synthetic agent that lists every action.
func managedAgent(t *testing.T, h *Handler) *hosttest.DeployHost {
	t.Helper()
	host := &hosttest.DeployHost{}
	enableDeploys(t, h, hosttest.Requests(&localDir{host: host}, hostdeploy.NewStore(t.TempDir())), true)
	return host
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

// A managed container's action is refused, and nothing is sent or run directly,
// for a secret-enabled container, with local deploys off, and when the owning
// stack's identity cannot be confirmed.
func TestManagedContainerWebRefusals(t *testing.T) {
	t.Parallel()
	t.Run("secret-enabled container", func(t *testing.T) {
		h, eng := managedWebHandler(t)
		host := managedAgent(t, h)
		eng.info.Labels["dill.secret-enabled"] = "true"
		if w := webPost(h.containers.containerRestart, ""); w.Code == http.StatusOK || eng.directs != 0 || host.Applies != 0 || len(host.PlanReqs) != 0 {
			t.Fatalf("secret-enabled restart: %d direct=%d applies=%d", w.Code, eng.directs, host.Applies)
		}
	})
	t.Run("local deploys off", func(t *testing.T) {
		h, eng := managedWebHandler(t)
		for _, handler := range []http.HandlerFunc{h.containers.containerStart, h.containers.containerStop, h.containers.containerRestart} {
			if w := webPost(handler, ""); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "No action was taken") || eng.directs != 0 {
				t.Fatalf("with local deploys off: %d %s direct=%d", w.Code, w.Body, eng.directs)
			}
		}
	})
	t.Run("stack identity cannot be confirmed", func(t *testing.T) {
		h, eng := managedWebHandler(t)
		host := managedAgent(t, h)
		h.Agent.Dill().ResolveStack = func(string) (store.StackID, string, error) { return "", "", dill.ErrStackUnresolved }
		if w := webPost(h.containers.containerRestart, ""); w.Code != http.StatusConflict || eng.directs != 0 || host.Applies != 0 {
			t.Fatalf("unconfirmed identity: %d %s", w.Code, w.Body)
		}
	})
}

// What the agent reports is shown as reported: a failed or unknown outcome is
// never a success, and raw agent output does not reach the page.
func TestManagedContainerThroughTheAgentFailureAndUnknown(t *testing.T) {
	t.Parallel()
	for _, outcome := range []hostdeploy.Outcome{"failed", "unknown"} {
		h, eng := managedWebHandler(t)
		host := managedAgent(t, h)
		host.Outcome = outcome
		w := webPost(h.containers.containerRestart, "")
		if w.Code != http.StatusBadGateway || eng.directs != 0 || host.Applies != 1 {
			t.Fatalf("%s: %d %s applies=%d", outcome, w.Code, w.Body, host.Applies)
		}
		if !strings.Contains(w.Body.String(), "ended "+string(outcome)) {
			t.Fatalf("the %s outcome is not named as reported: %s", outcome, w.Body)
		}
	}
}

func TestEmergencyStopButtonsSendExplicitField(t *testing.T) {
	t.Parallel()
	for _, f := range []string{"templates/containers/detail.html"} {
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
