package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/dill/internal/orchestrator"
)

func TestUntrustedPklOutputRejectedBeforeEngine(t *testing.T) {
	cases := []struct{ name, output, want string }{
		{"config field", `{"config":{"services":{},"unsupported":true}}`, `unknown property "unsupported"`},
		{"project engine socket", `{"config":{"services":{},"engineSocket":"unix:///project.sock"}}`, `unknown property "engineSocket"`},
		{"project secret policy", `{"config":{"services":{},"secretPolicy":{"targets":[]}}}`, `unknown property "secretPolicy"`},
		{"project provider path", `{"config":{"services":{},"providerPath":"/project/provider"}}`, `unknown property "providerPath"`},
		{"service field", `{"config":{"services":{"app":{"image":"x","privilegedMode":true}}}}`, `unknown property "privilegedMode"`},
		{"case variant", `{"config":{"services":{"app":{"image":"x","Image":"y"}}}}`, `unknown property "Image"`},
		{"port field", `{"config":{"services":{"app":{"image":"x","ports":[{"target":80,"unsupported":true}]}}}}`, `unknown property "unsupported"`},
		{"mount field", `{"config":{"services":{"app":{"image":"x","mounts":[{"type":"tmpfs","target":"/data","unsupported":true}]}}}}`, `unknown property "unsupported"`},
		{"empty port protocol", `{"config":{"services":{"app":{"image":"x","ports":[{"target":80,"protocol":""}]}}}}`, `invalid protocol`},
		{"empty mount type", `{"config":{"services":{"app":{"image":"x","mounts":[{"target":"/data","type":""}]}}}}`, `invalid mount type`},
		{"duration field", `{"config":{"services":{"app":{"image":"x","healthcheck":{"test":["CMD","ok"],"interval":{"value":1,"unit":"s","unsupported":true}}}}}}`, `unknown property "unsupported"`},
		{"null command element", `{"config":{"services":{"app":{"image":"x","command":[null]}}}}`, `config.services["app"].command[0]`},
		{"null environment value", `{"config":{"services":{"app":{"image":"x","environment":{"X":null}}}}}`, `config.services["app"].environment["X"]`},
		{"null port element", `{"config":{"services":{"app":{"image":"x","ports":[null]}}}}`, `config.services["app"].ports[0]`},
		{"missing mount target", `{"config":{"services":{"app":{"image":"x","mounts":[{"type":"tmpfs"}]}}}}`, `target`},
		{"missing duration value", `{"config":{"services":{"app":{"image":"x","healthcheck":{"test":["CMD","ok"],"interval":{"unit":"s"}}}}}}`, `value`},
		{"missing services", `{"config":{}}`, `config.services`},
		{"null services", `{"config":{"services":null}}`, `config.services`},
		{"missing image", `{"config":{"services":{"app":{}}}}`, `.image`},
		{"empty image", `{"config":{"services":{"app":{"image":""}}}}`, `.image`},
		{"bad engine", `{"config":{"engine":"invalid","services":{}}}`, `config.engine`},
		{"dependency cycle closing edge", `{"config":{"services":{"app":{"image":"x","dependsOn":[{"service":"db","condition":"ready"}]},"db":{"image":"x","dependsOn":[{"service":"worker","condition":"ready"}]},"worker":{"image":"x","dependsOn":[{"service":"cache","condition":"ready"},{"service":"db","condition":"ready"}]},"cache":{"image":"x"}}}}`, `service "worker" dependsOn[1] references "db"`},
		{"bad restart", `{"config":{"services":{"app":{"image":"x","restart":"invalid"}}}}`, `.restart`},
		{"bad pull policy", `{"config":{"services":{"app":{"image":"x","pullPolicy":"invalid"}}}}`, `.pullPolicy`},
		{"non-string healthcheck argument", `{"config":{"services":{"app":{"image":"x","healthcheck":{"test":["CMD",42]}}}}}`, `service "app": healthcheck test must be a list of strings: healthcheck.test[1]:`},
		{"missing probe", `{"config":{"services":{"app":{"image":"x","healthcheck":{}}}}}`, `.healthcheck.test`},
		{"port string form", `{"config":{"services":{"app":{"image":"x","ports":["127.0.0.1:8080:80/udp"]}}}}`, `invalid Port object`},
		{"sub-nanocpu limit", `{"config":{"services":{"app":{"image":"x","cpus":0.001}}}}`, `cpus 0.001 must be at least 0.01`},
		{"negative retries", `{"config":{"services":{"app":{"image":"x","healthcheck":{"test":["CMD","ok"],"retries":-1}}}}}`, `healthcheck retries`},
		{"duration overflow", `{"config":{"services":{"app":{"image":"x","healthcheck":{"test":["CMD","ok"],"interval":{"value":1e30,"unit":"s"}}}}}}`, `healthcheck interval`},
		{"duplicate service", `{"config":{"services":{"app":{"image":"x"},"app":{"image":"y"}}}}`, `duplicate key "app"`},
		{"duplicate label", `{"config":{"services":{"app":{"image":"x","labels":{"foo":"x","foo":"y"}}}}}`, `duplicate key "foo"`},
	}
	old := engineFactory
	opened := false
	engineFactory = func(context.Context, string, string) (orchestrator.Engine, error) {
		opened = true
		return nil, fmt.Errorf("unexpected engine")
	}
	defer func() { engineFactory = old }()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "compose.pkl")
			body := "output { text = #\"\"\"\n" + tc.output + "\n\"\"\"# }\n"
			if err := os.WriteFile(path, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			for _, format := range []string{"text", "json"} {
				out, _, err := captureCommand(t, body, func() error {
					return run([]string{"-f", path, "validate", "--stdin", "--format", format})
				})
				if err == nil || !strings.Contains(err.Error(), tc.want) || exitCodeFor(err) != 2 {
					t.Fatalf("stdin %s: err=%v output=%s", format, err, out)
				}
				if format == "json" {
					var v map[string]any
					if json.Unmarshal([]byte(out), &v) != nil || v["kind"] != "invalid_input" {
						t.Fatalf("stdin JSON output=%s", out)
					}
				}
			}
			for _, command := range []string{"validate", "plan", "diff", "up"} {
				args := []string{"-f", path, command}
				if command != "up" {
					args = append(args, "--format", "json")
				}
				out, _, err := captureCommand(t, "", func() error { return run(args) })
				if err == nil || !strings.Contains(err.Error(), tc.want) || exitCodeFor(err) != 2 {
					t.Fatalf("%s: err=%v output=%s", command, err, out)
				}
				if command != "up" {
					var v map[string]any
					if json.Unmarshal([]byte(out), &v) != nil || v["kind"] != "invalid_input" {
						t.Fatalf("%s: output=%s", command, out)
					}
				}
			}
		})
	}
	if opened {
		t.Fatal("engine opened for invalid output")
	}
}

func TestEffectiveContainerNameCollision(t *testing.T) {
	schema, err := filepath.Abs("../../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, configName, override, container string }{{"configured", "stack", "", "stack_web"}, {"override", "other", "chosen", "chosen_web"}, {"derived", "", "", ""}} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "compose.pkl")
			container := tc.container
			if tc.name == "derived" {
				container = derivedStackName(path) + "_web"
			}
			name := ""
			if tc.configName != "" {
				name = fmt.Sprintf("name = %q; ", tc.configName)
			}
			body := fmt.Sprintf("amends %q\nconfig { %sservices { [\"web\"] { image = \"x\" }; [\"other\"] { image = \"x\"; containerName = %q } } }\n", filepath.ToSlash(schema), name, container)
			if err := os.WriteFile(path, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			old := engineFactory
			opened := false
			engineFactory = func(context.Context, string, string) (orchestrator.Engine, error) {
				opened = true
				return nil, fmt.Errorf("unexpected engine")
			}
			defer func() { engineFactory = old }()
			for _, command := range []string{"validate", "plan", "diff", "up"} {
				args := []string{"-f", path}
				if tc.override != "" {
					args = append(args, "-p", tc.override)
				}
				args = append(args, command)
				_, _, err := captureCommand(t, "", func() error { return run(args) })
				if err == nil || !strings.Contains(err.Error(), "conflicts with service") {
					t.Fatalf("%s: %v", command, err)
				}
			}
			args := []string{"-f", path}
			if tc.override != "" {
				args = append(args, "-p", tc.override)
			}
			args = append(args, "validate", "--stdin", "--format", "json")
			out, _, err := captureCommand(t, body, func() error { return run(args) })
			var result map[string]any
			if err == nil || json.Unmarshal([]byte(out), &result) != nil || result["kind"] != "invalid_input" {
				t.Fatalf("stdin: err=%v output=%s", err, out)
			}
			if opened {
				t.Fatal("engine opened")
			}
		})
	}
}

func TestSupportedSchemaOutputAndExtraModuleFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "compose.pkl")
	body := `output { text = #"""
{"extraModuleProperty":true,"config":{"name":"demo","engine":"docker","services":{"app":{"image":"busybox","containerName":"custom","restart":"no","pullPolicy":"missing","environment":{"X":"Y"},"mounts":[{"type":"bind","source":"/srv/data","target":"/data","readOnly":false}],"ports":[{"target":80,"published":8080,"protocol":"tcp","hostIp":"127.0.0.1"}],"labels":{"custom":"label"},"dependsOn":[],"command":["echo"],"networkMode":"bridge","healthcheck":{"test":["CMD-SHELL","true"],"interval":{"value":1,"unit":"s"},"timeout":{"value":1,"unit":"s"},"retries":1,"startPeriod":{"value":1,"unit":"s"}},"user":"1000","init":true,"capAdd":["CHOWN"],"devices":[],"cpuset":[0],"memLimit":536870912,"memReservation":134217728,"cpus":0.5,"cpuShares":512,"pidsLimit":100}}}}
"""# }
`
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	_, _, err := captureCommand(t, "", func() error { return run([]string{"-f", path, "validate", "--format", "json"}) })
	if err != nil {
		t.Fatal(err)
	}
}

func TestPlanDiffInvalidTargetPortDiagnostic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "compose.pkl")
	const body = `output { text = #"""
{"config":{"services":{"app":{"image":"busybox","ports":[{"target":65536}]}}}}
"""# }
`
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	oldEngine := engineFactory
	engineFactory = func(context.Context, string, string) (orchestrator.Engine, error) {
		t.Error("invalid config must fail before opening an engine")
		return nil, fmt.Errorf("unexpected engine")
	}
	defer func() { engineFactory = oldEngine }()
	const diagnostic = `invalid target port "65536": must be between 1 and 65535`
	for _, command := range []string{"plan", "diff"} {
		for _, format := range []string{"text", "json"} {
			t.Run(command+"/"+format, func(t *testing.T) {
				out, _, err := captureCommand(t, "", func() error {
					return run([]string{"-f", path, command, "--format", format})
				})
				if exitCodeFor(err) != 2 || !strings.Contains(err.Error(), diagnostic) {
					t.Fatalf("unexpected result: exit %d, %v", exitCodeFor(err), err)
				}
				if format == "json" {
					var result struct {
						Kind  string `json:"kind"`
						Error string `json:"error"`
					}
					if json.Unmarshal([]byte(out), &result) != nil || result.Kind != "invalid_input" || result.Error != err.Error() {
						t.Fatalf("unexpected JSON failure: %q", out)
					}
				} else if out != "" {
					t.Fatalf("unexpected plan output: %q", out)
				}
			})
		}
	}
}

func TestEvaluatorFailureClassification(t *testing.T) {
	path := filepath.Join(t.TempDir(), "broken.pkl")
	if err := os.WriteFile(path, []byte("this is not pkl"), 0600); err != nil {
		t.Fatal(err)
	}
	out, _, err := captureCommand(t, "", func() error { return run([]string{"-f", path, "validate", "--format", "json"}) })
	var result map[string]any
	if err == nil || exitCodeFor(err) != 1 || json.Unmarshal([]byte(out), &result) != nil || result["kind"] != "evaluator_failure" {
		t.Fatalf("err=%v output=%s", err, out)
	}
	if err := os.WriteFile(path, []byte(`amends "missing-import.pkl"`), 0600); err != nil {
		t.Fatal(err)
	}
	out, _, err = captureCommand(t, "", func() error { return run([]string{"-f", path, "plan", "--format", "json"}) })
	result = nil
	if err == nil || exitCodeFor(err) != 1 || json.Unmarshal([]byte(out), &result) != nil || result["kind"] != "evaluator_failure" {
		t.Fatalf("import err=%v output=%s", err, out)
	}
}
