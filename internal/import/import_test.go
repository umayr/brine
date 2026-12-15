package importer

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestConvertAndEvaluate(t *testing.T) {
	pkl := os.Getenv("PKL")
	if pkl == "" {
		pkl = "pkl"
	}
	pkl, err := exec.LookPath(pkl)
	if err != nil {
		if os.Getenv("PKL") != "" {
			t.Fatal(err)
		}
		t.Skip("pinned pkl not installed; set PKL")
	}
	pin, err := os.ReadFile(filepath.Join("..", "loader", "pkl-toolchain.json"))
	if err != nil {
		t.Fatal(err)
	}
	var toolchain struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(pin, &toolchain); err != nil || toolchain.Version == "" {
		t.Fatalf("invalid Pkl toolchain pin: %v", err)
	}
	version, err := exec.Command(pkl, "--version").Output()
	if err != nil || !strings.HasPrefix(string(version), "Pkl "+toolchain.Version+" ") {
		if os.Getenv("PKL") != "" {
			t.Fatalf("PKL must match pinned version %s: %s (%v)", toolchain.Version, version, err)
		}
		t.Skipf("pkl is not pinned version %s; set PKL", toolchain.Version)
	}
	schema, err := filepath.Abs(filepath.Join("..", "..", "dill.pkl"))
	if err != nil {
		t.Fatal(err)
	}
	input := `services:
  web:
    image: nginx:alpine
    entrypoint: [sh]
    command: ["-c", "echo hello"]
    user: "1000:1000"
    labels: {purpose: fixture}
    restart: on-failure:3
    depends_on:
      seed: {condition: service_completed_successfully, restart: false}
      worker: {condition: service_healthy, required: true}
    environment:
      Z: "slash\\(not_interpolation)"
      A: "some value"
    ports:
      - "127.0.0.1:8080:80/tcp"
    volumes:
      - type: bind
        source: /tmp/source
        target: /data
        read_only: true
        bind: {create_host_path: false}
  worker:
    image: busybox
    depends_on: [seed]
    network_mode: service:router
    healthcheck: {test: [CMD, echo, ok], interval: 2s, timeout: 1s, start_period: 3s, retries: 2}
  router:
    image: nginx:alpine
  limits:
    image: busybox
    mem_limit: 1536m
    cpus: 6.0
    cpuset: "8-15,5"
    pids_limit: 256
    init: true
    privileged: true
    cap_add: [CAP_net_admin]
    devices: ["/dev/sdb:/dev/sdb:wr"]
  seed:
    image: busybox
    restart: "no"
    volumes: ["db:/mnt/db:ro"]
volumes:
  db: {external: true, name: existing-db}
`
	out, err := Convert(strings.NewReader(input), schema)
	if err != nil {
		t.Fatal(err)
	}
	again, err := Convert(strings.NewReader(input), schema)
	if err != nil || !bytes.Equal(out, again) {
		t.Fatalf("not deterministic: %v", err)
	}
	file := filepath.Join(t.TempDir(), "compose.pkl")
	if err := os.WriteFile(file, out, 0600); err != nil {
		t.Fatal(err)
	}
	encoded, err := exec.CommandContext(context.Background(), pkl, "eval", file, "-f", "json").CombinedOutput()
	if err != nil {
		t.Fatalf("pkl eval: %v\n%s\n%s", err, encoded, out)
	}
	var result struct {
		Config struct {
			Volumes  map[string]struct{ Ownership, Name string }
			Services map[string]struct {
				NetworkOwner        string
				Entrypoint, Command []string
				User, Restart       string
				RestartRetries      int
				Labels              map[string]string
				DependsOn           []struct{ Service, Condition string } `json:"dependsOn"`
				Healthcheck         *struct {
					Test    []string
					Retries int
				} `json:"healthcheck"`
				MemLimit    int64    `json:"memLimit"`
				Cpus        float64  `json:"cpus"`
				Cpuset      []any    `json:"cpuset"`
				PidsLimit   int      `json:"pidsLimit"`
				Init        bool     `json:"init"`
				Privileged  bool     `json:"privileged"`
				CapAdd      []string `json:"capAdd"`
				Devices     []struct{ HostPath, ContainerPath, Permissions string }
				Image       string            `json:"image"`
				Environment map[string]string `json:"environment"`
				Ports       []struct {
					Target    int    `json:"target"`
					Published int    `json:"published"`
					Protocol  string `json:"protocol"`
					HostIP    string `json:"hostIp"`
				} `json:"ports"`
				Mounts []struct {
					Type     string `json:"type"`
					Volume   string `json:"volume"`
					Source   string `json:"source"`
					Target   string `json:"target"`
					ReadOnly bool   `json:"readOnly"`
				} `json:"mounts"`
			} `json:"services"`
		} `json:"config"`
	}
	if err := json.Unmarshal(encoded, &result); err != nil {
		t.Fatal(err)
	}
	s := result.Config.Services["web"]
	seed := result.Config.Services["seed"]
	if d := result.Config.Volumes["db"]; d.Name != "existing-db" || d.Ownership != "external" || len(seed.Mounts) != 1 || seed.Mounts[0].Type != "volume" || seed.Mounts[0].Volume != "db" || !seed.Mounts[0].ReadOnly {
		t.Fatalf("incorrect external volume: %+v %+v", d, seed.Mounts)
	}
	if len(s.Command) != 2 || s.Command[1] != "echo hello" || len(s.Entrypoint) != 1 || s.Entrypoint[0] != "sh" || s.Restart != "on-failure" || s.RestartRetries != 3 || s.Labels["purpose"] != "fixture" || s.User != "1000:1000" {
		t.Fatalf("incorrect service fields: %+v", s)
	}
	if l := result.Config.Services["limits"]; l.MemLimit != 1536<<20 || l.Cpus != 6 || len(l.Cpuset) != 2 || l.Cpuset[0] != "8-15" || l.Cpuset[1] != 5.0 || l.PidsLimit != 256 || !l.Init || !l.Privileged ||
		len(l.CapAdd) != 1 || l.CapAdd[0] != "NET_ADMIN" || len(l.Devices) != 1 || l.Devices[0].HostPath != "/dev/sdb" || l.Devices[0].Permissions != "rw" {
		t.Fatalf("incorrect resource fields: %+v", l)
	}
	worker := result.Config.Services["worker"]
	if worker.NetworkOwner != "router" {
		t.Fatalf("network owner lost: %+v", worker)
	}
	if len(s.DependsOn) != 2 || s.DependsOn[0].Service != "seed" || s.DependsOn[0].Condition != "completed" || s.DependsOn[1].Service != "worker" || s.DependsOn[1].Condition != "healthy" || len(worker.DependsOn) != 1 || worker.DependsOn[0].Condition != "started" || worker.Healthcheck == nil || strings.Join(worker.Healthcheck.Test, " ") != "CMD echo ok" || worker.Healthcheck.Retries != 2 {
		t.Fatalf("incorrect translated dependencies or healthcheck: web=%+v worker=%+v", s, worker)
	}
	if s.Image != "nginx:alpine" || s.Environment["A"] != "some value" || s.Environment["Z"] != `slash\(not_interpolation)` || len(s.Ports) != 1 || len(s.Mounts) != 1 || s.Mounts[0].Type != "bind" || s.Mounts[0].Source != "/tmp/source" || !s.Mounts[0].ReadOnly {
		t.Fatalf("wrong config: %+v", s)
	}
}

func TestRejectUnsupportedAndAmbiguous(t *testing.T) {
	for name, input := range map[string]string{
		"retry count on always":         "services: {a: {image: nginx, restart: 'always:3'}}",
		"negative retry count":          "services: {a: {image: nginx, restart: 'on-failure:-1'}}",
		"empty retry count":             "services: {a: {image: nginx, restart: 'on-failure:'}}",
		"non-numeric retry count":       "services: {a: {image: nginx, restart: 'on-failure:many'}}",
		"unsafe net owner":              "services: {a: {image: test, network_mode: 'container:not-managed'}}",
		"optional namespace":            "services: {a: {image: test, network_mode: 'service:b', depends_on: {b: {required: false, condition: service_started}}}, b: {image: test}}",
		"unknown root":                  "services: {}\nnetworks: {}\n",
		"build":                         "services:\n  a:\n    image: nginx\n    build: .\n",
		"duplicate":                     "services:\n  a:\n    image: a\n    image: b\n",
		"alias":                         "services:\n  a: &x\n    image: nginx\n  b: *x\n",
		"env inherited":                 "services:\n  a:\n    image: nginx\n    environment:\n      PASSWORD:\n",
		"numeric env":                   "services:\n  a:\n    image: nginx\n    environment:\n      NUM: 4\n",
		"named volume":                  "services:\n  a:\n    image: nginx\n    volumes: ['db:/data']\n",
		"relative bind":                 "services:\n  a:\n    image: nginx\n    volumes:\n      - {type: bind, source: ./local, target: /data, bind: {create_host_path: false}}\n",
		"implicit bind creation":        "services:\n  a:\n    image: nginx\n    volumes:\n      - {type: bind, source: /tmp/a, target: /data}\n",
		"bind creation enabled":         "services:\n  a:\n    image: nginx\n    volumes:\n      - {type: bind, source: /tmp/a, target: /data, bind: {create_host_path: true}}\n",
		"dependency cycle":              "services: {a: {image: nginx, depends_on: [b]}, b: {image: redis, depends_on: [a]}}",
		"missing dependency":            "services: {a: {image: nginx, depends_on: [missing]}}",
		"duplicate edge":                "services: {a: {image: nginx, depends_on: [b,b]}, b: {image: redis}}",
		"unknown condition":             "services: {a: {image: nginx, depends_on: {b: {condition: alive}}}, b: {image: redis}}",
		"disabled probe":                "services: {a: {image: nginx, healthcheck: {test: [NONE]}}}",
		"unsupported check option":      "services: {a: {image: nginx, healthcheck: {test: echo, start_interval: 1s}}}",
		"restarting completion":         "services: {a: {image: nginx, depends_on: {b: {condition: service_completed_successfully}}}, b: {image: redis, restart: always}}",
		"missing condition":             "services: {a: {image: nginx, depends_on: {b: {}}}, b: {image: redis}}",
		"malformed optional":            "services: {a: {image: nginx, depends_on: {b: {condition: service_started, required: 'false'}}}, b: {image: redis}}",
		"restart on explicit operation": "services: {a: {image: nginx, depends_on: {b: {condition: service_started, restart: true}}}, b: {image: redis}}",
		"malformed restart":             "services: {a: {image: nginx, depends_on: {b: {condition: service_started, restart: 'true'}}}, b: {image: redis}}",
		"unknown nested bind":           "services: {a: {image: nginx, volumes: [{type: bind, source: /tmp/a, target: /data, bind: {create_host_path: false, selinux: z}}]}}",
		"unknown root extension":        "services: {a: {image: nginx}}\nx-secret_value: value",
		"unquoted port":                 "services:\n  a:\n    image: nginx\n    ports: [80]\n",
		"dynamic port":                  "services:\n  a:\n    image: nginx\n    ports: ['80']\n",
		"multiple documents":            "services: {a: {image: nginx}}\n---\nservices: {b: {image: redis}}\n",
	} {
		t.Run(name, func(t *testing.T) {
			out, err := Convert(strings.NewReader(input), "dill.pkl")
			if err == nil || out != nil {
				t.Fatalf("accepted: %s", out)
			}
		})
	}
}

// The check may come from the image, which only a deployment can inspect.
func TestHealthyDependencyWithoutDeclaredCheckImports(t *testing.T) {
	out, err := Convert(strings.NewReader("services: {a: {image: nginx, depends_on: {b: {condition: service_healthy}}}, b: {image: redis}}"), "dill.pkl")
	if err != nil || !strings.Contains(string(out), `new Dependency { service = "b"; condition = "healthy" }`) {
		t.Fatalf("out=%s err=%v", out, err)
	}
}

func TestDiagnosticsDoNotIncludeInput(t *testing.T) {
	for _, input := range []string{
		"services: {a: {image: nginx, secret_value: x}}",
		"services: {a: {image: nginx, volumes: [{type: bind, source: /secret_value, target: relative, bind: {create_host_path: false}}]}}",
		"services: {a: {image: nginx, environment: {SECRET: secret_value, OTHER: '${1bad}'}}}",
		"services: {a: {image: nginx, depends_on: {secret_value: {condition: service_healthy}}}}",
		"services: {a: {image: nginx, volumes: [{type: volume, source: secret_value, target: /data}]}}",
	} {
		out, err := Convert(strings.NewReader(input), "dill.pkl")
		if err == nil || out != nil || strings.Contains(err.Error(), "secret_value") {
			t.Fatalf("diagnostic leaked input or returned partial output: %v", err)
		}
	}
}

func TestBoundedInputAndSchema(t *testing.T) {
	if _, err := Convert(strings.NewReader(strings.Repeat("x", MaxInputBytes+1)), "dill.pkl"); err == nil {
		t.Fatal("oversized input accepted")
	}
	if _, err := Convert(strings.NewReader("services: {a: {image: nginx}}"), "bad\nname"); err == nil {
		t.Fatal("invalid schema accepted")
	}
}
