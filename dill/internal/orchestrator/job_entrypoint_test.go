package orchestrator_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/orchestrator"
)

// A job's entrypoint replaces the image's on both engines; without one the
// command is left to follow the image's.
func TestCreateJobEntrypoint(t *testing.T) {
	for _, adapter := range []string{"docker", "podman"} {
		for name, entrypoint := range map[string][]string{"own": {"sh", "-c"}, "image's": nil} {
			t.Run(adapter+"/"+name, func(t *testing.T) {
				var sent map[string]json.RawMessage
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("Api-Version", "1.45")
					w.Header().Set("Libpod-API-Version", "5.0.0")
					switch {
					case strings.HasSuffix(r.URL.Path, "/_ping"):
					case strings.Contains(r.URL.Path, "/images/"):
						_ = json.NewEncoder(w).Encode(map[string]any{"Id": strings.TrimPrefix(imageID, "sha256:"), "Os": "linux", "Architecture": "amd64"})
					case strings.HasSuffix(r.URL.Path, "/containers/create"):
						if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
							t.Error(err)
						}
						w.WriteHeader(http.StatusCreated)
						_ = json.NewEncoder(w).Encode(map[string]any{"Id": strings.Repeat("a", 64)})
					default:
						t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
						w.WriteHeader(http.StatusInternalServerError)
					}
				}))
				t.Cleanup(server.Close)
				var engine orchestrator.JobEngine
				var err error
				if address := "tcp://" + server.Listener.Addr().String(); adapter == "docker" {
					engine, err = orchestrator.NewDockerEngineAt(address)
				} else {
					engine, err = orchestrator.NewPodmanEngine(context.Background(), address)
				}
				if err != nil {
					t.Fatal(err)
				}
				if _, err := engine.CreateJob(context.Background(), orchestrator.JobSpec{Name: "job", Image: "app:1", Entrypoint: entrypoint, Command: []string{"true"}}); err != nil {
					t.Fatal(err)
				}
				var got []string
				for key, value := range sent {
					if strings.EqualFold(key, "entrypoint") {
						if err := json.Unmarshal(value, &got); err != nil {
							t.Fatal(err)
						}
					}
				}
				if !slices.Equal(got, entrypoint) {
					t.Fatalf("entrypoint %q, want %q", got, entrypoint)
				}
			})
		}
	}
}
