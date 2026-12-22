package orchestrator

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/docker/docker/client"
	"github.com/umayr/brine/dill/internal/config"
)

func storageJobSpec() JobSpec {
	return JobSpec{
		Name: "app_job_migrate_1234", Image: "example/migrate:1", Command: []string{"true"}, Network: "app", Stack: "app",
		Labels: map[string]string{JobNameLabel: "migrate"},
		Mounts: []config.VolumeMount{
			{Type: "volume", Source: "state", Target: "/state", External: true, Declaration: &config.VolumeDeclaration{Ownership: config.VolumeExternal}},
			{Type: "bind", Source: "/srv/data", Target: "/data", ReadOnly: true},
			{Type: "tmpfs", Target: "/scratch", Tmpfs: &config.TmpfsOptions{}},
		},
		Secrets: []config.ResolvedSecret{{Name: "db", Target: "/run/secrets/db", HostPath: "/run/dill/secrets/app/db"}},
	}
}

// jobCreateEngines returns each adapter over a fake engine that records the
// container create request. rootless is what the engine says about itself.
func jobCreateEngines(t *testing.T, rootless bool, body *string) map[string]JobEngine {
	t.Helper()
	id := strings.Repeat("a", 64)
	serve := func(r *http.Request) (*http.Response, error) {
		status, out := 200, `{}`
		switch path := r.URL.Path; {
		case strings.HasSuffix(path, "/info"):
			options, podman := `["name=seccomp"]`, "false"
			if rootless {
				options, podman = `["name=rootless"]`, "true"
			}
			out = `{"OSType":"linux","SecurityOptions":` + options + `,"host":{"security":{"rootless":` + podman + `}}}`
		case strings.Contains(path, "/images/"):
			out = `{"Id":"sha256:one","Os":"linux","Architecture":"amd64"}`
		case strings.Contains(path, "/volumes/"):
			out = `{"Name":"state","Driver":"local"}`
		case r.Method == http.MethodPost && strings.HasSuffix(path, "/containers/create"):
			data, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			*body = string(data)
			status, out = 201, `{"Id":"`+id+`"}`
		default:
			t.Errorf("unexpected request %s %s", r.Method, path)
		}
		response := contextResponse(r, status, out)
		response.Header.Set("Content-Type", "application/json")
		return response, nil
	}
	cli, err := client.NewClientWithOpts(client.WithHost("http://localhost"), client.WithVersion("1.44"), client.WithHTTPClient(&http.Client{Transport: contextTransport(serve)}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cli.Close() })
	podman, conn := newContextTestEngine(t, context.Background())
	conn.Client.Transport = contextTransport(serve)
	return map[string]JobEngine{"docker": &DockerEngine{cli: cli}, "podman": podman}
}

func TestJobContainersMountAsServicesDo(t *testing.T) {
	var body string
	want := map[string][]string{
		"docker": {
			`{"Type":"volume","Source":"state","Target":"/state"`,
			`{"Type":"bind","Source":"/srv/data","Target":"/data","ReadOnly":true`,
			`"/scratch"`,
			`{"Type":"bind","Source":"/run/dill/secrets/app/db","Target":"/run/secrets/db","ReadOnly":true`,
		},
		"podman": {
			`"volumes":[{"Name":"state","Dest":"/state"`,
			`{"destination":"/data","type":"bind","source":"/srv/data","options":["ro"]}`,
			`"destination":"/scratch","type":"tmpfs"`,
			`{"destination":"/run/secrets/db","type":"bind","source":"/run/dill/secrets/app/db","options":["ro"]}`,
			`"userns":{"nsmode":"host"}`,
		},
	}
	for name, engine := range jobCreateEngines(t, false, &body) {
		body = ""
		if _, err := engine.CreateJob(context.Background(), storageJobSpec()); err != nil {
			t.Fatal(name, err)
		}
		for _, part := range want[name] {
			if !strings.Contains(body, part) {
				t.Errorf("%s: request lacks %s\n%s", name, part, body)
			}
		}
	}
}

func TestJobSecretFilesNeedASupportedEngine(t *testing.T) {
	var body string
	for name, engine := range jobCreateEngines(t, true, &body) {
		if _, err := engine.CreateJob(context.Background(), storageJobSpec()); !errors.Is(err, ErrSecretFilesUnsupported) || body != "" {
			t.Fatal(name, err, body)
		}
	}
}

func TestRejectedJobSpecNamesTheJob(t *testing.T) {
	err := &ProbeError{Service: "migrate", Field: "mounts", Job: true, cause: errors.New("no such file")}
	if !strings.HasPrefix(err.Error(), `job "migrate": the engine rejected mounts`) {
		t.Fatal(err)
	}
}
