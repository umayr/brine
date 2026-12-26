package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/orchestrator"
)

// exitSource returns a config amending the shipped schema. Every service pulls
// always, so a command that got as far as an engine would have work to do.
func exitSource(t *testing.T, services string) string {
	t.Helper()
	schema, err := filepath.Abs("../../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	services = strings.ReplaceAll(services, "IMAGE", `image = "x"; pullPolicy = "always"`)
	return fmt.Sprintf("amends %q\nconfig { name = \"s\"; services { %s } }\n", filepath.ToSlash(schema), services)
}

const exitValidServices = `["a"] { IMAGE }`

// Configurations that evaluate but fail Dill's checks. "a" is sound in each, so
// selecting only "a" must not get past the check.
var exitInvalidCases = []struct{ name, services, cause string }{
	{"dependency-cycle", `["a"] { IMAGE }
		["b"] { IMAGE; dependsOn { new Dependency { service = "c" } } }
		["c"] { IMAGE; dependsOn { new Dependency { service = "b" } } }`, "cycle detected"},
	{"unknown-dependency", `["a"] { IMAGE }
		["b"] { IMAGE; dependsOn { new Dependency { service = "gone" } } }`, `"gone" is not defined`},
	{"duplicate-container-name", `["a"] { IMAGE }
		["b"] { IMAGE; containerName = "same" }
		["c"] { IMAGE; containerName = "same" }`, "duplicates service"},
	{"derived-container-name", `["a"] { IMAGE }
		["b"] { IMAGE; containerName = "s_a" }`, "conflicts with service"},
	{"volumes-of-one-name", `["a"] { IMAGE } }
		volumes { ["x"] { name = "data" }; ["y"] { ownership = "external"; name = "data" }`, `volume "y": engine name "data" duplicates volume "x"`},
	{"derived-volume-name", `["a"] { IMAGE } }
		volumes { ["x"] {}; ["y"] { name = "s_x" }`, `volume "y": engine name "s_x" duplicates volume "x"`},
	{"derived-network-name", `["a"] { IMAGE } }
		networks { new { name = "x" }; new { name = "y"; engineName = "s_x" }`, `network "y": engine name "s_x" duplicates network "x"`},
	{"ports-on-host-network", `["a"] { IMAGE }
		["b"] { IMAGE; networkMode = "host"; ports { new Port { target = 80; published = 80 } } }`, "ports cannot be published"},
	{"published-port-conflict", `["a"] { IMAGE }
		["b"] { IMAGE; ports { new Port { target = 80; published = 8080 } } }
		["c"] { IMAGE; ports { new Port { target = 81; published = 8080; hostIp = "127.0.0.1" } } }`, `services "b" and "c" both publish host port 8080/tcp`},
}

// forbidEngine fails the test if anything tries to open an engine. With no
// engine there can be no engine calls: no pull and no mutation.
func forbidEngine(t *testing.T) {
	t.Helper()
	old := engineFactory
	engineFactory = func(context.Context, string, string) (orchestrator.Engine, error) {
		t.Error("engine opened")
		return nil, fmt.Errorf("unexpected engine")
	}
	t.Cleanup(func() { engineFactory = old })
}

func useEngine(t *testing.T, engine orchestrator.Engine) {
	t.Helper()
	old := engineFactory
	engineFactory = func(context.Context, string, string) (orchestrator.Engine, error) { return engine, nil }
	t.Cleanup(func() { engineFactory = old })
}

type exitMode struct {
	command, format string
	stdin           bool
}

func (m exitMode) name() string {
	source := "file"
	if m.stdin {
		source = "stdin"
	}
	return m.command + "/" + source + "/" + m.format
}

// Only validate reads a configuration from stdin.
func exitModes() []exitMode {
	var modes []exitMode
	for _, stdin := range []bool{false, true} {
		for _, format := range []string{"text", "json", "operation-v1"} {
			modes = append(modes, exitMode{"validate", format, stdin})
		}
	}
	for _, command := range []string{"plan", "diff", "images"} {
		modes = append(modes, exitMode{command, "text", false}, exitMode{command, "json", false})
	}
	return append(modes, exitMode{"config", "json", false}, exitMode{"config", "yaml", false})
}

// runMode puts body in the -f file, or on stdin with no -f file present.
func runMode(t *testing.T, mode exitMode, body string) (path, stdout string, err error) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "compose.pkl")
	args := []string{"-f", path, mode.command, "--format", mode.format}
	input := ""
	if mode.stdin {
		args, input = append(args, "--stdin"), body
	} else if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	stdout, _, err = captureCommand(t, input, func() error { return run(args) })
	return path, stdout, err
}

func wantJSON(t *testing.T, stdout string, want any) {
	t.Helper()
	var got any
	if err := json.Unmarshal([]byte(stdout), &got); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("stdout = %q, want %v", stdout, want)
	}
}

func operationValidation(outcome, stack string) map[string]any {
	return map[string]any{"version": "dill.validate/1", "operation": "validate", "outcome": outcome, "engineEffects": "none", "stack": stack}
}

// wantFailure pins stdout for a failed command in each output mode.
// stripDiagnostics checks and removes the optional evaluator diagnostics so the
// remaining object can be compared exactly.
func stripDiagnostics(t *testing.T, stdout, kind string) string {
	t.Helper()
	var got map[string]any
	if json.Unmarshal([]byte(stdout), &got) != nil {
		return stdout
	}
	diags, present := got["diagnostics"]
	if kind != "evaluator_failure" {
		if present {
			t.Fatalf("diagnostics on %s: %s", kind, stdout)
		}
		return stdout
	}
	list, _ := diags.([]any)
	first, _ := func() (map[string]any, bool) {
		if len(list) == 0 {
			return nil, false
		}
		m, ok := list[0].(map[string]any)
		return m, ok
	}()
	if first == nil || first["file"] != "compose.pkl" || first["line"] != float64(2) {
		t.Fatalf("diagnostics = %v, want compose.pkl line 2 first", diags)
	}
	delete(got, "diagnostics")
	out, _ := json.Marshal(got)
	return string(out)
}

func wantFailure(t *testing.T, command, format, stdout, kind string, err error) {
	t.Helper()
	switch {
	case format == "operation-v1":
		outcome := "failed"
		if kind == "invalid_input" {
			outcome = "invalid_input"
		}
		wantJSON(t, stdout, operationValidation(outcome, ""))
	case format == "json" && command == "validate":
		wantJSON(t, stripDiagnostics(t, stdout, kind), map[string]any{"valid": false, "error": err.Error(), "kind": kind})
	case format == "json" && (command == "plan" || command == "diff"):
		wantJSON(t, stripDiagnostics(t, stdout, kind), map[string]any{"error": err.Error(), "kind": kind})
	default:
		// Text and YAML modes, and config and images JSON, report on stderr only.
		if stdout != "" {
			t.Fatalf("stdout = %q, want empty", stdout)
		}
	}
}

func TestExitContractsValid(t *testing.T) {
	body := exitSource(t, exitValidServices)
	for _, mode := range exitModes() {
		t.Run(mode.name(), func(t *testing.T) {
			planning := mode.command == "plan" || mode.command == "diff"
			if planning {
				useEngine(t, newFakeEngine())
			} else {
				forbidEngine(t)
			}
			path, stdout, err := runMode(t, mode, body)
			// The empty engine makes this drift: plan exits 1, diff exits 0.
			wantExit := 0
			if mode.command == "plan" {
				wantExit = 1
			}
			if exitCodeFor(err) != wantExit {
				t.Fatalf("exit %d, want %d: %v", exitCodeFor(err), wantExit, err)
			}
			switch {
			case mode.command == "validate" && mode.format == "operation-v1":
				wantJSON(t, stdout, operationValidation("succeeded", "s"))
			case mode.command == "validate" && mode.format == "json":
				wantJSON(t, stdout, map[string]any{"valid": true})
			case mode.command == "validate":
				source := path
				if mode.stdin {
					source = "stdin"
				}
				if stdout != source+" is valid\n" {
					t.Fatalf("stdout = %q", stdout)
				}
			case planning && mode.format == "json":
				var got map[string]any
				if json.Unmarshal([]byte(stdout), &got) != nil || len(got) != 3 || got["engine"] != "docker" {
					t.Fatalf("stdout = %q", stdout)
				}
				changes, ok := got["changes"].([]any)
				if !ok || len(changes) != 1 || !reflect.DeepEqual(got["summary"], map[string]any{"create": 1.0, "recreate": 0.0, "remove": 0.0, "noop": 0.0}) {
					t.Fatalf("stdout = %q", stdout)
				}
			case mode.command == "images" && mode.format == "json":
				wantJSON(t, stdout, []any{map[string]any{"service": "a", "image": "x"}})
			case mode.command == "config" && mode.format == "json":
				var got map[string]any
				if json.Unmarshal([]byte(stdout), &got) != nil || got["name"] != "s" || got["services"] == nil {
					t.Fatalf("stdout = %q", stdout)
				}
			default:
				if stdout == "" {
					t.Fatal("no output")
				}
			}
		})
	}
}

func TestExitContractsFailures(t *testing.T) {
	type failure struct {
		name, body, cause, kind string
		exit                    int
	}
	cases := []failure{{"evaluator", exitSource(t, `["a"] { image = 42 }`), "Value: 42", "evaluator_failure", 1}}
	for _, c := range exitInvalidCases {
		cases = append(cases, failure{c.name, exitSource(t, c.services), c.cause, "invalid_input", 2})
	}
	for _, c := range cases {
		for _, mode := range exitModes() {
			t.Run(c.name+"/"+mode.name(), func(t *testing.T) {
				forbidEngine(t)
				_, stdout, err := runMode(t, mode, c.body)
				if exitCodeFor(err) != c.exit || !strings.Contains(err.Error(), c.cause) {
					t.Fatalf("exit %d, want %d with %q: %v", exitCodeFor(err), c.exit, c.cause, err)
				}
				wantFailure(t, mode.command, mode.format, stdout, c.kind, err)
			})
		}
	}
}

func TestExitContractsUsageErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "compose.pkl")
	if err := os.WriteFile(path, []byte(exitSource(t, exitValidServices)), 0600); err != nil {
		t.Fatal(err)
	}
	// format names the failure document expected on stdout; "" expects none.
	cases := []struct {
		args, command, format, cause string
	}{
		{"frobnicate", "", "", "unknown command"},
		// The host agent and its journal were removed.
		{"agent", "", "", "unknown command"},
		{"broker-local init", "", "", "unknown command"},
		{"diagnostics --output x.tar.gz --state-dir /synthetic", "diagnostics", "", "-state-dir"},
		{"diagnostics --output x.tar.gz --journal-id synthetic", "diagnostics", "", "-journal-id"},
		{"diagnostics --output x.tar.gz --request-id synthetic", "diagnostics", "", "-request-id"},
		{"--bogus validate --format json", "", "", "-bogus"},
		{"validate --format yaml", "validate", "", "unknown format"},
		{"validate --format json extra", "validate", "json", "unexpected argument"},
		{"validate --format operation-v1 extra", "validate", "operation-v1", "unexpected argument"},
		{"validate --format json --bogus", "validate", "json", "-bogus"},
		// The parser stops before it reaches --format.
		{"validate --bogus --format json", "validate", "", "-bogus"},
		{"--engine bogus validate", "validate", "", "unknown engine"},
		{"validate --engine bogus --format json", "validate", "json", "unknown engine"},
		{"validate --engine bogus --format operation-v1", "validate", "operation-v1", "unknown engine"},
		{"plan --format operation-v1", "plan", "", "unknown format"},
		{"plan --format json extra", "plan", "json", "unexpected argument"},
		{"plan --format json --stdin", "plan", "json", "-stdin"},
		{"plan --bogus --format json", "plan", "", "-bogus"},
		{"plan --engine bogus --format json", "plan", "json", "unknown engine"},
		{"diff --format json --bogus", "diff", "json", "-bogus"},
		{"diff --engine bogus", "diff", "", "unknown engine"},
		{"config --format text", "config", "", "unknown format"},
		{"config --engine bogus", "config", "", "unknown engine"},
		{"images --format yaml", "images", "", "unknown format"},
		{"images --engine bogus --format json", "images", "json", "unknown engine"},
		{"up --bogus", "up", "", "-bogus"},
		{"up gone", "up", "", "unknown service"},
		{"job --bogus", "job", "", "-bogus"},
		{"job", "job", "", "exactly one job name"},
		{"job gone", "job", "", "unknown job"},
		{"-f - validate", "validate", "", "only validate --stdin"},
		{"validate -f - --format json", "validate", "", "only validate --stdin"},
		{"up -f -", "up", "", "only validate --stdin"},
		{"lock -f -", "lock", "", "only validate --stdin"},
		{"lock --bogus", "lock", "", "-bogus"},
		{"lock --file " + path + ".other", "lock", "", "name different files"},
		{"lock extra", "lock", "", "unexpected arguments"},
		{"lock --file " + path + " --update gone", "lock", "", "unknown service or job"},
		{"diagnostics --bogus", "diagnostics", "", "-bogus"},
	}
	for _, c := range cases {
		t.Run(c.args, func(t *testing.T) {
			forbidEngine(t)
			args := append([]string{"-f", path}, strings.Fields(c.args)...)
			stdout, _, err := captureCommand(t, "", func() error { return run(args) })
			if exitCodeFor(err) != 2 || !strings.Contains(err.Error(), c.cause) {
				t.Fatalf("exit %d, want 2 with %q: %v", exitCodeFor(err), c.cause, err)
			}
			wantFailure(t, c.command, c.format, stdout, "invalid_input", err)
		})
	}
}

// The engine factory is the only way these commands reach a target, so never
// calling it proves there are no pulls, mutations or even reads. down, stop and
// rm run without -p here: with it they clean up by label when the config is bad.
func TestInvalidGraphNeverReachesEngine(t *testing.T) {
	commands := []string{
		"up", "up a", "up --no-deps a", "up --dry-run", "up --pull always", "up --force-recreate",
		"start", "restart", "pull", "plan", "diff", "job gone",
		"down", "stop", "rm --yes", "teardown --yes",
	}
	for _, c := range exitInvalidCases {
		path := filepath.Join(t.TempDir(), "compose.pkl")
		if err := os.WriteFile(path, []byte(exitSource(t, c.services)), 0600); err != nil {
			t.Fatal(err)
		}
		for _, engine := range []string{"docker", "podman"} {
			for _, command := range commands {
				t.Run(c.name+"/"+engine+"/"+command, func(t *testing.T) {
					forbidEngine(t)
					args := append([]string{"-f", path, "--engine", engine}, strings.Fields(command)...)
					_, _, err := captureCommand(t, "", func() error { return run(args) })
					if exitCodeFor(err) != 2 || !strings.Contains(err.Error(), c.cause) {
						t.Fatalf("exit %d, want 2 with %q: %v", exitCodeFor(err), c.cause, err)
					}
				})
			}
		}
	}
}

// The control for the test above: with a sound graph the same seam records the
// pull and start from up, and only reads from plan despite pullPolicy=always.
func TestValidGraphEngineCalls(t *testing.T) {
	path := filepath.Join(t.TempDir(), "compose.pkl")
	if err := os.WriteFile(path, []byte(exitSource(t, exitValidServices)), 0600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		command string
		exit    int
		want    []string
	}{
		{"plan", 1, []string{"inspect"}},
		{"up", 0, []string{"inspect", "pull:x", "inspect", "network", "start:a"}},
	} {
		t.Run(c.command, func(t *testing.T) {
			engine := &recordingUpEngine{fakeEngine: newFakeEngine()}
			useEngine(t, engine)
			_, _, err := captureCommand(t, "", func() error { return run([]string{"-f", path, "--quiet", c.command}) })
			if exitCodeFor(err) != c.exit || !slices.Equal(engine.events, c.want) {
				t.Fatalf("exit %d, events %v, want %d %v: %v", exitCodeFor(err), engine.events, c.exit, c.want, err)
			}
		})
	}
}

// lock and diagnostics honor the global -f, so a bad configuration there is
// classified like any other command's. lock still accepts --file as an alias.
func TestLockAndDiagnosticsConfigFailures(t *testing.T) {
	out := filepath.Join(t.TempDir(), "report.tar.gz")
	cases := []struct {
		name, body, cause string
		exit              int
		args              func(path string) []string
	}{
		{"lock/-f/invalid", exitSource(t, exitInvalidCases[0].services), "Invalid configuration.", 2, func(p string) []string { return []string{"-f", p, "lock"} }},
		{"lock/--file/invalid", exitSource(t, exitInvalidCases[0].services), "Invalid configuration.", 2, func(p string) []string { return []string{"lock", "--file", p} }},
		{"lock/both-same/invalid", exitSource(t, exitInvalidCases[0].services), "Invalid configuration.", 2, func(p string) []string { return []string{"-f", p, "lock", "--file", p} }},
		{"lock/evaluator", exitSource(t, `["a"] { image = 42 }`), "Configuration evaluator failed.", 1, func(p string) []string { return []string{"-f", p, "lock"} }},
		{"diagnostics/invalid", exitSource(t, exitInvalidCases[0].services), "diagnostics configuration unavailable", 2, func(p string) []string { return []string{"-f", p, "diagnostics", "--output", out} }},
		{"diagnostics/evaluator", exitSource(t, `["a"] { image = 42 }`), "diagnostics configuration unavailable", 1, func(p string) []string { return []string{"-f", p, "diagnostics", "--output", out} }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			forbidEngine(t)
			path := filepath.Join(t.TempDir(), "compose.pkl")
			if err := os.WriteFile(path, []byte(c.body), 0600); err != nil {
				t.Fatal(err)
			}
			_, _, err := captureCommand(t, "", func() error { return run(c.args(path)) })
			if exitCodeFor(err) != c.exit || !strings.Contains(err.Error(), c.cause) {
				t.Fatalf("exit %d, want %d with %q: %v", exitCodeFor(err), c.exit, c.cause, err)
			}
		})
	}
}
