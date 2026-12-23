package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
)

func runtimeService() *config.Service {
	period, size := config.GracePeriod(45), int64(64<<20)
	return &config.Service{
		Image: "busybox", StopSignal: "SIGUSR1", StopGracePeriod: &period,
		Ulimits: map[string]config.Ulimit{"nofile": {Soft: 1024, Hard: 2048}, "memlock": {Soft: -1, Hard: -1}},
		Sysctls: map[string]string{"kernel.shmmax": "1000"}, TTY: true, StdinOpen: true, ShmSize: &size,
		DNS: []string{"10.0.0.53"}, DNSSearch: []string{"example.test"}, DNSOptions: []string{"ndots:2"},
	}
}

func TestRuntimeFieldCreateRequest(t *testing.T) {
	check := func(adapter string, got map[string]any, want string) {
		t.Helper()
		var expected map[string]any
		if err := json.Unmarshal([]byte(want), &expected); err != nil {
			t.Fatal(err)
		}
		for key, value := range expected {
			if !reflect.DeepEqual(got[key], value) {
				t.Errorf("%s %s = %#v, want %#v", adapter, key, got[key], value)
			}
		}
	}
	docker, _ := captureCreate(t, "docker", runtimeService())
	check("docker", docker, `{"StopSignal":"SIGUSR1","StopTimeout":45,"Tty":true,"OpenStdin":true}`)
	check("docker", docker["HostConfig"].(map[string]any), `{
		"Ulimits":[{"Name":"memlock","Soft":-1,"Hard":-1},{"Name":"nofile","Soft":1024,"Hard":2048}],
		"Sysctls":{"kernel.shmmax":"1000"},"ShmSize":67108864,
		"Dns":["10.0.0.53"],"DnsSearch":["example.test"],"DnsOptions":["ndots:2"]}`)
	podman, _ := captureCreate(t, "podman", runtimeService())
	// 10 is SIGUSR1 on Linux, whatever platform the test runs on.
	check("podman", podman, `{"stop_signal":10,"stop_timeout":45,"terminal":true,"stdin":true,
		"sysctl":{"kernel.shmmax":"1000"},"shm_size":67108864,
		"dns_server":["10.0.0.53"],"dns_search":["example.test"],"dns_option":["ndots:2"]}`)
	// -1 wraps to the unlimited value, which a float64 rounds to 2^64.
	check("podman", podman, `{"r_limits":[{"type":"memlock","soft":18446744073709551615,"hard":18446744073709551615},{"type":"nofile","soft":1024,"hard":2048}]}`)
}

func TestRuntimeFieldInspect(t *testing.T) {
	docker := `{"Id":"cid","Name":"/app","Config":{"StopSignal":"SIGUSR1","StopTimeout":45,"Tty":true,"OpenStdin":true},"State":{},"NetworkSettings":{},
	  "HostConfig":{"Ulimits":[{"Name":"nofile","Soft":1024,"Hard":2048}],"Sysctls":{"kernel.shmmax":"1000"},"ShmSize":67108864,
	    "Dns":["10.0.0.53"],"DnsSearch":["example.test"],"DnsOptions":["ndots:2"]}}`
	podman := `{"Id":"cid","Name":"app","Config":{"StopSignal":"SIGUSR1","StopTimeout":45,"Tty":true,"OpenStdin":true},"State":{},"NetworkSettings":{},
	  "HostConfig":{"Ulimits":[{"Name":"RLIMIT_NOFILE","Soft":1024,"Hard":2048}],"ShmSize":67108864,
	    "Dns":["10.0.0.53"],"DnsSearch":["example.test"],"DnsOptions":["ndots:2"]}}`
	for adapter, body := range map[string]string{"docker": docker, "podman": podman} {
		live, err := restartEngine(t, adapter, body).InspectConfig(context.Background(), "app")
		if err != nil {
			t.Fatalf("%s: %v", adapter, err)
		}
		if live.StopSignal != "SIGUSR1" || live.StopTimeout == nil || *live.StopTimeout != 45 || !live.TTY || !live.StdinOpen || live.ShmSize != 64<<20 ||
			live.Ulimits["nofile"] != (config.Ulimit{Soft: 1024, Hard: 2048}) ||
			!reflect.DeepEqual(live.DNS, []string{"10.0.0.53"}) || !reflect.DeepEqual(live.DNSSearch, []string{"example.test"}) || !reflect.DeepEqual(live.DNSOptions, []string{"ndots:2"}) {
			t.Errorf("%s: live = %+v", adapter, live)
		}
		if (adapter == "docker") != live.SysctlsKnown || (adapter == "docker") != (live.Sysctls["kernel.shmmax"] == "1000") {
			t.Errorf("%s: sysctls = %v known=%v", adapter, live.Sysctls, live.SysctlsKnown)
		}
	}
}

// Stopping sends no timeout, so the container's own grace period applies.
func TestStopServiceKeepsContainerGracePeriod(t *testing.T) {
	for _, adapter := range []string{"docker", "podman"} {
		var query []string
		engine := guardrailAdapterRaw(t, adapter, contextTransport(func(r *http.Request) (*http.Response, error) {
			if strings.HasSuffix(r.URL.Path, "/stop") {
				query = append(query, r.URL.RawQuery)
			}
			if r.Method == http.MethodGet {
				return contextResponse(r, http.StatusOK, `{"Id":"app","State":{"Running":false}}`), nil
			}
			return contextResponse(r, http.StatusNoContent, ""), nil
		}))
		if err := engine.StopService(context.Background(), "app"); err != nil {
			t.Fatalf("%s: %v", adapter, err)
		}
		if len(query) != 1 || strings.Contains(query[0], "t=") || strings.Contains(query[0], "timeout=") {
			t.Errorf("%s: stop query = %q", adapter, query)
		}
	}
}

// A TTY container's log stream has no multiplexing headers.
func TestDockerLogsWithTTY(t *testing.T) {
	engine := guardrailAdapterRaw(t, "docker", contextTransport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/json") {
			return contextResponse(r, http.StatusOK, `{"Config":{"Tty":true}}`), nil
		}
		return contextResponse(r, http.StatusOK, "terminal output\r\n"), nil
	}))
	var out bytes.Buffer
	if err := engine.Logs(context.Background(), "app", LogOptions{}, &out); err != nil || out.String() != "terminal output\r\n" {
		t.Fatalf("logs = %q, %v", out.String(), err)
	}
}
