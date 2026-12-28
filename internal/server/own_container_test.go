package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hosttest"
)

// prefixEngine finds a container by its full ID, a short one or its name, as an
// engine does, and records what it is told to stop or restart.
type prefixEngine struct {
	*hosttest.Engine
	containers []engine.ContainerInfo
	broken     bool
	changed    []string
}

func (e *prefixEngine) InspectContainer(_ context.Context, ref string) (*engine.ContainerInfo, error) {
	if e.broken {
		return nil, errors.New("SYNTHETIC_PRIVATE_INSPECT_ERROR")
	}
	for _, c := range e.containers {
		if ref == c.Name || strings.HasPrefix(c.ID, ref) {
			return &c, nil
		}
	}
	return nil, cerrdefs.ErrNotFound
}

func (e *prefixEngine) ListContainers(context.Context) ([]engine.ContainerInfo, error) {
	return slices.Clone(e.containers), nil
}

func (e *prefixEngine) StopContainer(_ context.Context, id string) error {
	e.changed = append(e.changed, "stop "+id)
	return nil
}

func (e *prefixEngine) RestartContainer(_ context.Context, id string) error {
	e.changed = append(e.changed, "restart "+id)
	return nil
}

func TestOwnContainerIsNotStoppedOrRestarted(t *testing.T) {
	t.Parallel()
	own, other := strings.Repeat("a1", 32), strings.Repeat("b2", 32)
	managed := map[string]string{"dill.managed": "true", "dill.stack": "brine", "dill.service": "brine"}
	setup := func(t *testing.T, self string, labels map[string]string) (*Server, *prefixEngine) {
		t.Helper()
		brine := engine.ContainerInfo{ID: own, Name: "brine", Image: "brine:1", State: "running", Labels: labels}
		if labels != nil {
			brine.Stack = labels["dill.stack"]
		}
		eng := &prefixEngine{Engine: hosttest.NewEngine("d1"), containers: []engine.ContainerInfo{
			brine, {ID: other, Name: "web", Image: "nginx:1", State: "running"},
		}}
		s := newServer(t, Deps{Agent: agent.NewLocalAgent(eng, nil)})
		s.Agent.(*agent.LocalAgent).SetSelf(self)
		return s, eng
	}
	send := func(s *Server, method, path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, path, nil)
		r.Host = "localhost"
		s.router.ServeHTTP(w, r)
		return w
	}
	routes := []string{"/web/containers/", "/api/containers/"}
	const words = "This is the host&#39;s Brine; it can&#39;t stop or restart itself."
	const plain = "This is the host's Brine; it can't stop or restart itself"

	for name, labels := range map[string]map[string]string{"plain": nil, "managed by Dill": managed} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, eng := setup(t, own, labels)
			for _, base := range routes {
				for _, ref := range []string{own, own[:12], "brine"} {
					for _, act := range []string{"/stop", "/restart"} {
						w := send(s, http.MethodPost, base+ref+act)
						if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), plain) {
							t.Errorf("%s%s%s = %d %q", base, ref, act, w.Code, w.Body.String())
						}
					}
				}
			}
			if w := send(s, http.MethodPost, "/api/containers/brine/stop?emergency=true"); w.Code != http.StatusConflict {
				t.Errorf("emergency stop = %d %q", w.Code, w.Body.String())
			}
			if len(eng.changed) != 0 {
				t.Fatalf("the engine was told to %q", eng.changed)
			}
			page := send(s, http.MethodGet, "/containers/brine").Body.String()
			for _, id := range []string{"detail-restart-why", "detail-stop-why"} {
				if !strings.Contains(page, `aria-describedby="`+id+`" title="`+words+`"`) {
					t.Errorf("the page does not show %s's button off", id)
				}
			}
			if strings.Contains(page, "/web/containers/"+own+"/stop") || strings.Contains(page, "/web/containers/"+own+"/restart") {
				t.Error("the page still offers to stop or restart Brine")
			}
		})
	}

	for name, self := range map[string]string{"another container": own, "Brine outside a container": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, eng := setup(t, self, nil)
			ref := "web"
			if self == "" {
				ref = "brine"
			}
			for _, base := range routes {
				for _, act := range []string{"/stop", "/restart"} {
					if w := send(s, http.MethodPost, base+ref+act); w.Code != http.StatusOK {
						t.Errorf("%s%s%s = %d %q", base, ref, act, w.Code, w.Body.String())
					}
				}
			}
			if len(eng.changed) != 4 {
				t.Fatalf("the engine was told to %q", eng.changed)
			}
			if page := send(s, http.MethodGet, "/containers/"+ref).Body.String(); strings.Contains(page, "detail-stop-why") {
				t.Error("the page shows the buttons off")
			}
		})
	}

	t.Run("inspect fails", func(t *testing.T) {
		t.Parallel()
		s, eng := setup(t, own, nil)
		eng.broken = true
		for _, path := range []string{"/web/containers/web/stop", "/web/containers/web/restart", "/api/containers/web/stop", "/api/containers/web/restart", "/api/containers/web/stop?emergency=true"} {
			w := send(s, http.MethodPost, path)
			if w.Code != http.StatusBadGateway || strings.Contains(w.Body.String(), "SYNTHETIC") {
				t.Errorf("%s = %d %q", path, w.Code, w.Body.String())
			}
		}
		if len(eng.changed) != 0 {
			t.Fatalf("the engine was told to %q", eng.changed)
		}
	})
}

// Brine's own Compose project is not offered to be brought in.
func TestOwnContainerIsNotOfferedToBringIn(t *testing.T) {
	t.Parallel()
	own := strings.Repeat("a1", 32)
	for self, offered := range map[string]bool{own: false, "": true} {
		eng := &prefixEngine{Engine: hosttest.NewEngine("d1"), containers: []engine.ContainerInfo{
			{ID: own, Name: "brine", Image: "brine:1", State: "running", Labels: map[string]string{"com.docker.compose.project": "tools"}},
		}}
		s := newServer(t, Deps{Agent: agent.NewLocalAgent(eng, nil)})
		s.Agent.(*agent.LocalAgent).SetSelf(self)
		r := httptest.NewRequest(http.MethodGet, "/web/containers", nil)
		r.Host = "localhost"
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, r)
		if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "Bring in") != offered {
			t.Errorf("self %q: offered = %v, want %v (%d)", self, !offered, offered, w.Code)
		}
	}
}
