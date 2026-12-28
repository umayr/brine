package server

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

type sentinelLogEngine struct {
	engine.Engine // Unexpected engine calls fail rather than contact a daemon.
	calls, closes int
}

type sentinelLogReader struct {
	io.Reader
	closed func()
}

func (r *sentinelLogReader) Close() error { r.closed(); return nil }

func (e *sentinelLogEngine) ContainerLogs(_ context.Context, id string, _ bool, _ int) (io.ReadCloser, error) {
	e.calls++
	if id == "failure" {
		return nil, errors.New("synthetic-deployment-engine-error")
	}
	return &sentinelLogReader{Reader: strings.NewReader("synthetic-deployment-engine-stdout\nsynthetic-deployment-engine-stderr\n"), closed: func() { e.closes++ }}, nil
}

func (e *sentinelLogEngine) ReadTimedLogs(ctx context.Context, id string, _ engine.LogOptions) (io.ReadCloser, error) {
	return e.ContainerLogs(ctx, id, false, 0)
}

// Producer-to-sink sentinel matrix (all synthetic; paired package tests):
//
// Producer / value class         Sink                          Expected
// parent login/API environment  HTTP responses and logs       forbidden
// uploaded binding plaintext    API errors/logs/private state forbidden (api)
// engine log lines              API and web SSE routes         operator-visible
// engine log-open error         API / web error responses      suppressed / operator-visible
// Git stderr (inherited env)    service logs + meta.json      operator-visible (git)
// any unauthorized request      producer invocation           forbidden
//
// Login/API credentials are supplied to auth and the parent environment.
// Deployment markers are actually emitted by producers, not merely searched for
// at unrelated sinks. Stack routes run nothing on this machine without Brine's
// own agent; they are still refused unauthenticated and never echo credentials.
// This is not universal redaction: operators must protect deployment logs/state.
func TestDiagnosticSentinelAuthenticatedProducerToHTTP(t *testing.T) {
	const password = "synthetic-forbidden-login-credential"
	const token = "synthetic-forbidden-api-credential"
	t.Setenv("BRINE_AUTH_PASSWORD", password)
	t.Setenv("BRINE_API_TOKEN", token)
	dir := t.TempDir()
	st := testutil.Stacks(t, filepath.Join(dir, "state"))
	testutil.Create(t, st, "demo", "x")
	runner := dill.New()
	runner.Engine, runner.Socket = "docker", "/tmp/synthetic-never-contacted.sock"
	runner.ResolveStack = func(string) (store.StackID, string, error) { return "demo", "demo", nil }
	eng := &sentinelLogEngine{}
	a := testutil.Auth(t, auth.Config{User: "admin", Password: password, APIToken: token})
	s := newServer(t, Deps{Agent: agent.NewLocalAgent(eng, runner), Stacks: st, Auth: a})
	var serviceLogs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&serviceLogs)
	defer log.SetOutput(old)
	for _, row := range []struct {
		method, path, producer string
		stream                 bool
	}{
		{"GET", "/api/containers/demo/logs", "engine", true},
		{"GET", "/web/containers/demo/logs", "engine", true},
		{"GET", "/api/containers/failure/logs", "engine-error-redacted", false},
		{"GET", "/web/containers/failure/logs", "engine-error", false},
		{"GET", "/api/stacks/local/demo/validate", "stack", false},
		{"POST", "/web/stacks/local/demo/validate", "stack", false},
		{"GET", "/api/stacks/local/demo/plan", "stack", false},
		{"POST", "/api/stacks/local/demo/up", "stack", true},
		{"POST", "/api/stacks/local/demo/start", "stack", true},
		{"POST", "/api/stacks/local/demo/restart", "stack", true},
		{"POST", "/api/stacks/local/demo/stop", "stack", true},
		{"POST", "/api/stacks/local/demo/down", "stack", true},
		{"POST", "/api/stacks/local/demo/teardown", "stack", true},
	} {
		t.Run(row.path, func(t *testing.T) {
			beforeEngine := eng.calls
			request := func(authorized bool) *httptest.ResponseRecorder {
				var body io.Reader
				if row.path == "/api/stacks/local/demo/teardown" {
					body = strings.NewReader(`{"confirm":"demo"}`)
				}
				r := httptest.NewRequest(row.method, row.path, body)
				r.Header.Set("Accept", "application/json")
				if authorized {
					r.Header.Set("Authorization", "Bearer "+token)
				}
				w := httptest.NewRecorder()
				s.router.ServeHTTP(&deadlineRecorder{w}, r)
				for _, forbidden := range []string{password, token} {
					if strings.Contains(w.Body.String(), forbidden) {
						t.Fatal("credential reached HTTP sink")
					}
				}
				return w
			}
			w := request(false)
			if w.Code != http.StatusUnauthorized || strings.Contains(w.Body.String(), "synthetic-deployment") {
				t.Fatal("unauthorized diagnostic exposure")
			}
			if eng.calls != beforeEngine {
				t.Fatal("unauthorized request reached producer")
			}
			w = request(true)
			if row.producer == "stack" {
				if eng.calls != beforeEngine || strings.Contains(w.Body.String(), "synthetic-deployment") {
					t.Fatalf("stack route reached the engine: status=%d", w.Code)
				}
			} else if row.producer == "engine-error-redacted" {
				if eng.calls != beforeEngine+1 || w.Code != http.StatusInternalServerError || w.Header().Get("Content-Type") != "application/json" {
					t.Fatal("API log-open failure did not reach the engine and return a JSON 500")
				}
				if strings.Contains(w.Body.String(), "synthetic-deployment-engine-error") {
					t.Fatal("raw engine log-open error reached the API response")
				}
				if strings.TrimSpace(w.Body.String()) != `{"error":"Container logs unavailable; check the container and local engine, then retry"}` {
					t.Fatal("API log-open failure did not return the expected safe diagnostic")
				}
			} else if row.producer == "engine-error" {
				if eng.calls != beforeEngine+1 || w.Code != http.StatusBadGateway || strings.TrimSpace(w.Body.String()) != "Container logs unavailable" {
					t.Fatal("web log-open failure did not reach the engine and return the safe diagnostic")
				}
			} else {
				if !strings.Contains(w.Body.String(), "synthetic-deployment-engine-stdout") || !strings.Contains(w.Body.String(), "synthetic-deployment-engine-stderr") || !strings.Contains(w.Body.String(), "event: done") {
					t.Fatal("authenticated SSE diagnostics not exercised")
				}
			}
		})
	}
	if eng.closes != 2 {
		t.Fatal("log readers were not closed")
	}
	for _, forbidden := range []string{password, token} {
		if strings.Contains(serviceLogs.String(), forbidden) {
			t.Fatal("credential reached service logs")
		}
	}
	// No diagnostics are silently persisted by these HTTP-only operations.
	err := filepath.WalkDir(filepath.Join(dir, "state"), func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		b, e := os.ReadFile(path)
		if e != nil {
			return e
		}
		for _, marker := range []string{password, token, "synthetic-deployment"} {
			if bytes.Contains(b, []byte(marker)) {
				t.Fatal("HTTP diagnostic persisted")
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
