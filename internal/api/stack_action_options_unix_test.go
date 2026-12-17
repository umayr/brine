//go:build unix

package api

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
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/dill/dilltest"
	"github.com/umayr/brine/internal/httpx"
)

func TestStackActionsPreserveExplicitOptions(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "fake-dill")
	script := "#!/bin/sh\n" + dilltest.Operation + `
if [ "$1" = operation ]; then
    case "$*" in
        'operation teardown '*' --yes') op_result succeeded complete; exit 0;;
        *) op_result invalid_input none; exit 2;;
    esac
fi
shift 8
case "$*" in
    'down') echo 'synthetic down'; exit 1;;
    *) exit 2;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	runner := dill.New(bin)
	runner.Engine = "docker"
	runner.Socket = filepath.Join(t.TempDir(), "unused.sock")
	runner.ResolveStack = func(string) (string, error) { return "demo", nil }
	router := chi.NewRouter()
	Mount(router, agent.NewLocalAgent(nil, runner), newStackActionTestStore(t), nil, nil, "docker", httpx.Timeouts{}, 5*time.Second)
	for _, tc := range []struct {
		method, path, body, marker string
		status                     int
	}{
		{http.MethodPost, "/api/stacks/demo/teardown", `{"confirm":"demo"}`, "teardown: outcome succeeded, effects complete", http.StatusOK},
		{http.MethodDelete, "/api/stacks/demo", `{"remove_containers":true}`, "synthetic down", http.StatusBadGateway},
	} {
		w := &deadlineRecorder{httptest.NewRecorder()}
		router.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)))
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.marker) {
			t.Errorf("%s %s = %d %q, want %d with %q", tc.method, tc.path, w.Code, w.Body.String(), tc.status, tc.marker)
		}
	}
	runner.BeforeLegacyAction = func(context.Context, string) error { return errors.New("synthetic-private-protection-state") }
	w := &deadlineRecorder{httptest.NewRecorder()}
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/stacks/demo/teardown", strings.NewReader(`{"confirm":"demo"}`)))
	body := w.Body.String()
	if !strings.Contains(body, "unprotected stack state; no operation started") || strings.Contains(body, "outcome succeeded") || strings.Contains(body, "synthetic-private-protection-state") {
		t.Fatal("confirmation bypassed or disclosed protection state")
	}
}
