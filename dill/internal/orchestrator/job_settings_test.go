package orchestrator

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
)

// A job's settings are asked of both engines as a service's are.
func TestJobSettingsCreateRequest(t *testing.T) {
	id := strings.Repeat("a", 64)
	memory, cpus, pids, yes, size := int64(256<<20), 1.5, 100, true, int64(1<<20)
	spec := JobSpec{Name: "dill-job-x", Image: "busybox", Command: []string{"true"}, Network: "app", Stack: "app",
		Labels: map[string]string{JobNameLabel: "audit"},
		Container: &config.Service{MemLimit: &memory, CPUs: &cpus, PidsLimit: &pids, Init: &yes,
			ExtraHosts: []config.ExtraHost{{Hostname: "host.docker.internal", Address: config.HostGateway}},
			Devices:    []config.Device{{HostPath: "/dev/fuse"}},
			Logging:    &config.Logging{Driver: "json-file", MaxSize: &size}},
		Networks: []config.ResolvedNetwork{{Declared: "back", EngineName: "app_back", Aliases: []string{"auditor"}}, {Declared: "shared", EngineName: "shared_default", External: true}},
	}
	for adapter, want := range map[string][]string{
		"docker": {`"Memory":268435456`, `"NanoCpus":1500000000`, `"PidsLimit":100`, `"Init":true`, `"ExtraHosts":["host.docker.internal:host-gateway"]`,
			`"PathOnHost":"/dev/fuse"`, `"max-size":"1048576"`, `"NetworkMode":"app_back"`, `"app_back":{`, `"Aliases":["auditor"]`, `"shared_default":{`, `"RestartPolicy":{"Name":"no"`},
		"podman": {`"limit":268435456`, `"quota":150000`, `"limit":100`, `"init":true`, `"hostadd":["host.docker.internal:host-gateway"]`,
			`"path":"/dev/fuse:/dev/fuse:rwm"`, `"size":1048576`, `"app_back":{`, `"aliases":["auditor"]`, `"shared_default":{`},
	} {
		var body json.RawMessage
		engine := guardrailAdapterRaw(t, adapter, contextTransport(func(r *http.Request) (*http.Response, error) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/containers/create"):
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				return contextResponse(r, http.StatusCreated, `{"Id":"`+id+`"}`), nil
			case strings.Contains(r.URL.Path, "/images/"):
				return contextResponse(r, 200, `{"Id":"sha256:img","Os":"linux","Architecture":"amd64"}`), nil
			}
			return contextResponse(r, http.StatusNoContent, ""), nil
		})).(JobEngine)
		if _, err := engine.CreateJob(context.Background(), spec); err != nil {
			t.Fatalf("%s: %v", adapter, err)
		}
		for _, part := range want {
			if !strings.Contains(string(body), part) {
				t.Errorf("%s: no %s in %s", adapter, part, body)
			}
		}
	}
}
