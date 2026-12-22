package agentcmd

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/brokersecret"
	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/golden"
	"github.com/umayr/brine/dill/internal/hostagent"
	"github.com/umayr/brine/dill/internal/operation"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/plan"
	"github.com/umayr/brine/dill/internal/preflight"
	"github.com/umayr/brine/dill/internal/prepared"
)

const goldenJournal = "0123456789abcdef0123456789abcdef"

func goldenHistory(t *testing.T) *deploymentHistory {
	t.Helper()
	history, err := openDeploymentHistory(historyDirectory(t), operation.Digest("golden target"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { history.dir.Close() })
	history.journal = goldenJournal
	return history
}

func goldenGet(t *testing.T, h http.Handler, path string, want int) []byte {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.Header.Set(journalHeader, goldenJournal)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != want {
		t.Fatal(path, w.Code, w.Body.String())
	}
	return w.Body.Bytes()
}

func TestAgentDeployGoldens(t *testing.T) {
	set := golden.Open(t, "agent-deploy")
	history := goldenHistory(t)
	h := &applyEndpoint{history: history, slot: make(chan struct{}, 1)}
	set.Check("journal.json", goldenGet(t, h, "/v1/deploy/journal", 200))

	owned := []operation.ManagedResource{{Kind: "container", Name: "demo_web", ID: strings.Repeat("a", 64)}, {Kind: "network", Name: "demo", ID: strings.Repeat("b", 64)}}
	child := []operation.Error{{Code: "OPERATION_FAILED", Message: "Operation failed. Inspect the target before retrying if effects are uncertain."}}
	for i, tc := range []struct {
		name, action, state, effects string
	}{
		{"status-succeeded", "", "succeeded", "complete"},
		{"status-failed", "", "failed", "none"},
		{"status-failed-partial", "", "failed", "partial"},
		{"status-unknown", "", "unknown", "unknown"},
		{"status-restart-succeeded", "restart", "succeeded", "complete"},
		// Last: an unfinished request holds the single execution slot.
		{"status-running", "", "", ""},
	} {
		id, stack := strings.Repeat(string(rune('1'+i)), 32), "demo"+string(rune('1'+i))
		row := deploymentRecord{deploymentStatus: deploymentStatus{RequestID: id, Stack: stack, Action: tc.action, State: "pending", Effects: "unknown"}, Mode: "create", StageID: id, Manifest: strings.Repeat("c", 64)}
		if tc.action != "" {
			// A lifecycle action needs a settled deployment to act on.
			prior := row
			prior.RequestID, prior.Action = strings.Repeat("f", 32), ""
			if err := history.reserve(prior, ""); err != nil {
				t.Fatal(err)
			}
			done := prior.deploymentStatus
			done.State, done.Effects, done.OperationID = "succeeded", "complete", "op_"+prior.RequestID
			if err := history.finish(done, owned); err != nil {
				t.Fatal(err)
			}
			row.Mode = "update"
			if err := history.reserve(row, prior.RequestID); err != nil {
				t.Fatal(err)
			}
		} else if err := history.reserve(row, ""); err != nil {
			t.Fatal(err)
		}
		if tc.state != "" {
			status := row.deploymentStatus
			status.State, status.Effects = tc.state, tc.effects
			var resources []operation.ManagedResource
			switch tc.state {
			case "succeeded":
				status.OperationID, resources = "op_"+id, owned
			case "failed":
				status.Errors = statusErrorsFrom(child)
				if tc.effects == "partial" {
					status.OperationID = "op_" + id
				}
			}
			if err := history.finish(status, resources); err != nil {
				t.Fatal(tc.name, err)
			}
		}
		set.Check(tc.name+".json", goldenGet(t, h, "/v1/deploy/operations/"+id, 200))
	}

	fence := httptest.NewRequest(http.MethodPost, "/v1/deploy/fence", strings.NewReader(`{"requestId":"`+strings.Repeat("9", 32)+`","stack":"demo9","confirm":"fence-if-unadmitted"}`))
	fence.Header.Set("Content-Type", "application/json")
	fence.Header.Set(journalHeader, goldenJournal)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, fence)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	set.Check("status-not-admitted.json", w.Body.Bytes())

	// The env file failure is decided by the agent itself, before any child runs.
	envs := &stackEnvs{stacks: map[string]string{"demo": filepath.Join(t.TempDir(), "missing.env")}}
	status, _ := cliApply("/dill", "/pkl", "/run/docker.sock", "daemon", "/state", envs)(context.Background(), "/stage/compose.pkl", "demo", operation.Digest("selection"), strings.Repeat("e", 32), operation.Digest("target"), operation.ManagedExpectation{Mode: "create", Resources: []operation.ManagedResource{}})
	w = httptest.NewRecorder()
	writeDeploymentStatus(w, status)
	set.Check("status-failed-env-file.json", w.Body.Bytes())
}

func TestAgentCapabilitiesGoldens(t *testing.T) {
	set := golden.Open(t, "agent-capabilities")
	monitor, err := hostagent.New(hostagent.Config{EngineID: "11111111-1111-4111-8111-111111111111", Generation: 1, EngineKind: "docker", EngineSocket: "unix:///engine", DaemonID: "daemon", PrivateKey: ed25519.NewKeyFromSeed(make([]byte, 32)), Identity: dockerIdentity{},
		ContainerMemory: func(context.Context, string) (hostagent.ContainerMemory, error) {
			return hostagent.ContainerMemory{}, nil
		},
		ContainerMetrics: func(context.Context, string) (hostagent.ContainerMetrics, error) {
			return hostagent.ContainerMetrics{}, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	backend := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("backend invoked") })
	grants := httpsDeployGrants{}
	for _, route := range httpsRoutes {
		if route.grant != monitorGrant {
			grants[route.grant] = true
		}
	}
	store, err := prepared.OpenStore(historyDirectory(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	apply := &applyEndpoint{history: goldenHistory(t), slot: make(chan struct{}, 1), previewEndpoint: previewEndpoint{stages: stageGate(nil)},
		prepared: &preparedApplier{store: store, current: func() (preparedPolicy, error) { return preparedPolicy{}, nil },
			capture: func(context.Context, string, string, operation.ManagedExpectation) (prepared.BoundUpdate, error) {
				return prepared.BoundUpdate{}, nil
			},
			execute: func(context.Context, context.Context, string, string, string, prepared.BoundUpdate, operation.ManagedExpectation, func() error) (*operation.Result, error) {
				return nil, nil
			}}}
	for name, handler := range map[string]http.Handler{
		"monitor-only.json": authenticatedHTTPS(backend, nil, nil, nil, "monitor", "", nil),
		"all-grants.json":   authenticatedHTTPS(monitor, backend, backend, apply, "monitor", "deploy", grants, backend),
	} {
		r := httptest.NewRequest(http.MethodGet, "https://agent/v1/capabilities", nil)
		r.Header.Set("Authorization", "Bearer monitor")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatal(name, w.Code)
		}
		set.Check(name, w.Body.Bytes())
	}
}

func TestPreparedUpdateGoldens(t *testing.T) {
	set := golden.Open(t, "prepared-update")
	history := goldenHistory(t)
	prior := seedPreparedPredecessor(t, history)
	store, err := prepared.OpenStore(historyDirectory(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	update := prepared.BoundUpdate{Target: preflight.Target{Engine: "docker", EndpointDigest: operation.Digest("endpoint"), QualifiedIdentityDigest: operation.Digest("daemon")}, Stack: "demo", NetworkID: strings.Repeat("d", 64),
		InputDigest: operation.Digest("input"), SelectionDigest: operation.Digest("selection"), Replacements: []prepared.Replacement{{Service: "web", ContainerName: "demo_web", OldID: strings.Repeat("c", 64), Image: "docker.io/library/alpine@sha256:" + strings.Repeat("a", 64), ImageID: "sha256:" + strings.Repeat("b", 64)}}}
	policy := preparedPolicy{target: update.Target, toolchain: operation.Digest("toolchain"), policy: operation.Digest("policy")}
	p := &preparedApplier{store: store, current: func() (preparedPolicy, error) { return policy, nil },
		capture: func(context.Context, string, string, operation.ManagedExpectation) (prepared.BoundUpdate, error) {
			return update, nil
		}}
	h := &applyEndpoint{history: history, slot: make(chan struct{}, 1), previewEndpoint: previewEndpoint{stages: stageGate(func(_ context.Context, _, _ string, use func(string) error) error {
		return use("/stage/compose.pkl")
	})}}
	review, err := p.prepare(context.Background(), h, goldenJournal, "demo", strings.Repeat("3", 32), strings.Repeat("a", 64), update.SelectionDigest, prior.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	// servePrepared writes exactly this encoding. The expiry is the clock, and
	// the candidate digest covers it.
	var out bytes.Buffer
	if err := json.NewEncoder(&out).Encode(review); err != nil {
		t.Fatal(err)
	}
	body := golden.Pin(out.Bytes(), "expiresAt", "2026-01-01T00:05:00Z")
	set.Check("review.json", golden.Pin(body, "candidateDigest", operation.Digest("candidate")))
}

// absentTarget is a plan source with nothing deployed.
type absentTarget struct{}

func (absentTarget) InspectConfig(context.Context, string) (*orchestrator.LiveConfig, error) {
	return nil, orchestrator.ErrNotFound
}
func (absentTarget) LocalImageID(context.Context, string) (string, error) { return "", nil }
func (absentTarget) ListStack(context.Context, string) ([]string, error)  { return nil, nil }

// goldenBrokerPreview is what a native broker review returns: the frozen
// preflight fixture and a plan from the real planner.
func goldenBrokerPreview(t *testing.T) (preflight.Result, *plan.Plan) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(golden.Root(t), "internal", "preflight", "testdata", "preview-up-create.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Stdout preflight.Result `json:"stdout"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	computed, err := plan.Compute(context.Background(), &config.DillConfig{Name: "demo", Engine: "docker", Services: map[string]*config.Service{"web": {Image: "example/web:1"}}}, absentTarget{}, "demo")
	if err != nil {
		t.Fatal(err)
	}
	return fixture.Stdout, computed
}

func TestBrokerGoldens(t *testing.T) {
	set := golden.Open(t, "broker")
	h, ref, _ := brokerFixture(t)
	h.history.journal = goldenJournal
	cfg := &config.DillConfig{Name: "demo", Engine: "docker", Secrets: []config.SecretRequirement{{Name: "password"}},
		Services: map[string]*config.Service{"web": {Image: "example/web:1", Secrets: []config.SecretGrant{{Name: "password", Target: "/run/secrets/password", UID: 1000, GID: 1000, Mode: 0o400}}}}}
	h.broker.requirements = func(_ context.Context, _, stack string) (brokersecret.Requirements, error) {
		return brokersecret.Describe(cfg, stack)
	}
	h.broker.engine = "docker"
	preview, computed := goldenBrokerPreview(t)
	h.broker.review = func(_ context.Context, _ string, got brokersecret.Reference) (brokerCLIReply, error) {
		return brokerCLIReply{Contract: brokersecret.Version, Reference: &got, Preview: &preview, Plan: computed}, nil
	}

	stage := strings.Repeat("1", 32)
	routes := authenticatedHTTPS(nil, nil, nil, h, "monitor", "deploy", httpsDeployGrants{"broker-requirements": true, "broker-prepare": true, "broker-retire": true, "broker-review": true, "broker-apply": true, "broker-status": true})
	call := func(name, method, path string, body []byte) {
		t.Helper()
		w := brokerRequest(routes, h.history, method, path, "deploy", body, true)
		if w.Code != 200 {
			t.Fatal(name, w.Code, w.Body.String())
		}
		set.Check(name+".json", golden.Pin(w.Body.Bytes(), "expiresAt", "2026-01-01T00:05:00Z"))
	}
	call("journal", "GET", "/v1/broker-secrets/journal", nil)
	call("requirements", "POST", "/v1/broker-secrets/requirements/"+stage, []byte(`{"stack":"demo","manifestSha256":"`+strings.TrimPrefix(ref.Scope.SourceDigest, "sha256:")+`"}`))

	item, err := brokersecret.NewItem("password", []byte("BROKER_SENTINEL"))
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := brokersecret.Encode(brokersecret.Envelope{Scope: ref.Scope, Items: []brokersecret.Item{item}})
	if err != nil {
		t.Fatal(err)
	}
	call("prepare", "POST", "/v1/broker-secrets/prepare/"+stage, envelope)

	reference, _ := json.Marshal(ref)
	call("review", "POST", "/v1/broker-secrets/review/"+stage, reference)

	request := brokerApplyRequest{Reference: ref, RequestID: strings.Repeat("2", 32), Confirm: "create", SelectionDigest: *preview.SelectionDigest}
	apply, _ := json.Marshal(request)
	call("apply-succeeded", "POST", "/v1/broker-secrets/apply/"+stage, apply)
	call("status-succeeded", "GET", "/v1/broker-secrets/operations/"+request.RequestID, nil)

	// Retirement needs the applied generation as its managed predecessor.
	retired := ref.Scope
	retired.Generation, retired.BindingRevision = strings.Repeat("f", 32), 2
	retirement := brokersecret.Retirement{Contract: brokersecret.RetirementVersion, Scope: retired, Previous: []brokersecret.Reference{ref}}
	encoded, err := brokersecret.EncodeRetirement(retirement)
	if err != nil {
		t.Fatal(err)
	}
	set.Check("retirement-request.json", encoded)
	h.broker.retire = func(context.Context, string, brokersecret.Retirement) (brokersecret.Review, error) {
		return brokersecret.Review{Handle: strings.Repeat("9", 32), Scope: retired, ExpiresAt: goldenSoon()}, nil
	}
	call("retirement-prepared", "POST", "/v1/broker-secrets/retire/"+stage, encoded)

	// A failed apply reports the child's fixed reason.
	failed, failedRef, _ := brokerFixture(t)
	failed.history.journal = goldenJournal
	failed.broker.apply = func(_ context.Context, _ string, _ brokersecret.Reference, _, id string, _ operation.ManagedExpectation) (deploymentStatus, []operation.ManagedResource) {
		return deploymentStatus{RequestID: id, Stack: "demo", State: "failed", Effects: "none", Errors: statusErrorsFrom([]operation.Error{{Code: "SECRET_UNAVAILABLE", Message: "Secret configuration or source unavailable."}})}, nil
	}
	request.Reference, request.SelectionDigest = failedRef, operation.Digest("broker selection")
	apply, _ = json.Marshal(request)
	w := brokerRequest(authenticatedHTTPS(nil, nil, nil, failed, "monitor", "deploy", httpsDeployGrants{"broker-apply": true}), failed.history, "POST", "/v1/broker-secrets/apply/"+stage, "deploy", apply, true)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	set.Check("apply-failed.json", w.Body.Bytes())

	inputs, err := brokersecret.EncodeInputs(map[string]string{"BRINE_VAR_DOMAIN": "example.test", "BRINE_VAR_REPLICAS": "2"})
	if err != nil {
		t.Fatal(err)
	}
	set.Check("inputs.json", inputs)

	set.Check("local-journal.json", goldenLocalBroker(t, "journal"))
	set.Check("local-journal-mismatch.json", goldenLocalBroker(t, "status", "--request-id", strings.Repeat("7", 32), "--journal-id", goldenJournal))
}

// goldenLocalBroker runs the no-listener adapter against a private history.
func goldenLocalBroker(t *testing.T, action string, extra ...string) []byte {
	t.Helper()
	dir := historyDirectory(t)
	socket, daemon := "/run/docker.sock", "synthetic-daemon"
	history, err := openDeploymentHistory(dir, brokersecret.Digest([]byte("dill-broker-local/1\x00"+socket+"\x00"+daemon)))
	if err != nil {
		t.Fatal(err)
	}
	history.dir.Close()
	args := append([]string{action, "--contract", brokersecret.Version, "--engine-socket", socket, "--daemon-id", daemon, "--coordination-state-dir", "/var/lib/dill/state", "--broker-store", "/run/dill/store", "--history-dir", dir, "--staging-root", "/var/lib/dill/stages", "--staging-catalog", "/var/lib/dill/catalog", "--pkl", "/usr/local/bin/pkl"}, extra...)
	var out bytes.Buffer
	LocalBroker(context.Background(), args, nil, &out)
	return golden.Pin(out.Bytes(), "journalId", goldenJournal)
}

func goldenSoon() time.Time { return time.Now().Add(time.Minute) }
