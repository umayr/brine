package orchestrator_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/orchestrator"
)

// Podman 5.7 says "exited" and 0 of a job that ran when the host restarted. Only
// the missing time of its end tells it from one that succeeded.
func TestPodmanJobCutOffByARestartHasNoExitCode(t *testing.T) {
	const began, ended, never = "2026-01-02T10:00:00.5Z", "2026-01-02T10:00:07Z", "0001-01-01T00:00:00Z"
	for name, c := range map[string]struct {
		status, finished string
		code, want       int
	}{
		"succeeded":                  {"exited", ended, 0, 0},
		"succeeded at once":          {"exited", "2026-01-02T10:00:00.4997Z", 0, 0},
		"failed":                     {"exited", ended, 3, 3},
		"cut off":                    {"exited", never, 0, -1},
		"cut off after a second run": {"exited", "2026-01-02T09:00:00Z", 0, -1},
		"running":                    {"running", never, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Libpod-API-Version", "5.0.0")
				if strings.HasSuffix(r.URL.Path, "/containers/job/json") {
					_ = json.NewEncoder(w).Encode(map[string]any{"Id": strings.Repeat("a", 64), "Config": map[string]any{},
						"State": map[string]any{"Status": c.status, "ExitCode": c.code, "StartedAt": began, "FinishedAt": c.finished}})
				}
			}))
			t.Cleanup(server.Close)
			engine, err := orchestrator.NewPodmanEngine(context.Background(), "tcp://"+server.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			state, err := engine.InspectJob(context.Background(), "job")
			if err != nil || state.ExitCode != c.want || state.Exited != (c.status == "exited") {
				t.Fatalf("got %+v, %v; want code %d", state, err, c.want)
			}
		})
	}
}
