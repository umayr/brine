package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/store"
)

func paletteRouter(t *testing.T, h *Handler) http.Handler {
	t.Helper()
	authn, err := auth.New(auth.Config{User: "admin", Password: "test-only-password", APIToken: "synthetic-palette-token"})
	if err != nil {
		t.Fatal(err)
	}
	h.auth = authn
	router := chi.NewRouter()
	router.Use(authn.Middleware)
	Mount(router, h, httpx.Timeouts{Default: time.Second})
	return router
}

func getPalette(t *testing.T, router http.Handler, mutate func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/web/palette", nil)
	req.Header.Set("Accept", "application/json")
	if mutate != nil {
		mutate(req)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func bearer(req *http.Request) { req.Header.Set("Authorization", "Bearer synthetic-palette-token") }

func decodePalette(t *testing.T, w *httptest.ResponseRecorder) paletteResponse {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("content type %q", ct)
	}
	var out paletteResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v\n%s", err, w.Body.String())
	}
	return out
}

func newPaletteHandler(eng containerListEngine, st inventoryStore) *Handler {
	return &Handler{agent: agent.NewLocalAgent(eng, nil), store: st}
}

func TestPaletteRequiresAuthentication(t *testing.T) {
	router := paletteRouter(t, newPaletteHandler(containerListEngine{}, inventoryStore{}))
	if w := getPalette(t, router, nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated JSON request: %d, want 401", w.Code)
	}
	// A browser navigation is redirected to sign in rather than shown stack names.
	w := getPalette(t, router, func(r *http.Request) { r.Header.Del("Accept") })
	if w.Code != http.StatusFound || !strings.HasPrefix(w.Header().Get("Location"), "/login") {
		t.Fatalf("unauthenticated page request: %d %q", w.Code, w.Header().Get("Location"))
	}
	if strings.Contains(w.Body.String(), "example") {
		t.Fatal("unauthenticated response leaked inventory")
	}
}

func TestPaletteIsGETOnlyAndNeedsNoCSRF(t *testing.T) {
	router := paletteRouter(t, newPaletteHandler(containerListEngine{}, inventoryStore{}))
	// No CSRF header on a GET: still allowed.
	if w := getPalette(t, router, bearer); w.Code != http.StatusOK {
		t.Fatalf("GET with credentials: %d", w.Code)
	}
	req := httptest.NewRequest(http.MethodPost, "/web/palette", nil)
	bearer(req)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusMethodNotAllowed && w.Code != http.StatusNotFound {
		t.Fatalf("POST /web/palette: %d, want 404/405", w.Code)
	}
}

func TestPaletteShape(t *testing.T) {
	eng := containerListEngine{containers: []engine.ContainerInfo{
		{ID: "id1", Name: "web-1", Stack: "alpha", State: "running"},
		{ID: "id2", Name: "db-1", Stack: "alpha", State: "exited"},
		{ID: "id3", Name: "standalone", State: "running"},
	}}
	st := inventoryStore{stacks: []*store.Stack{{Name: "beta"}, {Name: "alpha"}, {Name: "gamma"}}}
	router := paletteRouter(t, newPaletteHandler(eng, st))
	w := getPalette(t, router, bearer)
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"pages", "stacks", "containers", "unavailable"} {
		if _, ok := raw[key]; !ok {
			t.Fatalf("missing %q in %s", key, w.Body.String())
		}
	}
	out := decodePalette(t, w)
	if len(out.Unavailable) != 0 {
		t.Fatalf("unavailable %v", out.Unavailable)
	}
	if len(out.Stacks) != 3 || out.Stacks[0] != (paletteStack{Name: "alpha", State: "mixed", Href: "/stacks/alpha"}) {
		t.Fatalf("stacks %+v", out.Stacks)
	}
	states := map[string]string{}
	for _, s := range out.Stacks {
		states[s.Name] = s.State
	}
	if states["beta"] != "none observed" || states["gamma"] != "none observed" {
		t.Fatalf("stack states %v", states)
	}
	if len(out.Containers) != 3 || out.Containers[0] != (paletteContainer{Name: "web-1", Stack: "alpha", Href: "/containers/id1"}) {
		t.Fatalf("containers %+v", out.Containers)
	}
	labels := map[string]palettePage{}
	for _, p := range out.Pages {
		labels[p.Label] = p
	}
	for _, want := range []string{"Dashboard", "Stacks", "Containers", "Images", "Settings", "Appearance", "Variables", "Snippets", "Networks & volumes"} {
		if _, ok := labels[want]; !ok {
			t.Errorf("missing page %q", want)
		}
	}
	if labels["Targets"].Href != "/targets" || strings.Join(labels["Targets"].Keys, " ") != "g t" {
		t.Errorf("Targets entry %+v: local is a target, so it is listed without remote", labels["Targets"])
	}
	if labels["Variables"].Href != "/variables" || labels["Variables"].Group != "Settings" {
		t.Errorf("Variables entry %+v", labels["Variables"])
	}
}

func TestPaletteTargetsPointsAtTargetsPage(t *testing.T) {
	h := newPaletteHandler(containerListEngine{}, inventoryStore{})
	h.EnableRemoteNavigation()
	out := decodePalette(t, getPalette(t, paletteRouter(t, h), bearer))
	for _, p := range out.Pages {
		if p.Label == "Targets" && p.Href == "/targets" {
			return
		}
	}
	t.Fatalf("Targets missing: %+v", out.Pages)
}

func TestPaletteSurvivesUnavailableEngine(t *testing.T) {
	private := errors.New("private engine detail")
	router := paletteRouter(t, newPaletteHandler(containerListEngine{err: private}, inventoryStore{stacks: []*store.Stack{{Name: "alpha"}}}))
	w := getPalette(t, router, bearer)
	out := decodePalette(t, w)
	if strings.Contains(w.Body.String(), private.Error()) {
		t.Fatal("engine error text leaked")
	}
	if len(out.Unavailable) != 1 || out.Unavailable[0] != "containers" {
		t.Fatalf("unavailable %v", out.Unavailable)
	}
	if len(out.Containers) != 0 || len(out.Pages) == 0 {
		t.Fatalf("containers %v pages %d", out.Containers, len(out.Pages))
	}
	// Runtime state is unknown, not "none observed".
	if len(out.Stacks) != 1 || out.Stacks[0].State != "unavailable" {
		t.Fatalf("stacks %+v", out.Stacks)
	}
}

func TestPaletteSurvivesUnavailableStore(t *testing.T) {
	eng := containerListEngine{containers: []engine.ContainerInfo{{ID: "id1", Name: "web-1"}}}
	router := paletteRouter(t, newPaletteHandler(eng, inventoryStore{err: errors.New("store offline")}))
	out := decodePalette(t, getPalette(t, router, bearer))
	if len(out.Unavailable) != 1 || out.Unavailable[0] != "stacks" || len(out.Stacks) != 0 || len(out.Containers) != 1 {
		t.Fatalf("%+v", out)
	}
}
