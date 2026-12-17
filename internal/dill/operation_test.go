package dill

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/dill/dilltest"
)

type operationFixture struct {
	Exit     int             `json:"expectedExit"`
	Expected json.RawMessage `json:"expected"`
}

func operationGoldens(t *testing.T) map[string]operationFixture {
	t.Helper()
	out := map[string]operationFixture{}
	for name, raw := range goldenFiles(t, "operation") {
		if name == "manifest.json" {
			continue
		}
		var f operationFixture
		if err := json.Unmarshal(raw, &f); err != nil || f.Expected == nil {
			t.Fatal(name, "no expected result", err)
		}
		out[name] = f
	}
	return out
}

// Every outcome and effects pair Dill publishes decodes, keeps its reported
// values and means what Dill said.
func TestGoldenOperationResultsDecode(t *testing.T) {
	want := map[string]struct{ operation, outcome, effects string }{
		"success.json":                    {"validate", "succeeded", "none"},
		"failure.json":                    {"validate", "failed", "none"},
		"unsupported-version.json":        {"validate", "invalid_input", "none"},
		"unsupported-operation.json":      {"", "invalid_input", "none"},
		"plan-changes.json":               {"plan", "changes", "none"},
		"invalid-config.json":             {"validate", "invalid_input", "none"},
		"cancelled-deadline.json":         {"validate", "cancelled", "none"},
		"cancelled-declined.json":         {"rm", "cancelled", "none"},
		"cancelled-during-readiness.json": {"up", "cancelled", "partial"},
		"readiness-failure.json":          {"up", "failed", "partial"},
		"stop-partial-unknown.json":       {"stop", "unknown", "unknown"},
		"qualified-success.json":          {"stop", "succeeded", "complete"},
		"qualified-cleanup-failure.json":  {"stop", "succeeded", "complete"},
	}
	fixtures := operationGoldens(t)
	for name := range want {
		if _, ok := fixtures[name]; !ok {
			t.Error(name, "missing")
		}
	}
	for name, f := range fixtures {
		w, ok := want[name]
		if !ok {
			t.Error(name, "has no expectation: decode it here or say why Brine does not")
			continue
		}
		got, err := DecodeOperationResult(f.Expected)
		if err != nil {
			t.Error(name, err)
			continue
		}
		if got.Operation != w.operation || got.Outcome != w.outcome || got.Effects != w.effects {
			t.Error(name, "interpreted as", got.Operation, got.Outcome, got.Effects)
		}
		encoded, err := json.Marshal(got)
		var reported, kept any
		if err != nil || json.Unmarshal(f.Expected, &reported) != nil || json.Unmarshal(encoded, &kept) != nil || !reflect.DeepEqual(reported, kept) {
			t.Error(name, "reported values changed", err)
		}
		// With a trailing newline, as Dill writes it.
		if _, err = DecodeOperationResult(append(append([]byte{}, f.Expected...), '\n')); err != nil {
			t.Error(name, "newline-terminated:", err)
		}
		mutations := map[string][]byte{
			"future version":    bytes.Replace(f.Expected, []byte(`"dill.operation/1"`), []byte(`"dill.operation/2"`), 1),
			"truncated":         f.Expected[:len(f.Expected)/2],
			"trailing document": append(append([]byte{}, f.Expected...), []byte(`{}`)...),
			"top-level field":   bytes.Replace(f.Expected, []byte(`"stack"`), []byte(`"extra":true,"stack"`), 1),
			"error field":       bytes.Replace(f.Expected, []byte(`"errors": [`), []byte(`"errors": [{"code":"X","message":"y","extra":1},`), 1),
			"unknown outcome":   bytes.Replace(f.Expected, []byte(`"outcome": "`+w.outcome+`"`), []byte(`"outcome": "okay"`), 1),
			"unknown effects":   bytes.Replace(f.Expected, []byte(`"effects": "`+w.effects+`"`), []byte(`"effects": "mostly"`), 1),
		}
		for label, body := range mutations {
			if bytes.Equal(body, f.Expected) && label != "truncated" && label != "trailing document" {
				continue // the fixture has nothing to mutate, for example no errors
			}
			if _, err := DecodeOperationResult(body); err == nil {
				t.Error(name, "accepted as", label)
			}
		}
	}
}

func TestDecodeOperationResultRefusesMalformedAndHostileInput(t *testing.T) {
	good := operationGoldens(t)["success.json"].Expected
	var base map[string]any
	if err := json.Unmarshal(good, &base); err != nil {
		t.Fatal(err)
	}
	with := func(edit func(map[string]any)) []byte {
		m := map[string]any{}
		for k, v := range base {
			m[k] = v
		}
		edit(m)
		b, _ := json.Marshal(m)
		return b
	}
	resource := map[string]any{"kind": "container", "identityDigest": "sha256:" + strings.Repeat("a", 64), "action": "stop", "effect": "complete"}
	cases := map[string][]byte{
		"empty":                nil,
		"not an object":        []byte(`[]`),
		"text":                 []byte("Operation complete\n"),
		"missing field":        with(func(m map[string]any) { delete(m, "effects") }),
		"null resources":       with(func(m map[string]any) { m["resources"] = nil }),
		"null errors":          with(func(m map[string]any) { m["errors"] = nil }),
		"bad operation id":     with(func(m map[string]any) { m["operationId"] = "op_1" }),
		"bad operation":        with(func(m map[string]any) { m["operation"] = "pull" }),
		"bad stack":            with(func(m map[string]any) { m["stack"] = "Bad Stack" }),
		"stack without target": with(func(m map[string]any) { m["target"] = nil }),
		"bad engine": with(func(m map[string]any) {
			m["target"] = map[string]any{"engine": "lxc", "endpointDigest": "sha256:" + strings.Repeat("a", 64)}
		}),
		"bad endpoint digest": with(func(m map[string]any) {
			m["target"] = map[string]any{"engine": "docker", "endpointDigest": "sha256:abc"}
		}),
		"unknown with effects": with(func(m map[string]any) { m["outcome"], m["effects"] = "unknown", "complete" }),
		"managed resources":    with(func(m map[string]any) { m["managedResources"] = []any{} }),
		"bad resource kind": with(func(m map[string]any) {
			r := map[string]any{}
			for k, v := range resource {
				r[k] = v
			}
			r["kind"] = "host"
			m["resources"] = []any{r}
		}),
		"bad resource digest": with(func(m map[string]any) {
			r := map[string]any{}
			for k, v := range resource {
				r[k] = v
			}
			r["identityDigest"] = "web"
			m["resources"] = []any{r}
		}),
		"resource extra field": with(func(m map[string]any) {
			r := map[string]any{"name": "web"}
			for k, v := range resource {
				r[k] = v
			}
			m["resources"] = []any{r}
		}),
		"lowercase error code":  with(func(m map[string]any) { m["errors"] = []any{map[string]any{"code": "failed", "message": "x"}} }),
		"control in error text": with(func(m map[string]any) { m["errors"] = []any{map[string]any{"code": "FAILED", "message": "a\nb"}} }),
		"oversized error message": with(func(m map[string]any) {
			m["errors"] = []any{map[string]any{"code": "FAILED", "message": strings.Repeat("a", 201)}}
		}),
		"too many errors": with(func(m map[string]any) {
			e := []any{}
			for i := 0; i < 9; i++ {
				e = append(e, map[string]any{"code": "FAILED", "message": "x"})
			}
			m["errors"] = e
		}),
		"too many resources": with(func(m map[string]any) {
			rows := make([]any, operationMaxResources+1)
			for i := range rows {
				rows[i] = resource
			}
			m["resources"] = rows
		}),
		"oversized":     append([]byte(`{"pad":"`), append(bytes.Repeat([]byte("a"), operationMaxOutputBytes), []byte(`"}`)...)...),
		"invalid utf-8": append([]byte(strings.TrimSuffix(string(good), "}")), []byte(",\"x\":\"\xff\"}")...),
	}
	for name, body := range cases {
		if _, err := DecodeOperationResult(body); err == nil {
			t.Errorf("%s: accepted", name)
		} else if !errors.Is(err, ErrOperationContract) || strings.Contains(err.Error(), "Operation complete") {
			t.Errorf("%s: unexpected error %v", name, err)
		}
	}
	// 4096 resources is the contract's bound and is accepted.
	max := with(func(m map[string]any) {
		rows := make([]any, operationMaxResources)
		for i := range rows {
			rows[i] = resource
		}
		m["resources"], m["resourcesTruncated"] = rows, true
	})
	if _, err := DecodeOperationResult(max); err != nil {
		t.Errorf("a full resource list was refused: %v", err)
	}
}

// operationStub answers `operation` invocations with a fixed script tail and
// records every argv, one line per call.
func operationRunner(t *testing.T, tail string) (*Runner, string) {
	t.Helper()
	dir := t.TempDir()
	bin, log := filepath.Join(dir, "dill"), filepath.Join(dir, "calls")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + log + "'\n" + dilltest.Operation + "\n" + tail + "\n"
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	r := New(bin)
	r.Engine, r.Socket = "docker", "/synthetic/target.sock"
	r.ResolveStack = func(string) (string, error) { return "alias", nil }
	return r, log
}

type recordingObserver struct {
	evidence []OperationEvidence
	finished []error
}

func (o *recordingObserver) Started() error                 { return nil }
func (o *recordingObserver) Finished(err error)             { o.finished = append(o.finished, err) }
func (o *recordingObserver) Operation(ev OperationEvidence) { o.evidence = append(o.evidence, ev) }

func TestRunOperationInterpretsEveryResult(t *testing.T) {
	const failedErr = `'{"code":"OPERATION_FAILED","message":"Operation failed."}'`
	for _, tc := range []struct {
		name, tail string
		ok         bool
		outcome    string
		effects    string
		unknown    bool
		reported   bool
		text       string
	}{
		{"succeeded", `op_result succeeded complete`, true, "succeeded", "complete", false, true, ""},
		{"succeeded without a mutation", `op_result succeeded none`, true, "succeeded", "none", false, true, ""},
		{"failed before any change", `op_result failed none ` + failedErr + `; exit 1`, false, "failed", "none", false, true, "OPERATION_FAILED"},
		{"failed after a partial change", `op_result failed partial ` + failedErr + `; exit 1`, false, "failed", "partial", false, true, "partial"},
		{"unknown after a failed mutation", `op_result unknown unknown ` + failedErr + `; exit 1`, false, "unknown", "unknown", true, true, ""},
		{"cancelled with unknown effects", `op_result cancelled unknown '{"code":"CANCELLED","message":"Operation cancelled or deadline exceeded."}'; exit 1`, false, "cancelled", "unknown", true, true, ""},
		{"declined is not success", `op_result cancelled none; exit 0`, false, "cancelled", "none", false, true, "nothing was started"},
		{"invalid input", `op_result invalid_input none '{"code":"INVALID_INPUT","message":"Invalid operation input."}'; exit 2`, false, "invalid_input", "none", false, true, "INVALID_INPUT"},
		{"plan-style changes is not success", `op_result changes none; exit 1`, false, "changes", "none", false, true, ""},
		{"success contradicted by exit status", `op_result succeeded complete; exit 1`, false, "succeeded", "complete", true, true, "contradict"},
		{"success with a fixed error", `op_result succeeded complete '{"code":"COORDINATION_RELEASE_FAILED","message":"Engine outcome was recorded; local coordination cleanup failed."}'; exit 1`, false, "succeeded", "complete", true, true, "COORDINATION_RELEASE_FAILED"},
		{"success with partial effects", `op_result succeeded partial`, false, "succeeded", "partial", true, true, "contradict"},
		{"success with unknown effects", `op_result succeeded unknown`, false, "succeeded", "unknown", true, true, "contradict"},
		{"failure that exits 0", `op_result failed none ` + failedErr, false, "failed", "none", true, true, "exited 0"},
		{"cancelled with effects that exits 0", `op_result cancelled partial`, false, "cancelled", "partial", true, true, "exited 0"},
		{"no output", `exit 0`, false, "unknown", "unknown", true, false, "no valid operation result"},
		{"no output and failure", `echo PRIVATE >&2; exit 1`, false, "unknown", "unknown", true, false, "no valid operation result"},
		{"text only", `echo 'Operation complete'`, false, "unknown", "unknown", true, false, "no valid operation result"},
		{"truncated", `op_result succeeded complete | head -c 120`, false, "unknown", "unknown", true, false, "no valid operation result"},
		{"two documents", `op_result succeeded complete; op_result succeeded complete`, false, "unknown", "unknown", true, false, "no valid operation result"},
		{"answers another stack", `op_stack=other; op_result succeeded complete`, false, "unknown", "unknown", true, false, "did not match"},
		{"answers another endpoint", `op_digest=0000000000000000000000000000000000000000000000000000000000000000; op_result succeeded complete`, false, "unknown", "unknown", true, false, "did not match"},
		{"answers another operation", `op_name=validate; op_result succeeded complete`, false, "unknown", "unknown", true, false, "did not match"},
		{"future version", `op_result succeeded complete | sed 's#dill.operation/1#dill.operation/2#'`, false, "unknown", "unknown", true, false, "no valid operation result"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := operationRunner(t, tc.tail)
			observer := &recordingObserver{}
			ctx := WithLifecycleObserver(context.Background(), observer)
			var out bytes.Buffer
			err := r.Start(ctx, "/workspace/alias.pkl", &out, "web")
			if (err == nil) != tc.ok {
				t.Fatalf("err = %v, want success %v", err, tc.ok)
			}
			if len(observer.evidence) != 1 || len(observer.finished) != 1 {
				t.Fatalf("observer saw %d results and %d finishes", len(observer.evidence), len(observer.finished))
			}
			ev := observer.evidence[0]
			if ev.Reported != tc.reported || ev.Outcome != tc.outcome || ev.Effects != tc.effects {
				t.Fatalf("evidence = %+v", ev)
			}
			if strings.Contains(out.String(), "PRIVATE") || strings.Contains(out.String(), "Operation complete") {
				t.Fatalf("Dill free text reached the operator: %q", out.String())
			}
			if !tc.ok {
				var oe *OperationError
				if !errors.As(err, &oe) || errors.Is(err, ErrProcessUnknown) != tc.unknown {
					t.Fatalf("error %v: operation error %v, unknown %v", err, oe != nil, tc.unknown)
				}
				if !strings.Contains(err.Error(), tc.text) {
					t.Fatalf("error %q lacks %q", err, tc.text)
				}
			}
			if tc.reported && !strings.Contains(out.String(), "outcome "+tc.outcome+", effects "+tc.effects) {
				t.Fatalf("operator output lacks the reported outcome and effects: %q", out.String())
			}
		})
	}
}

func TestRunOperationBoundsAndSeparatesStreams(t *testing.T) {
	// A flood on stderr and stdout is bounded and never parsed as a result.
	r, _ := operationRunner(t, `head -c 3000000 /dev/zero | tr '\0' x >&2; head -c 3000000 /dev/zero | tr '\0' x`)
	if err := r.Restart(context.Background(), "/workspace/alias.pkl", nil); !errors.Is(err, ErrProcessUnknown) {
		t.Fatalf("oversized output: %v", err)
	}
	// Stderr before a valid result never corrupts it.
	r, _ = operationRunner(t, `echo 'prompt text' >&2; op_result succeeded complete`)
	var out bytes.Buffer
	if err := r.Restart(context.Background(), "/workspace/alias.pkl", &out); err != nil || strings.Contains(out.String(), "prompt text") {
		t.Fatalf("stderr merged: %v %q", err, out.String())
	}
}

func TestOperationArgvIsExplicitAndTeardownConfirmsNonInteractively(t *testing.T) {
	r, log := operationRunner(t, `op_result succeeded complete`)
	ctx, path := context.Background(), "/workspace/alias.pkl"
	for _, f := range []func() error{
		func() error { return r.Stop(ctx, path, nil, "web") },
		func() error { return r.Start(ctx, path, nil) },
		func() error { return r.Restart(ctx, path, nil, "web", "db") },
		func() error { return r.Teardown(ctx, path, nil) },
	} {
		if err := f(); err != nil {
			t.Fatal(err)
		}
	}
	data, _ := os.ReadFile(log)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	prefix := " --contract dill.operation/1 --format json -f " + path + " -p alias --engine docker --engine-socket /synthetic/target.sock"
	for i, want := range []string{"operation stop" + prefix + " web", "operation start" + prefix, "operation restart" + prefix + " web db", "operation teardown" + prefix + " --yes"} {
		if lines[i] != want {
			t.Errorf("call %d:\n got %q\nwant %q", i, lines[i], want)
		}
	}
}

// A refused or unconfirmed request starts no process.
func TestOperationRefusalsStartNothing(t *testing.T) {
	r, log := operationRunner(t, `op_result succeeded complete`)
	r.BeforeLegacyAction = func(context.Context, string) error { return ErrSecretUnavailable }
	for name, f := range map[string]func() error{
		"start":    func() error { return r.Start(context.Background(), "/w/alias.pkl", nil) },
		"restart":  func() error { return r.Restart(context.Background(), "/w/alias.pkl", nil) },
		"scoped":   func() error { return r.Stop(context.Background(), "/w/alias.pkl", nil, "web") },
		"teardown": func() error { return r.Teardown(context.Background(), "/w/alias.pkl", nil) },
	} {
		if err := f(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	r.BeforeLegacyAction = nil
	r.Engine, r.Socket = "", ""
	if err := r.Restart(context.Background(), "/w/alias.pkl", nil); err == nil {
		t.Error("missing explicit engine accepted")
	}
	r.Engine, r.Socket = "docker", "relative.sock"
	if err := r.Start(context.Background(), "/w/alias.pkl", nil); err == nil {
		t.Error("relative socket accepted")
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatal("Dill ran for a refused request")
	}
}

// Secrets are written before Start and Restart on the operation path, with the
// same secrets directory the subprocess reads. Stop and Teardown need neither.
func TestOperationsWriteSecretsFirstOnlyWhenTheyStartContainers(t *testing.T) {
	r, log := operationRunner(t, `printf 'env %s\n' "$DILL_SECRETS_DIR" >> "$0.env"; op_result succeeded complete`)
	r.SecretsDir = "/synthetic/secrets"
	var prepared int
	r.PrepareSecrets = func(context.Context, string) error {
		if data, _ := os.ReadFile(log); strings.Count(string(data), "\n") != prepared {
			t.Error("secrets prepared after the operation was launched")
		}
		prepared++
		return nil
	}
	ctx, path := context.Background(), "/workspace/alias.pkl"
	for _, f := range []func() error{
		func() error { return r.Start(ctx, path, nil) },
		func() error { return r.Restart(ctx, path, nil, "web") },
	} {
		if err := f(); err != nil {
			t.Fatal(err)
		}
	}
	if prepared != 2 {
		t.Fatal("start and restart did not both prepare", prepared)
	}
	if env, _ := os.ReadFile(r.Binary + ".env"); string(env) != "env /synthetic/secrets\nenv /synthetic/secrets\n" {
		t.Fatalf("secrets directory not passed: %q", env)
	}
	r.PrepareSecrets = func(context.Context, string) error { return errors.New("no secrets") }
	before, _ := os.ReadFile(log)
	if r.Start(ctx, path, nil) == nil || r.Restart(ctx, path, nil) == nil {
		t.Fatal("failed preparation did not block")
	}
	if after, _ := os.ReadFile(log); !bytes.Equal(before, after) {
		t.Fatal("operation launched without secrets")
	}
	if err := r.Stop(ctx, path, nil, "web"); err != nil {
		t.Fatal(err)
	}
	if err := r.Teardown(ctx, path, nil); err != nil {
		t.Fatal(err)
	}
}

// Dill strips the stack and target from a secret refusal and names no file. It
// is still a known failure, and the files are named from their status.
func TestOperationSecretRefusalIsNamedNotUnknown(t *testing.T) {
	r, _ := operationRunner(t, `printf '{"version":"dill.operation/1","operationId":"op_00000000000000000000000000000001","operation":"start","target":null,"stack":"","outcome":"failed","effects":"none","changesDetected":false,"resources":[],"resourcesTruncated":false,"errors":[{"code":"SECRET_UNAVAILABLE","message":"Secret configuration or source unavailable."}]}\n'; exit 1`)
	r.ExplainSecrets = func(context.Context, string) string { return "Secret files on this host: db-password (missing)" }
	observer := &recordingObserver{}
	err := r.Start(WithLifecycleObserver(context.Background(), observer), "/workspace/alias.pkl", nil)
	if err == nil || errors.Is(err, ErrProcessUnknown) || !strings.Contains(err.Error(), "db-password (missing)") {
		t.Fatal(err)
	}
	if len(observer.evidence) != 1 {
		t.Fatal("no evidence")
	}
	if ev := observer.evidence[0]; !ev.Reported || ev.Contradicted || ev.Outcome != OutcomeFailed || ev.Effects != EffectsNone {
		t.Fatalf("evidence %+v", ev)
	}
}
