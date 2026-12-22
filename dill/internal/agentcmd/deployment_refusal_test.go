package agentcmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/operation"
	"github.com/umayr/brine/dill/internal/preflight"
)

type refusalBody struct {
	Refused *deploymentRefusal `json:"refused"`
}

func decodeRefusal(t *testing.T, w *httptest.ResponseRecorder) *deploymentRefusal {
	t.Helper()
	if w.Code != 409 {
		t.Fatalf("status %d", w.Code)
	}
	if !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		return nil
	}
	var b refusalBody
	if json.Unmarshal(w.Body.Bytes(), &b) != nil {
		return nil
	}
	return b.Refused
}

func wantRefusal(t *testing.T, w *httptest.ResponseRecorder, code string) {
	t.Helper()
	r := decodeRefusal(t, w)
	if r == nil || r.Code != code || r.Effects != "none" || r.Message != refusalMessages[code] {
		t.Fatalf("want %s, got %d %q", code, w.Code, w.Body.String())
	}
}

func wantUncoded(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	if r := decodeRefusal(t, w); r != nil || strings.Contains(w.Body.String(), "refused") {
		t.Fatalf("ambiguous refusal carried a code: %q", w.Body.String())
	}
}

func TestApplyCodedRefusalsAreNotAdmitted(t *testing.T) {
	history, err := openDeploymentHistory(historyDirectory(t), operation.Digest("refusal engine"))
	if err != nil {
		t.Fatal(err)
	}
	defer history.dir.Close()
	stage, manifest := strings.Repeat("1", 32), strings.Repeat("4", 64)
	selection := "sha256:" + strings.Repeat("a", 64)
	applies, reserveGate := 0, false
	var previewErr error
	live := selection
	h := &applyEndpoint{
		previewEndpoint: previewEndpoint{
			stages: stageGate(func(_ context.Context, _, _ string, use func(string) error) error {
				if reserveGate {
					return errors.New("synthetic stage failure")
				}
				return use("/stages/sample/main.pkl")
			}),
			preview: func(context.Context, string, string) (preflight.Result, error) {
				if previewErr != nil {
					return preflight.Result{}, previewErr
				}
				return preflight.Result{Target: &preflight.Target{}, SelectionDigest: &live, Resources: []preflight.Resource{{Presence: "absent"}}}, nil
			},
		},
		history: history,
		apply: func(_ context.Context, _, stack, _, request, _ string, _ operation.ManagedExpectation) (deploymentStatus, []operation.ManagedResource) {
			applies++
			return deploymentStatus{RequestID: request, Stack: stack, State: "succeeded", Effects: "complete", OperationID: "op_" + request}, nil
		},
		slot: make(chan struct{}, 1),
	}
	routes := authenticatedHTTPS(nil, nil, nil, h, "synthetic-monitor", "tok", httpsDeployGrants{"apply": true, "journal-apply": true})
	post := func(path, id, confirm string) *httptest.ResponseRecorder {
		doc := fmt.Sprintf(`{"stageId":%q,"manifestSha256":%q,"stack":"demo","selectionDigest":%q,"requestId":%q,"confirm":%q}`, stage, manifest, selection, id, confirm)
		r := httptest.NewRequest("POST", "https://agent"+path, strings.NewReader(doc))
		r.Header.Set("Authorization", "Bearer tok")
		r.Header.Set("Content-Type", "application/json")
		if path == "/v1/deploy/journal-apply" {
			r.Header.Set(journalHeader, history.journal)
		}
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, r)
		return w
	}
	noTrace := func(id string) {
		t.Helper()
		if _, exists := history.status(id); exists {
			t.Fatal("refusal recorded a journal row")
		}
		if applies != 0 {
			t.Fatal("refusal reached the engine")
		}
	}
	for _, path := range []string{"/v1/deploy/apply", "/v1/deploy/journal-apply"} {
		id := strings.Repeat(map[string]string{"/v1/deploy/apply": "5", "/v1/deploy/journal-apply": "6"}[path], 32)
		live = "sha256:" + strings.Repeat("b", 64)
		wantRefusal(t, post(path, id, "create"), "STALE_REVIEW")
		noTrace(id)
		live, previewErr = selection, errors.New("synthetic engine failure")
		wantRefusal(t, post(path, id, "create"), "REVIEW_UNAVAILABLE")
		noTrace(id)
		previewErr = nil
		wantRefusal(t, post(path, id, "update"), "NOT_ELIGIBLE")
		noTrace(id)
		h.slot <- struct{}{}
		wantUncoded(t, post(path, id, "create"))
		<-h.slot
		noTrace(id)
		// Failure after the review passed is no longer provably pre-admission.
		reserveGate = false
		h.stages = stageGate(func(_ context.Context, _, _ string, use func(string) error) error {
			if reserveGate {
				return errors.New("synthetic stage failure")
			}
			reserveGate = true
			return use("/stages/sample/main.pkl")
		})
		wantUncoded(t, post(path, id, "create"))
		h.stages = stageGate(func(_ context.Context, _, _ string, use func(string) error) error {
			return use("/stages/sample/main.pkl")
		})
		if applies != 0 {
			t.Fatal("engine reached")
		}
	}
	// A recorded request ID is ambiguous: uncoded.
	id := strings.Repeat("7", 32)
	if w := post("/v1/deploy/apply", id, "create"); w.Code != 200 || applies != 1 {
		t.Fatal(w.Code, w.Body.String())
	}
	wantUncoded(t, post("/v1/deploy/apply", id, "create"))
	// Journal mismatch stays uncoded.
	r := httptest.NewRequest("POST", "https://agent/v1/deploy/journal-apply", strings.NewReader("{}"))
	r.Header.Set("Authorization", "Bearer tok")
	w := httptest.NewRecorder()
	routes.ServeHTTP(w, r)
	wantUncoded(t, w)
}

func TestLifecycleCodedRefusalsAreNotAdmitted(t *testing.T) {
	for _, action := range []string{"start", "stop", "restart"} {
		t.Run(action, func(t *testing.T) { lifecycleRefusals(t, action) })
	}
}

func lifecycleRefusals(t *testing.T, action string) {
	history, e := openDeploymentHistory(historyDirectory(t), operation.Digest("target"))
	if e != nil {
		t.Fatal(e)
	}
	defer history.dir.Close()
	previous, id := strings.Repeat("1", 32), strings.Repeat("2", 32)
	owned := []operation.ManagedResource{{Kind: "container", Name: "demo-web", ID: strings.Repeat("a", 64)}, {Kind: "network", Name: "demo", ID: strings.Repeat("b", 64)}}
	history.reserve(deploymentRecord{deploymentStatus: deploymentStatus{RequestID: previous, Stack: "demo", State: "pending", Effects: "unknown"}, Mode: "create", StageID: previous, Manifest: strings.Repeat("a", 64)}, "")
	if e = history.finish(deploymentStatus{RequestID: previous, Stack: "demo", State: "succeeded", Effects: "complete", OperationID: "op_" + previous}, owned); e != nil {
		t.Fatal(e)
	}
	selection := "sha256:" + strings.Repeat("c", 64)
	live := selection
	resources := []preflight.Resource{}
	for _, r := range owned {
		resources = append(resources, preflight.Resource{Kind: r.Kind, Name: r.Name, Identity: r.ID, IdentityKind: "immutable-id", Presence: "present"})
	}
	var previewErr error
	calls := 0
	endpoint := &applyEndpoint{previewEndpoint: previewEndpoint{stages: stageGate(func(_ context.Context, _, _ string, f func(string) error) error { return f("/retained/main.pkl") })},
		history: history, slot: make(chan struct{}, 1),
		lifecyclePreview: map[string]func(context.Context, string, string) (preflight.Result, error){action: func(context.Context, string, string) (preflight.Result, error) {
			return preflight.Result{Operation: action, Target: &preflight.Target{}, SelectionDigest: &live, Resources: resources}, previewErr
		}},
		lifecycleApply: map[string]func(context.Context, string, string, string, string, string, operation.ManagedExpectation) (deploymentStatus, []operation.ManagedResource){action: func(context.Context, string, string, string, string, string, operation.ManagedExpectation) (deploymentStatus, []operation.ManagedResource) {
			calls++
			return deploymentStatus{}, nil
		}}}
	handler := authenticatedHTTPS(nil, nil, nil, endpoint, "monitor", "deployer", httpsDeployGrants{action: true})
	post := func(reqID, prior string) *httptest.ResponseRecorder {
		body := fmt.Sprintf(`{"stack":"demo","selectionDigest":%q,"requestId":%q,"priorRequestId":%q,"confirm":%q}`, selection, reqID, prior, action)
		r := httptest.NewRequest("POST", "https://target/v1/deploy/"+action, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer deployer")
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(journalHeader, history.journal)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	check := func() {
		t.Helper()
		if _, exists := history.status(id); exists || calls != 0 {
			t.Fatal("refusal recorded a row or reached the engine")
		}
	}
	live = "sha256:" + strings.Repeat("d", 64)
	wantRefusal(t, post(id, previous), "STALE_REVIEW")
	check()
	live, previewErr = selection, errors.New("synthetic")
	wantRefusal(t, post(id, previous), "REVIEW_UNAVAILABLE")
	check()
	previewErr = nil
	endpoint.slot <- struct{}{}
	wantUncoded(t, post(id, previous))
	<-endpoint.slot
	check()
	// Wrong prior request and other pre-checks are not coded.
	wantUncoded(t, post(id, strings.Repeat("9", 32)))
	check()
}

func TestRemoveCodedRefusalsAreNotAdmitted(t *testing.T) {
	history, e := openDeploymentHistory(historyDirectory(t), operation.Digest("target"))
	if e != nil {
		t.Fatal(e)
	}
	defer history.dir.Close()
	previous, id := strings.Repeat("1", 32), strings.Repeat("2", 32)
	owned := []operation.ManagedResource{{Kind: "container", Name: "demo-web", ID: strings.Repeat("a", 64)}, {Kind: "network", Name: "demo", ID: strings.Repeat("b", 64)}}
	history.reserve(deploymentRecord{deploymentStatus: deploymentStatus{RequestID: previous, Stack: "demo", State: "pending", Effects: "unknown"}, Mode: "create", StageID: previous, Manifest: strings.Repeat("a", 64)}, "")
	if e = history.finish(deploymentStatus{RequestID: previous, Stack: "demo", State: "succeeded", Effects: "complete", OperationID: "op_" + previous}, owned); e != nil {
		t.Fatal(e)
	}
	selection := "sha256:" + strings.Repeat("c", 64)
	live := selection
	resources := []preflight.Resource{}
	for _, r := range owned {
		resources = append(resources, preflight.Resource{Kind: r.Kind, Name: r.Name, Identity: r.ID, IdentityKind: "immutable-id", Presence: "present"})
	}
	var previewErr error
	stageCalls, applies := 0, 0
	failSecondStage := false
	endpoint := &applyEndpoint{
		previewEndpoint: previewEndpoint{stages: stageGate(func(_ context.Context, _, _ string, f func(string) error) error {
			stageCalls++
			if failSecondStage && stageCalls%2 == 0 {
				return errors.New("synthetic stage failure")
			}
			return f("/retained/main.pkl")
		})},
		history: history, slot: make(chan struct{}, 1),
		down: func(context.Context, string, string) (preflight.Result, error) {
			return preflight.Result{Target: &preflight.Target{}, SelectionDigest: &live, Resources: resources}, previewErr
		},
		apply: func(_ context.Context, _, stack, _, request, _ string, _ operation.ManagedExpectation) (deploymentStatus, []operation.ManagedResource) {
			applies++
			return deploymentStatus{RequestID: request, Stack: stack, State: "succeeded", Effects: "complete", OperationID: "op_" + request}, nil
		},
	}
	handler := authenticatedHTTPS(nil, nil, nil, endpoint, "monitor", "deployer", httpsDeployGrants{"remove": true})
	post := func(stack, prior string) *httptest.ResponseRecorder {
		body := fmt.Sprintf(`{"stack":%q,"selectionDigest":%q,"requestId":%q,"priorRequestId":%q,"confirm":"remove"}`, stack, selection, id, prior)
		r := httptest.NewRequest("POST", "https://target/v1/deploy/remove", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer deployer")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	check := func() {
		t.Helper()
		if _, exists := history.status(id); exists || applies != 0 {
			t.Fatal("refusal recorded a row or reached the executor")
		}
	}
	live = "sha256:" + strings.Repeat("d", 64)
	wantRefusal(t, post("demo", previous), "STALE_REVIEW")
	check()
	live, previewErr = selection, errors.New("synthetic")
	wantRefusal(t, post("demo", previous), "REVIEW_UNAVAILABLE")
	check()
	previewErr = nil
	endpoint.slot <- struct{}{}
	wantUncoded(t, post("demo", previous))
	<-endpoint.slot
	check()
	// A prior request ID that is not the stack's current one is a stale review.
	wantRefusal(t, post("demo", strings.Repeat("9", 32)), "STALE_REVIEW")
	check()
	// An unmanaged stack is not eligible for removal.
	wantRefusal(t, post("other", previous), "NOT_ELIGIBLE")
	check()
	// A failure after the review passed is not provably pre-admission.
	stageCalls, failSecondStage = 0, true
	wantUncoded(t, post("demo", previous))
	check()
	failSecondStage = false
	// An invalid prior request ID is rejected before the route and carries no code.
	if w := post("demo", "bad"); w.Code != 400 || strings.Contains(w.Body.String(), "refused") {
		t.Fatal(w.Code, w.Body.String())
	}
	check()
}

// A same-ID retry must never be told "nothing was started" while the slot is
// busy: the first request may be admitted, finished or still running detached.
func TestBusyIsNeverCodedForSameRequestID(t *testing.T) {
	history, err := openDeploymentHistory(historyDirectory(t), operation.Digest("busy engine"))
	if err != nil {
		t.Fatal(err)
	}
	defer history.dir.Close()
	stage, manifest := strings.Repeat("1", 32), strings.Repeat("4", 64)
	selection := "sha256:" + strings.Repeat("a", 64)
	id := strings.Repeat("3", 32)
	entered, release := make(chan struct{}), make(chan struct{})
	h := &applyEndpoint{
		previewEndpoint: previewEndpoint{
			stages: stageGate(func(_ context.Context, _, _ string, use func(string) error) error {
				return use("/stages/sample/main.pkl")
			}),
			preview: func(context.Context, string, string) (preflight.Result, error) {
				return preflight.Result{Target: &preflight.Target{}, SelectionDigest: &selection, Resources: []preflight.Resource{{Presence: "absent"}}}, nil
			},
		},
		history: history,
		apply: func(_ context.Context, _, stack, _, request, _ string, _ operation.ManagedExpectation) (deploymentStatus, []operation.ManagedResource) {
			close(entered)
			<-release
			return deploymentStatus{RequestID: request, Stack: stack, State: "succeeded", Effects: "complete", OperationID: "op_" + request}, nil
		},
		slot: make(chan struct{}, 1),
	}
	routes := authenticatedHTTPS(nil, nil, nil, h, "synthetic-monitor", "tok", httpsDeployGrants{"apply": true})
	post := func() *httptest.ResponseRecorder {
		doc := fmt.Sprintf(`{"stageId":%q,"manifestSha256":%q,"stack":"demo","selectionDigest":%q,"requestId":%q,"confirm":"create"}`, stage, manifest, selection, id)
		r := httptest.NewRequest("POST", "https://agent/v1/deploy/apply", strings.NewReader(doc))
		r.Header.Set("Authorization", "Bearer tok")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, r)
		return w
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- post() }()
	<-entered
	// Same ID in flight and holding the slot.
	wantUncoded(t, post())
	close(release)
	if w := <-done; w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	// Same ID already recorded while the slot is also full.
	h.slot <- struct{}{}
	wantUncoded(t, post())
	<-h.slot
}

func TestCheckedApplyCodedRefusalsAreNotAdmitted(t *testing.T) {
	history, e := openDeploymentHistory(historyDirectory(t), operation.Digest("target"))
	if e != nil {
		t.Fatal(e)
	}
	defer history.dir.Close()
	previous, id := strings.Repeat("1", 32), strings.Repeat("2", 32)
	stage, manifest := strings.Repeat("3", 32), strings.Repeat("4", 64)
	owned := []operation.ManagedResource{{Kind: "container", Name: "demo-web", ID: strings.Repeat("a", 64)}, {Kind: "network", Name: "demo", ID: strings.Repeat("b", 64)}}
	history.reserve(deploymentRecord{deploymentStatus: deploymentStatus{RequestID: previous, Stack: "demo", State: "pending", Effects: "unknown"}, Mode: "create", StageID: previous, Manifest: strings.Repeat("a", 64)}, "")
	if e = history.finish(deploymentStatus{RequestID: previous, Stack: "demo", State: "succeeded", Effects: "complete", OperationID: "op_" + previous}, owned); e != nil {
		t.Fatal(e)
	}
	selection := "sha256:" + strings.Repeat("c", 64)
	live := selection
	resources := []preflight.Resource{}
	for _, r := range owned {
		resources = append(resources, preflight.Resource{Kind: r.Kind, Name: r.Name, Identity: r.ID, IdentityKind: "immutable-id", Presence: "present"})
	}
	var previewErr error
	applies := 0
	endpoint := &applyEndpoint{
		previewEndpoint: previewEndpoint{
			stages: stageGate(func(_ context.Context, _, _ string, f func(string) error) error { return f("/stage/main.pkl") }),
			preview: func(context.Context, string, string) (preflight.Result, error) {
				return preflight.Result{Target: &preflight.Target{}, SelectionDigest: &live, Resources: resources}, previewErr
			},
		},
		history: history, slot: make(chan struct{}, 1),
		apply: func(_ context.Context, _, stack, _, request, _ string, _ operation.ManagedExpectation) (deploymentStatus, []operation.ManagedResource) {
			applies++
			return deploymentStatus{RequestID: request, Stack: stack, State: "succeeded", Effects: "complete", OperationID: "op_" + request}, nil
		},
	}
	handler := authenticatedHTTPS(nil, nil, nil, endpoint, "monitor", "deployer", httpsDeployGrants{"checked-apply": true})
	post := func(prior, confirm string) *httptest.ResponseRecorder {
		body := fmt.Sprintf(`{"stageId":%q,"manifestSha256":%q,"stack":"demo","selectionDigest":%q,"requestId":%q,"confirm":%q,"priorRequestId":%q}`, stage, manifest, selection, id, confirm, prior)
		r := httptest.NewRequest("POST", "https://target/v1/deploy/checked-apply", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer deployer")
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(journalHeader, history.journal)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	check := func() {
		t.Helper()
		if _, exists := history.status(id); exists || applies != 0 {
			t.Fatal("refusal recorded a row or reached the executor")
		}
	}
	live = "sha256:" + strings.Repeat("d", 64)
	wantRefusal(t, post(previous, "update"), "STALE_REVIEW")
	check()
	live, previewErr = selection, errors.New("synthetic")
	wantRefusal(t, post(previous, "update"), "REVIEW_UNAVAILABLE")
	check()
	previewErr = nil
	wantRefusal(t, post(strings.Repeat("9", 32), "update"), "STALE_REVIEW")
	check()
	// A recorded request ID is ambiguous: uncoded.
	if w := post(previous, "update"); w.Code != 200 || applies != 1 {
		t.Fatal(w.Code, w.Body.String())
	}
	wantUncoded(t, post(previous, "update"))
}
