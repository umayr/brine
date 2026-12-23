package api

import (
	"context"
	"errors"
	cerrdefs "github.com/containerd/errdefs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/httpx"
)

type imageRemoveEngine struct {
	engine.Engine
	remove     func(string, bool) error
	containers []engine.ContainerInfo
	images     []engine.ImageInfo
	listErr    error
}

func (e imageRemoveEngine) ListContainers(context.Context) ([]engine.ContainerInfo, error) {
	return e.containers, nil
}

// A forced removal would take an image from under a container an update set
// aside, so it is refused before the engine is asked.
func TestForcedImageRemovalKeepsSetAsideImages(t *testing.T) {
	eng := imageRemoveEngine{
		containers: []engine.ContainerInfo{{Name: "demo-web.dill-previous", Stack: "demo", ImageID: "sha256:aaaaaaaaaaaabbbb"}},
		remove:     func(string, bool) error { t.Error("removal was sent"); return nil },
	}
	r := chi.NewRouter()
	Mount(r, agent.NewLocalAgent(eng, nil), nil, nil, nil, httpx.Timeouts{}, 0)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/api/images/aaaaaaaaaaaa?force=true", nil))
	if w.Code != http.StatusConflict {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
}

func (e imageRemoveEngine) RemoveImage(_ context.Context, id string, force bool) error {
	return e.remove(id, force)
}

func TestImageRemoveDiagnostic(t *testing.T) {
	const sentinel = "SYNTHETIC_PRIVATE_IMAGE_REMOVE_ERROR"
	for _, tc := range []struct {
		name, query string
		force       bool
		err         error
		status      int
		body        string
	}{
		{"default success", "", false, nil, http.StatusNoContent, ""},
		{"forced success", "?force=true", true, nil, http.StatusNoContent, ""},
		{"forced failure", "?force=true", true, errors.New(sentinel), http.StatusInternalServerError, `{"error":"Image removal failed; check whether the image is in use and whether the local container engine is available"}` + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			eng := imageRemoveEngine{remove: func(id string, force bool) error {
				calls++
				if id != "synthetic" || force != tc.force {
					t.Fatalf("RemoveImage(%q, %v), want synthetic and force=%v", id, force, tc.force)
				}
				return tc.err
			}}
			r := chi.NewRouter()
			Mount(r, agent.NewLocalAgent(eng, nil), nil, nil, nil, httpx.Timeouts{}, 0)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/api/images/synthetic"+tc.query, nil))
			if calls != 1 || w.Code != tc.status {
				t.Fatalf("got %d engine calls and status %d, want one call and status %d", calls, w.Code, tc.status)
			}
			if strings.Contains(w.Body.String(), sentinel) {
				t.Fatal("raw engine error reached the API response")
			}
			if tc.err != nil && w.Header().Get("Content-Type") != "application/json" {
				t.Fatal("image removal error did not return JSON")
			}
			if w.Body.String() != tc.body {
				t.Error("unexpected image removal response body")
			}
		})
	}
}

func (e imageRemoveEngine) ListImages(context.Context) ([]engine.ImageInfo, error) {
	return e.images, e.listErr
}

// An image kept for going back is removed only when the caller says so, and
// nothing is removed when Brine cannot tell whether it is kept.
func TestImageRemoveRefusesKeptImages(t *testing.T) {
	kept := []engine.ImageInfo{{FullID: "sha256:aaaaaaaaaaaabbbb", Tags: []string{"localhost/dill-kept/s/w:1-aaaa"}}}
	for _, tc := range []struct {
		name, query string
		list        error
		status      int
		removed     bool
	}{
		{"kept", "", nil, http.StatusConflict, false},
		{"kept, forced", "?force=true", nil, http.StatusConflict, false},
		{"said so", "?kept=true", nil, http.StatusNoContent, true},
		{"unknown", "", errors.New("synthetic"), http.StatusServiceUnavailable, false},
		{"snapshot's", "?snapshot", nil, http.StatusConflict, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			removed := false
			images := kept
			if tc.query == "?snapshot" {
				images = []engine.ImageInfo{{FullID: "sha256:aaaaaaaaaaaabbbb", Tags: []string{"localhost/dill-snapshot/0123456789abcdef/fedcba9876543210:ab"}}}
			}
			eng := imageRemoveEngine{images: images, listErr: tc.list, remove: func(string, bool) error { removed = true; return nil }}
			r := chi.NewRouter()
			Mount(r, agent.NewLocalAgent(eng, nil), nil, nil, nil, httpx.Timeouts{}, 0)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/api/images/aaaaaaaaaaaa"+tc.query, nil))
			if w.Code != tc.status || removed != tc.removed {
				t.Fatalf("%d %s, removed %v", w.Code, w.Body.String(), removed)
			}
		})
	}
}

// An image the engine will not remove because it is in use is a refusal that
// names its users, never an unknown outcome.
func TestImageInUseRefusal(t *testing.T) {
	list := func(context.Context) ([]engine.ContainerInfo, error) {
		return []engine.ContainerInfo{
			{Name: "web_web", Stack: "web", ImageID: "sha256:0123456789abcdef"},
			{Name: "lone", ImageID: "sha256:0123456789abcdef"},
			{Name: "other", ImageID: "sha256:ffff456789abcdef"},
		}, nil
	}
	want := "The image is in use by container lone, stack web, so it was not removed. Remove the containers that use it first"
	if got := engine.ImageInUse(context.Background(), list, "0123456789ab"); got != want {
		t.Fatal(got)
	}
	if got := engine.ImageInUse(context.Background(), list, "aaaaaaaaaaaa"); got != "" {
		t.Fatal(got)
	}
}

func TestImageRemoveConflictNamesUsers(t *testing.T) {
	eng := imageRemoveEngine{
		containers: []engine.ContainerInfo{{Name: "web_web", Stack: "web", ImageID: "sha256:aaaaaaaaaaaabbbb"}},
		remove:     func(string, bool) error { return cerrdefs.ErrConflict },
	}
	r := chi.NewRouter()
	Mount(r, agent.NewLocalAgent(eng, nil), nil, nil, nil, httpx.Timeouts{}, 0)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/api/images/aaaaaaaaaaaa", nil))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "in use by stack web") {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
}
