package server

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// sent is how many plans and applies the synthetic agent was sent.
func (h *syntheticHost) sent() int { h.mu.Lock(); defer h.mu.Unlock(); return h.plans + h.applies }

// dispatcherServer is a stack on this machine whose actions go to a synthetic
// Brine's own agent. It never connects to a container engine or runs a
// deployment; host counts what was planned and applied.
func dispatcherServer(t *testing.T) (*Server, *store.FSStore, *dill.Runner, *syntheticHost) {
	t.Helper()
	return dispatcherServerOn(t, "docker")
}

// dispatcherServerOn is dispatcherServer with Brine on engine.
func dispatcherServerOn(t *testing.T, engine string) (*Server, *store.FSStore, *dill.Runner, *syntheticHost) {
	t.Helper()
	original := webhookServer(t)
	cfg := original.cfg
	cfg.Engine = engine
	st, e := store.NewFSStore(cfg.DataDir)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = st.Create("example", "config { engine = \"docker\" }\n"); e != nil {
		t.Fatal(e)
	}
	runner := dill.New()
	runner.Engine = engine
	runner.Socket = filepath.Join(t.TempDir(), "not-an-engine.sock")
	runner.ResolveStack = func(path string) (string, error) {
		current, e := st.Get("example")
		if e != nil || current.PklPath != path {
			return "", webhooks.ErrUnsupported
		}
		return current.Name, nil
	}
	runner.CheckSource = func(path string) error { _, e := st.ReadFile("example", filepath.Base(path)); return e }
	runner.BeforeLegacyAction = func(context.Context, string) error { return nil }
	// No process quarantine record names a stack, as on most machines.
	runner.Coordinator.CheckAdmission = func(string) error { return nil }
	s := New(cfg, agent.NewLocalAgent(nil, runner), st, nil, git.New(), original.authn)
	svc, e := webhooks.OpenExisting(webhooks.Config{Directory: cfg.WebhooksDir, EncryptionKey: []byte{4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4}})
	if e != nil {
		t.Fatal(e)
	}
	s.webhooks = svc
	s.webhookDispatcher = &webhookDispatcher{s: s}
	s.web.EnableWebhooks(svc, s.webhookDispatcher)
	t.Cleanup(func() { svc.Close() })
	host := &syntheticHost{outcome: "succeeded", actions: []string{"up", "start", "stop", "restart", "down", "teardown", "recover"}}
	s.EnableLocalAgent(host)
	return s, st, runner, host
}
func TestSignedRequestUsesRealAdmissionAndRunnerOnce(t *testing.T) {
	s, st, _, logPath := dispatcherServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.webhooks.RunTriggers(ctx, s.webhookDispatcher)
	d := s.webhookDispatcher.(*webhookDispatcher)
	stack, _ := st.Get("example")
	tr, key, e := s.webhooks.SaveTrigger(ctx, webhooks.Trigger{Name: "plan", StackID: webhookStackID(stack), TargetID: d.localTargetID(), Action: "plan", Enabled: true})
	if e != nil {
		t.Fatal(e)
	}
	body := `{"id":"release-one"}`
	send := func() *httptest.ResponseRecorder {
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		r := httptest.NewRequest("POST", "/hooks/"+tr.ID, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Brine-Timestamp", ts)
		r.Header.Set("Brine-Signature", webhooks.Sign([]byte(key), ts, []byte(body)))
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, r)
		return w
	}
	if w := send(); w.Code != 202 {
		t.Fatalf("acceptance: %d %s", w.Code, w.Body.String())
	}
	deadline := time.Now().Add(4 * time.Second)
	for {
		rows, e := s.webhooks.Requests(ctx, tr.ID)
		if e != nil {
			t.Fatal(e)
		}
		if len(rows) == 1 && rows[0].Status == "completed" {
			if rows[0].Outcome != "success" {
				t.Fatal("plan outcome")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("request not executed: %+v", rows)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if w := send(); w.Code != 202 {
		t.Fatal("duplicate not acknowledged", w.Code)
	}
	// The duplicate is acknowledged but not planned again.
	if logPath.plans != 1 || logPath.applies != 0 {
		t.Fatalf("plans %d, applies %d", logPath.plans, logPath.applies)
	}
}
func TestDispatcherDeniesChangedAndProtectedBindings(t *testing.T) {
	s, st, r, logPath := dispatcherServer(t)
	d := s.webhookDispatcher.(*webhookDispatcher)
	stack, _ := st.Get("example")
	grant := webhooks.Trigger{StackID: webhookStackID(stack), TargetID: d.localTargetID(), Action: "restart"}
	if e := d.Validate(context.Background(), grant); e != nil {
		t.Fatal("fixture not admitted", e)
	}
	r.BeforeLegacyAction = func(context.Context, string) error { return dill.ErrSecretUnavailable }
	if d.Validate(context.Background(), grant) == nil {
		t.Fatal("protected state bypass")
	}
	r.BeforeLegacyAction = func(context.Context, string) error { return nil }
	r.CheckSourceProtection = func(string) error { return dill.ErrSecretUnavailable }
	if d.Validate(context.Background(), grant) == nil {
		t.Fatal("source protection bypass")
	}
	r.CheckSourceProtection = nil
	bad := grant
	bad.TargetID = "another-target"
	if d.Validate(context.Background(), bad) == nil {
		t.Fatal("target override")
	}
	if _, e := st.Update("example", "config { engine = \"podman\" }\n"); e != nil {
		t.Fatal(e)
	}
	if d.Validate(context.Background(), grant) == nil {
		t.Fatal("engine mismatch")
	}
	st.Delete("example")
	st.Create("example", "config { engine = \"docker\" }\n")
	if d.Validate(context.Background(), grant) == nil {
		t.Fatal("recreated stack inherited grant")
	}
	if logPath.sent() != 0 {
		t.Fatal("denial executed a child")
	}
}
func TestDispatcherSupportsLocalActionsAndKeepsReviewBoundary(t *testing.T) {
	for _, action := range []string{"deploy", "start", "stop", "restart"} {
		t.Run(action, func(t *testing.T) {
			s, st, _, logPath := dispatcherServer(t)
			d := s.webhookDispatcher.(*webhookDispatcher)
			stack, _ := st.Get("example")
			grant := webhooks.Trigger{StackID: webhookStackID(stack), TargetID: d.localTargetID(), Action: action}
			result := d.Execute(context.Background(), grant, webhooks.IncomingRequest{ID: "req_fixture_" + action})
			if result.Status != "completed" {
				t.Fatalf("%s: %+v", action, result)
			}
			if logPath.appliesNow() != 1 {
				t.Fatalf("Brine's own agent applied %d times", logPath.appliesNow())
			}
		})
	}
	s, st, _, logPath := dispatcherServer(t)
	s.cfg.StagingSocket = "/synthetic/review-required.sock"
	d := s.webhookDispatcher.(*webhookDispatcher)
	stack, _ := st.Get("example")
	result := d.Execute(context.Background(), webhooks.Trigger{StackID: webhookStackID(stack), TargetID: d.localTargetID(), Action: "deploy"}, webhooks.IncomingRequest{ID: "req_review"})
	if result.Status != "awaiting_review" {
		t.Fatal("review bypassed", result)
	}
	if logPath.sent() != 0 {
		t.Fatal("reviewed deployment ran automatically")
	}
}
