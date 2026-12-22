package agentcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/brokersecret"
	"github.com/umayr/brine/dill/internal/operation"
	"github.com/umayr/brine/dill/internal/preflight"
	"github.com/umayr/brine/dill/internal/prepared"
)

func failedChildResult(op, stack, engineSocket, qualified, effects string, errs []operation.Error) operation.Result {
	return operation.Result{Version: operation.Version, OperationID: "op_" + strings.Repeat("c", 32), Operation: op, Target: &operation.Target{Engine: "docker", EndpointDigest: operation.Digest(engineSocket), QualifiedIdentityDigest: qualified},
		Stack: stack, Outcome: "failed", Effects: effects, Resources: []operation.Resource{}, Errors: errs}
}

func runChild(t *testing.T, lifecycle string, expected operation.ManagedExpectation, result operation.Result, stderr string) deploymentStatus {
	t.Helper()
	raw, _ := json.Marshal(result)
	dir := t.TempDir()
	exe, entry := filepath.Join(dir, "child"), filepath.Join(dir, "compose.pkl")
	if err := os.WriteFile(entry, []byte("// synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\necho '" + stderr + "' >&2\n/bin/cat <<'RECEIPT'\n" + string(raw) + "\nRECEIPT\nexit 1\n"
	if err := os.WriteFile(exe, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	status, owned := cliApplyFor(lifecycle, exe, "/pkl", "/run/docker.sock", "daemon", "/state", nil)(context.Background(), entry, "demo", operation.Digest("selection"), strings.Repeat("e", 32), result.Target.QualifiedIdentityDigest, expected)
	if owned != nil {
		t.Fatal("failure released ownership")
	}
	return status
}

func TestEveryFailedApplyPathCarriesErrors(t *testing.T) {
	qualified := operation.Digest("qualified")
	owned := []operation.ManagedResource{{Kind: "container", Name: "demo-web", ID: strings.Repeat("a", 64)}, {Kind: "network", Name: "demo", ID: strings.Repeat("b", 64)}}
	errs := []operation.Error{{Code: "OPERATION_FAILED", Message: "Operation failed. Inspect the target before retrying if effects are uncertain."}}
	want := []statusError{{Code: "OPERATION_FAILED", Message: "Operation failed. Inspect the target before retrying if effects are uncertain."}}
	for _, tc := range []struct {
		name, lifecycle, op string
		expected            operation.ManagedExpectation
	}{
		{"create", "", "up", operation.ManagedExpectation{Mode: "create", Resources: []operation.ManagedResource{}}},
		{"update", "", "up", operation.ManagedExpectation{Mode: "update", Resources: owned}},
		{"remove", "", "down", operation.ManagedExpectation{Mode: "remove", Resources: owned}},
		{"stop", "stop", "stop", operation.ManagedExpectation{Mode: "update", Resources: owned}},
		{"start", "start", "start", operation.ManagedExpectation{Mode: "update", Resources: owned}},
		{"restart", "restart", "restart", operation.ManagedExpectation{Mode: "update", Resources: owned}},
	} {
		for _, effects := range []string{"none", "partial"} {
			t.Run(tc.name+"/"+effects, func(t *testing.T) {
				status := runChild(t, tc.lifecycle, tc.expected, failedChildResult(tc.op, "demo", "/run/docker.sock", qualified, effects, errs), "stderr must not be forwarded: /secret/path TOKEN=abc")
				if status.State != "failed" || status.Effects != effects || !reflect.DeepEqual(status.Errors, want) || !validDeploymentStatus(status) {
					t.Fatalf("status %+v", status)
				}
				raw, _ := json.Marshal(status)
				if bytes.Contains(raw, []byte("secret")) || bytes.Contains(raw, []byte("TOKEN")) {
					t.Fatalf("stderr leaked: %s", raw)
				}
			})
		}
	}
}

func TestBrokerFailedApplyCarriesErrors(t *testing.T) {
	_, ref, _ := brokerFixture(t)
	id := strings.Repeat("1", 32)
	result := operation.Result{Version: operation.Version, OperationID: "op_" + id, Operation: "up", Stack: "demo", Outcome: "failed", Effects: "none", Target: &operation.Target{Engine: "docker", EndpointDigest: ref.Scope.EndpointDigest, QualifiedIdentityDigest: ref.Scope.TargetDigest}, Resources: []operation.Resource{}, Errors: []operation.Error{{Code: "SECRET_UNAVAILABLE", Message: "Secret configuration or source unavailable."}}}
	reply := brokerCLIReply{Contract: brokersecret.Version, Reference: &ref, Operation: &result}
	got, owned := brokerScript(t, reply, "1").apply(context.Background(), filepath.Join(t.TempDir(), "main.pkl"), ref, operation.Digest("selection"), id, operation.ManagedExpectation{Mode: "create", Resources: []operation.ManagedResource{}})
	if got.State != "failed" || owned != nil || !reflect.DeepEqual(got.Errors, []statusError{{"SECRET_UNAVAILABLE", "Secret configuration or source unavailable."}}) {
		t.Fatalf("status %+v", got)
	}
}

func TestPreparedFailureCarriesErrors(t *testing.T) {
	pending := deploymentStatus{RequestID: strings.Repeat("a", 32), Stack: "demo", State: "pending", Effects: "unknown"}
	report := failedChildResult("up", "demo", "/run/docker.sock", operation.Digest("q"), "none", []operation.Error{{Code: "PREPARED_UPDATE_INCOMPLETE", Message: "Prepared update could not be confirmed; inspect the original request."}})
	update := prepared.BoundUpdate{Target: preflight.Target{Engine: report.Target.Engine, EndpointDigest: report.Target.EndpointDigest, QualifiedIdentityDigest: report.Target.QualifiedIdentityDigest}}
	status, _, ok := preparedReceipt(pending, update, &report)
	if !ok || status.State != "failed" || len(status.Errors) != 1 || status.Errors[0].Code != "PREPARED_UPDATE_INCOMPLETE" {
		t.Fatalf("status %+v ok=%v", status, ok)
	}
}

func TestStatusErrorsBoundsAndLeakage(t *testing.T) {
	var many []operation.Error
	for i := 0; i < 12; i++ {
		many = append(many, operation.Error{Code: "E" + strings.Repeat("X", i), Message: "m"})
	}
	if got := statusErrorsFrom(many); len(got) != 8 {
		t.Fatalf("kept %d entries", len(got))
	}
	for _, tc := range []struct {
		name string
		in   operation.Error
		want []statusError
	}{
		{"fixed", operation.Error{Code: "A_1", Message: "Fixed message (ok)."}, []statusError{{"A_1", "Fixed message (ok)."}}},
		{"long message keeps code only", operation.Error{Code: "A", Message: strings.Repeat("m", 201)}, []statusError{{"A", ""}}},
		{"max message kept", operation.Error{Code: "A", Message: strings.Repeat("m", 200)}, []statusError{{"A", strings.Repeat("m", 200)}}},
		{"path keeps code only", operation.Error{Code: "A", Message: "cannot open /home/user/.env"}, []statusError{{"A", ""}}},
		{"assignment keeps code only", operation.Error{Code: "A", Message: "TOKEN=abc"}, []statusError{{"A", ""}}},
		{"markup keeps code only", operation.Error{Code: "A", Message: "<script>"}, []statusError{{"A", ""}}},
		{"quote keeps code only", operation.Error{Code: "A", Message: `say "x"`}, []statusError{{"A", ""}}},
		{"newline keeps code only", operation.Error{Code: "A", Message: "a\nb"}, []statusError{{"A", ""}}},
		{"non-ascii keeps code only", operation.Error{Code: "A", Message: "café"}, []statusError{{"A", ""}}},
		{"lowercase code dropped", operation.Error{Code: "bad", Message: "m"}, nil},
		{"code with path dropped", operation.Error{Code: "A/B", Message: "m"}, nil},
		{"empty code dropped", operation.Error{Code: "", Message: "m"}, nil},
		{"long code dropped", operation.Error{Code: strings.Repeat("A", 65), Message: "m"}, nil},
		{"leading digit dropped", operation.Error{Code: "1A", Message: "m"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := statusErrorsFrom([]operation.Error{tc.in}); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %+v want %+v", got, tc.want)
			}
		})
	}
	worst := make([]operation.Error, 8)
	for i := range worst {
		worst[i] = operation.Error{Code: strings.Repeat("A", 64), Message: strings.Repeat("'", 200)}
	}
	raw, _ := json.Marshal(deploymentStatus{RequestID: strings.Repeat("a", 32), Action: "restart", Stack: strings.Repeat("s", 128), State: "failed", Effects: "partial", OperationID: "op_" + strings.Repeat("c", 32), Errors: statusErrorsFrom(worst)})
	if len(raw) > 3500 {
		t.Fatalf("worst-case status is %d bytes; Brine accepts 4096", len(raw))
	}
}

func TestStatusErrorsValidation(t *testing.T) {
	failed := deploymentStatus{RequestID: strings.Repeat("a", 32), Stack: "demo", State: "failed", Effects: "none"}
	if !validDeploymentStatus(failed) {
		t.Fatal("failed without errors must stay valid")
	}
	withErrors := failed
	withErrors.Errors = []statusError{{"A", "m"}}
	if !validDeploymentStatus(withErrors) {
		t.Fatal("failed with errors rejected")
	}
	for name, s := range map[string]deploymentStatus{
		"succeeded": {RequestID: failed.RequestID, Stack: "demo", State: "succeeded", Effects: "complete", OperationID: "op_" + strings.Repeat("c", 32), Errors: []statusError{{"A", "m"}}},
		"unknown":   {RequestID: failed.RequestID, Stack: "demo", State: "unknown", Effects: "unknown", Errors: []statusError{{"A", "m"}}},
		"pending":   {RequestID: failed.RequestID, Stack: "demo", State: "pending", Effects: "unknown", Errors: []statusError{{"A", "m"}}},
		"empty":     {RequestID: failed.RequestID, Stack: "demo", State: "failed", Effects: "none", Errors: []statusError{}},
		"bad code":  {RequestID: failed.RequestID, Stack: "demo", State: "failed", Effects: "none", Errors: []statusError{{"a", "m"}}},
		"bad text":  {RequestID: failed.RequestID, Stack: "demo", State: "failed", Effects: "none", Errors: []statusError{{"A", "/x"}}},
		"nine":      {RequestID: failed.RequestID, Stack: "demo", State: "failed", Effects: "none", Errors: make([]statusError, 9)},
	} {
		if validDeploymentStatus(s) {
			t.Fatalf("%s accepted", name)
		}
	}
}

// Non-failed responses must stay byte-identical to the pre-errors encoding.
func TestStatusJSONGoldenWithoutErrors(t *testing.T) {
	id, op := strings.Repeat("a", 32), "op_"+strings.Repeat("c", 32)
	for want, s := range map[string]deploymentStatus{
		`{"requestId":"` + id + `","stack":"demo","state":"succeeded","effects":"complete","operationId":"` + op + `"}`:     {RequestID: id, Stack: "demo", State: "succeeded", Effects: "complete", OperationID: op},
		`{"requestId":"` + id + `","stack":"demo","state":"pending","effects":"unknown"}`:                                   {RequestID: id, Stack: "demo", State: "pending", Effects: "unknown"},
		`{"requestId":"` + id + `","action":"stop","stack":"demo","state":"unknown","effects":"unknown"}`:                   {RequestID: id, Action: "stop", Stack: "demo", State: "unknown", Effects: "unknown"},
		`{"requestId":"` + id + `","stack":"demo","state":"not-admitted","effects":"none"}`:                                 {RequestID: id, Stack: "demo", State: "not-admitted", Effects: "none"},
		`{"requestId":"` + id + `","stack":"demo","state":"failed","effects":"none"}`:                                       {RequestID: id, Stack: "demo", State: "failed", Effects: "none"},
		`{"requestId":"` + id + `","stack":"demo","state":"failed","effects":"none","errors":[{"code":"A","message":"m"}]}`: {RequestID: id, Stack: "demo", State: "failed", Effects: "none", Errors: []statusError{{"A", "m"}}},
	} {
		if got, _ := json.Marshal(s); string(got) != want {
			t.Fatalf("got %s want %s", got, want)
		}
	}
}

// An old journal row has no errors key. It must read, validate and re-encode to
// the same bytes, and its correlation output must not change when a failed row
// also carries errors.
func TestJournalCompatibilityWithErrors(t *testing.T) {
	old := journalStatusRow(1, "demo", "create", "failed", "partial")
	old.StageID, old.Manifest = strings.Repeat("b", 32), correlationTestDigest
	oldRaw := journalStatusFixture(t, 2, []deploymentRecord{old})
	if bytes.Contains(oldRaw, []byte(`"errors"`)) {
		t.Fatal("old encoding gained an errors key")
	}
	dir := historyDirectory(t)
	path := writeJournalStatusFixture(t, dir, oldRaw)
	h, err := openDeploymentHistory(dir, operation.Digest("test target"))
	if err != nil {
		t.Fatal(err)
	}
	got, ok := h.status(old.RequestID)
	h.dir.Close()
	if !ok || got.State != "failed" || got.Errors != nil {
		t.Fatalf("old row read as %+v", got)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(after, oldRaw) {
		t.Fatal("opening an old journal rewrote it")
	}

	withErrors := old
	withErrors.Errors = []statusError{{"OPERATION_FAILED", "Operation failed."}}
	newRaw := journalStatusFixture(t, 2, []deploymentRecord{withErrors})
	dir = historyDirectory(t)
	writeJournalStatusFixture(t, dir, newRaw)
	h, err = openDeploymentHistory(dir, operation.Digest("test target"))
	if err != nil {
		t.Fatalf("journal with errors unreadable: %v", err)
	}
	got, ok = h.status(withErrors.RequestID)
	h.dir.Close()
	if !ok || !reflect.DeepEqual(got.Errors, withErrors.Errors) {
		t.Fatalf("persisted errors lost: %+v", got)
	}

	var a, b deploymentHistoryFile
	for raw, file := range map[*[]byte]*deploymentHistoryFile{&oldRaw: &a, &newRaw: &b} {
		if err := json.Unmarshal(*raw, file); err != nil {
			t.Fatal(err)
		}
	}
	ca, errA := projectDeploymentCorrelation(a, a.Journal, old.RequestID)
	cb, errB := projectDeploymentCorrelation(b, b.Journal, old.RequestID)
	ja, _ := json.Marshal(ca)
	jb, _ := json.Marshal(cb)
	if errA != nil || errB != nil || !bytes.Equal(ja, jb) {
		t.Fatalf("correlation changed: %s vs %s (%v %v)", ja, jb, errA, errB)
	}
	if bytes.Contains(jb, []byte("OPERATION_FAILED")) {
		t.Fatal("errors leaked into correlation")
	}
}

func TestFinishPersistsErrors(t *testing.T) {
	dir := historyDirectory(t)
	target := operation.Digest("test engine")
	h, err := openDeploymentHistory(dir, target)
	if err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("7", 32)
	row := deploymentRecord{deploymentStatus: deploymentStatus{RequestID: id, Stack: "demo", State: "pending", Effects: "unknown"}, Mode: "create", StageID: strings.Repeat("1", 32), Manifest: strings.Repeat("4", 64)}
	if err := h.reserve(row, ""); err != nil {
		t.Fatal(err)
	}
	done := deploymentStatus{RequestID: id, Stack: "demo", State: "failed", Effects: "partial", OperationID: "op_" + strings.Repeat("c", 32), Errors: []statusError{{"OPERATION_FAILED", "Operation failed."}}}
	if err := h.finish(done, nil); err != nil {
		t.Fatal(err)
	}
	h.dir.Close()
	h, err = openDeploymentHistory(dir, target)
	if err != nil {
		t.Fatal(err)
	}
	defer h.dir.Close()
	if got, ok := h.status(id); !ok || !reflect.DeepEqual(got, done) {
		t.Fatalf("lookup after restart: %+v", got)
	}
	if err := h.finish(deploymentStatus{RequestID: id, Stack: "demo", State: "succeeded", Effects: "complete", OperationID: done.OperationID, Errors: done.Errors}, nil); err == nil {
		t.Fatal("errors accepted on a non-failed state")
	}
}
