package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/orchestrator"

	"github.com/umayr/brine/dill/internal/config"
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
				container = config.DerivedStackName(path) + "_web"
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

// Pkl reports type and constraint failures the same way as syntax, import and
// trust failures (exit 1 and prose), so Dill classifies all of them as
// evaluator_failure. See docs/machine-output.md before changing this.
func TestEvaluatorFailureClassification(t *testing.T) {
	schema, err := filepath.Abs("../../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	amends := "amends \"" + filepath.ToSlash(schema) + "\"\n"
	cases := []struct {
		// cause is text from Pkl's diagnostic, proving the fixture fails as intended.
		name, content, cause string
	}{
		{"type", amends + `config { services { ["web"] { image = 42 } } }`, "Value: 42"},
		{"constraint", amends + `config { name = "Bad Name" }`, `Value: "Bad Name"`},
		{"syntax", "this is not pkl", "pkl eval failed"},
		{"import", `amends "missing-import.pkl"`, "missing-import.pkl"},
		{"trust", `x = read("untrusted:value")`, "allowed-resources"},
	}
	for _, tc := range cases {
		path := filepath.Join(t.TempDir(), "compose.pkl")
		if err := os.WriteFile(path, []byte(tc.content), 0600); err != nil {
			t.Fatal(err)
		}
		for _, command := range []string{"validate", "plan"} {
			formats := []string{"text", "json"}
			if command == "validate" {
				formats = append(formats, "operation-v1")
			}
			for _, format := range formats {
				t.Run(tc.name+"/"+command+"/"+format, func(t *testing.T) {
					out, _, err := captureCommand(t, "", func() error {
						return run([]string{"-f", path, command, "--format", format})
					})
					if exitCodeFor(err) != 1 || !strings.Contains(err.Error(), tc.cause) {
						t.Fatalf("unexpected result: exit %d, %v", exitCodeFor(err), err)
					}
					var want map[string]any
					switch {
					case format == "operation-v1":
						want = map[string]any{"version": "dill.validate/1", "operation": "validate", "outcome": "failed", "engineEffects": "none", "stack": ""}
					case format == "json" && command == "validate":
						want = map[string]any{"valid": false, "kind": "evaluator_failure", "error": err.Error()}
					case format == "json":
						want = map[string]any{"kind": "evaluator_failure", "error": err.Error()}
					default:
						if out != "" {
							t.Fatalf("unexpected output: %q", out)
						}
						return
					}
					var got map[string]any
					if json.Unmarshal([]byte(out), &got) == nil && format == "json" {
						// Real Pkl failures locate the user file; the rest is exact.
						list, _ := got["diagnostics"].([]any)
						first, _ := func() (map[string]any, bool) {
							if len(list) == 0 {
								return nil, false
							}
							m, ok := list[0].(map[string]any)
							return m, ok
						}()
						if first == nil || first["file"] != "compose.pkl" || first["line"] == nil || first["line"].(float64) < 1 {
							t.Fatalf("missing diagnostics: %q", out)
						}
						delete(got, "diagnostics")
					}
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("unexpected JSON failure: %q", out)
					}
				})
			}
		}
	}
}
