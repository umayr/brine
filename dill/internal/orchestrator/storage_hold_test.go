package orchestrator

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/docker/docker/client"

	"github.com/umayr/brine/dill/internal/config"
)

// created returns the body of the create request that a service causes.
func created(t *testing.T, engine Engine, setTransport func(http.RoundTripper), svc *config.Service, probe bool) string {
	t.Helper()
	body := ""
	setTransport(contextTransport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/containers/create") {
			b, _ := io.ReadAll(r.Body)
			body = string(b)
			return contextResponse(r, 500, `{"message":"stop here","cause":"stop here","response":500}`), nil
		}
		return contextResponse(r, 404, `{"message":"no","cause":"no","response":404}`), nil
	}))
	if probe {
		_ = engine.ProbeService(context.Background(), "web", svc, "app")
	} else {
		_, _ = engine.StartService(context.Background(), "web", svc, "app")
	}
	return body
}

func TestHoldMounts(t *testing.T) {
	marker := &config.StorageMarker{ID: "nas", File: ".m"}
	svc := &config.Service{Image: "busybox", Holds: []config.VolumeMount{
		{Type: "bind", Source: "/mnt/nas", Expect: marker},
		{Type: "volume", Source: "db", Expect: marker},
	}}
	docker := func(version string) (Engine, func(http.RoundTripper)) {
		transport := &switched{}
		cli, err := client.NewClientWithOpts(client.WithHost("http://localhost"), client.WithVersion(version), client.WithHTTPClient(&http.Client{Transport: transport}))
		if err != nil {
			t.Fatal(err)
		}
		return &DockerEngine{cli: cli}, func(r http.RoundTripper) { transport.RoundTripper = r }
	}
	podman := func(version string) (Engine, func(http.RoundTripper)) {
		p, conn := newVersionedTestEngine(t, context.Background(), version)
		return p, func(r http.RoundTripper) { conn.Client.Transport = r }
	}
	for name, c := range map[string]struct {
		engine       func(string) (Engine, func(http.RoundTripper))
		version      string
		bind, volume string // volume is empty where one file of it cannot be mounted
	}{
		"docker":       {docker, "1.45", `"Source":"/mnt/nas/.m","Target":"/.dill/storage/0","ReadOnly":true`, `"Subpath":".m"`},
		"older docker": {docker, "1.44", `"Source":"/mnt/nas/.m","Target":"/.dill/storage/0","ReadOnly":true`, ""},
		"podman":       {podman, "5.4.0", `"source":"/mnt/nas/.m"`, `"SubPath":".m"`},
		"older podman": {podman, "5.3.9", `"source":"/mnt/nas/.m"`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			engine, set := c.engine(c.version)
			body := created(t, engine, set, svc, false)
			if !strings.Contains(body, c.bind) {
				t.Errorf("no marker file of the folder in %s", body)
			}
			// All of the volume would show what is in it.
			if has := strings.Contains(body, "app_db"); has != (c.volume != "") || !strings.Contains(body, c.volume) {
				t.Errorf("the volume's marker in %s", body)
			}
			if body := created(t, engine, set, svc, true); body == "" || strings.Contains(body, "/.dill/") {
				t.Errorf("a probe mounts the marker file as a hold: %s", body)
			}
		})
	}
}

// The errors are what the engines recorded after a reboot without the storage.
func TestHeldBack(t *testing.T) {
	holds := []config.VolumeMount{hold("bind", "/mnt/nas", ".m")}
	for said, want := range map[string]bool{
		"": false,
		"runc create failed: unable to start container process: error during container init: failed to fulfil mount request: open /mnt/nas/.m: no such file or directory": true,
		"error while mounting volume '/var/lib/docker/volumes/files/_data': failed to mount local volume: mount :/export: connection refused":                             true,
		"crun: cannot stat `/mnt/nas/.m`: No such file or directory: OCI runtime attempted to invoke a command that was not found":                                        true,
		"no such file or directory": true,
		`runc create failed: unable to start container process: exec: "/app": stat /app: no such file or directory`: false,
		"driver failed programming external connectivity: address already in use":                                   false,
	} {
		if got := HeldBack(&LiveConfig{Holds: holds, StartError: said}); got != want {
			t.Errorf("%q: %v", said, got)
		}
	}
	if HeldBack(&LiveConfig{StartError: "no such file or directory"}) {
		t.Error("a container that holds nothing waits")
	}
}

type switched struct{ http.RoundTripper }

func TestStartsUnlessStopped(t *testing.T) {
	engine, conn := newContextTestEngine(t, context.Background())
	for body, want := range map[string]struct{ starts, fails bool }{
		`{"message":"should-start-on-boot is an invalid filter","cause":"should-start-on-boot is an invalid filter","response":500}`: {},
		`{"message":"database is locked","cause":"database is locked","response":500}`:                                               {fails: true},
		`[]`: {starts: true},
	} {
		conn.Client.Transport = contextTransport(func(r *http.Request) (*http.Response, error) {
			if body == `[]` {
				return contextResponse(r, 200, body), nil
			}
			return contextResponse(r, 500, body), nil
		})
		if starts, err := StartsUnlessStopped(context.Background(), engine); starts != want.starts || (err != nil) != want.fails {
			t.Errorf("%s: %v, %v", body, starts, err)
		}
	}
	if starts, err := StartsUnlessStopped(context.Background(), &DockerEngine{}); !starts || err != nil {
		t.Error("docker", starts, err)
	}
}
