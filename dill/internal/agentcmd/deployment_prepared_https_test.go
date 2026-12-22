package agentcmd

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/operation"
	"github.com/umayr/brine/dill/internal/preflight"
	"github.com/umayr/brine/dill/internal/prepared"
)

func TestPreparedHTTPSRequiresSeparateGrantsAndExactJournal(t *testing.T) {
	history, err := openDeploymentHistory(historyDirectory(t), operation.Digest("prepared HTTPS"))
	if err != nil {
		t.Fatal(err)
	}
	defer history.dir.Close()
	prior := seedPreparedPredecessor(t, history)
	store, err := prepared.OpenStore(historyDirectory(t))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	update := prepared.BoundUpdate{Target: preflight.Target{Engine: "docker", EndpointDigest: operation.Digest("endpoint"), QualifiedIdentityDigest: operation.Digest("daemon")}, Stack: "demo", NetworkID: strings.Repeat("d", 64),
		InputDigest: operation.Digest("input"), SelectionDigest: operation.Digest("selection"), Replacements: []prepared.Replacement{{Service: "web", ContainerName: "demo_web", OldID: strings.Repeat("c", 64), Image: "docker.io/library/alpine@sha256:" + strings.Repeat("a", 64), ImageID: "sha256:" + strings.Repeat("b", 64)}}}
	policy := preparedPolicy{target: update.Target, toolchain: operation.Digest("toolchain"), policy: operation.Digest("policy")}
	var captures, executions int
	p := &preparedApplier{store: store, current: func() (preparedPolicy, error) { return policy, nil }, capture: func(context.Context, string, string, operation.ManagedExpectation) (prepared.BoundUpdate, error) {
		captures++
		return update, nil
	},
		execute: func(_, _ context.Context, _, _, _ string, _ prepared.BoundUpdate, _ operation.ManagedExpectation, admit func() error) (*operation.Result, error) {
			if err := admit(); err != nil {
				return nil, err
			}
			executions++
			return nil, errors.New("synthetic unknown outcome")
		}}
	endpoint := &applyEndpoint{history: history, slot: make(chan struct{}, 1), previewEndpoint: previewEndpoint{stages: stageGate(func(_ context.Context, _, _ string, use func(string) error) error {
		return use("/synthetic/compose.pkl")
	})}}
	monitor := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("prepared request reached monitor backend") })
	preview := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("prepared request fell back to preview") })
	check := func(grants httpsDeployGrants, method, path, token, body string, journals ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "https://agent"+path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		for _, journal := range journals {
			r.Header.Add(journalHeader, journal)
		}
		w := httptest.NewRecorder()
		authenticatedHTTPS(monitor, nil, preview, endpoint, "monitor", "deploy", grants).ServeHTTP(w, r)
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("prepared response was cacheable")
		}
		return w
	}
	both := httpsDeployGrants{"candidate-prepare": true, "candidate-apply": true, "status": true}
	prepareBody := `{"stack":"demo","stageId":"` + strings.Repeat("3", 32) + `","manifestSha256":"` + strings.Repeat("a", 64) + `","selectionDigest":"` + update.SelectionDigest + `","priorRequestId":"` + prior.RequestID + `"}`
	journal := history.journal
	if w := check(both, "GET", "/v1/capabilities", "monitor", ""); w.Code != 200 || strings.Contains(w.Body.String(), "candidate-") {
		t.Fatal("disabled backend advertised prepared routes", w.Code)
	}
	if w := check(both, "POST", preparedCandidatesPath, "deploy", prepareBody, journal); w.Code != 404 {
		t.Fatal("disabled prepared route accepted", w.Code)
	}
	endpoint.prepared = p
	if w := check(httpsDeployGrants{"candidate-prepare": true}, "GET", "/v1/capabilities", "monitor", ""); w.Code != 200 || !strings.Contains(w.Body.String(), "candidate-prepare") || strings.Contains(w.Body.String(), "candidate-apply") {
		t.Fatal("prepared capabilities conflated grants", w.Code, w.Body.String())
	}
	for _, tt := range []struct {
		grants                    httpsDeployGrants
		method, path, token, body string
		journals                  []string
		want                      int
	}{
		{both, "POST", preparedCandidatesPath, "monitor", prepareBody, []string{journal}, 403},
		{both, "POST", preparedCandidatesPath, "invalid", prepareBody, []string{journal}, 401},
		{httpsDeployGrants{"preview": true}, "POST", preparedCandidatesPath, "deploy", prepareBody, []string{journal}, 403},
		{both, "POST", preparedCandidatesPath, "deploy", prepareBody, nil, 409},
		{both, "POST", preparedCandidatesPath, "deploy", prepareBody, []string{journal, journal}, 409},
		{both, "POST", preparedCandidatesPath, "deploy", prepareBody, []string{strings.Repeat("f", 32)}, 409},
		{both, "GET", preparedCandidatesPath, "deploy", prepareBody, []string{journal}, 404},
		{both, "POST", preparedCandidatesPath + "?extra=1", "deploy", prepareBody, []string{journal}, 400},
		{both, "POST", preparedCandidatesPath, "deploy", prepareBody + "{}", []string{journal}, 400},
		{httpsDeployGrants{"checked-apply": true}, "POST", preparedApplyPath, "deploy", "{}", []string{journal}, 403},
		{httpsDeployGrants{"candidate-prepare": true}, "POST", preparedApplyPath, "deploy", "{}", []string{journal}, 403},
		{both, "POST", "/v1/deploy/checked-apply", "deploy", "{}", []string{journal}, 403},
	} {
		if w := check(tt.grants, tt.method, tt.path, tt.token, tt.body, tt.journals...); w.Code != tt.want {
			t.Fatalf("%s %s: %d want %d", tt.method, tt.path, w.Code, tt.want)
		}
	}
	if captures != 0 || executions != 0 {
		t.Fatal("denial ran capture or apply")
	}
	w := check(both, "POST", preparedCandidatesPath, "deploy", prepareBody, journal)
	var review candidateReview
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &review) != nil || !preflight.ValidDigest(review.CandidateDigest) || captures != 1 {
		t.Fatal("failed prepared review", w.Code, w.Body.String())
	}
	id := strings.Repeat("4", 32)
	applyBody := `{"candidateDigest":"` + review.CandidateDigest + `","requestId":"` + id + `","confirm":"apply-reviewed-candidate"}`
	if w = check(both, "POST", preparedApplyPath, "deploy", strings.Replace(applyBody, "apply-reviewed-candidate", "update", 1), journal); w.Code != 400 {
		t.Fatal("invalid confirmation accepted", w.Code)
	}
	if w = check(both, "POST", preparedApplyPath, "deploy", applyBody, journal); w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"unknown"`) || executions != 1 {
		t.Fatal("lost original uncertain outcome", w.Code, w.Body.String())
	}
	path := "/v1/deploy/operations/" + id
	if w = check(both, "GET", path, "deploy", ""); w.Code != 409 {
		t.Fatal("prepared outcome did not require the journal", w.Code)
	}
	if w = check(both, "GET", path, "deploy", "", journal); w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"unknown"`) || executions != 1 {
		t.Fatal("exact lookup lost unresolved status or replayed it", w.Code)
	}
	history.mu.Lock()
	history.poisoned = true // model an uncertain commit; cache cannot prove absence
	history.mu.Unlock()
	if w = check(both, "GET", "/v1/deploy/operations/"+strings.Repeat("9", 32), "deploy", "", journal); w.Code != 503 {
		t.Fatal("uncertain journal claimed definitive absence", w.Code)
	}
	if w = check(both, "POST", preparedApplyPath, "deploy", applyBody, journal); w.Code != 503 || executions != 1 {
		t.Fatal("poisoned journal allowed another write", w.Code)
	}
}
