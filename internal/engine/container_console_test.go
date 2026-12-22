package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/client"
)

func TestConsoleSocket(t *testing.T) {
	for _, tc := range []struct {
		host string
		want bool
	}{
		{"unix:///var/run/docker.sock", true}, {"tcp://localhost:2375", false},
		{"unix://host/run/docker.sock", false}, {"unix:///run/../docker.sock", false},
		{"unix:///run/docker.sock?x=1", false}, {"unix://relative", false},
	} {
		if got := consoleSocket(tc.host); got != tc.want {
			t.Errorf("consoleSocket(%q) = %v", tc.host, got)
		}
	}
}

func consoleInspect(id string) container.InspectResponse {
	return container.InspectResponse{
		ContainerJSONBase: &container.ContainerJSONBase{ID: id, State: &container.State{Running: true}, HostConfig: &container.HostConfig{}},
		Config:            &container.Config{},
		Mounts:            []container.MountPoint{},
	}
}

func TestConsoleAdmission(t *testing.T) {
	id := strings.Repeat("a", 64)
	const socket = "/srv/engine/api.sock"
	mounted := func(source, target string) func(*container.InspectResponse) {
		return func(c *container.InspectResponse) {
			c.Mounts = []container.MountPoint{{Source: source, Destination: target}}
		}
	}
	for name, tc := range map[string]struct {
		change func(*container.InspectResponse)
		want   error
	}{
		"plain": {func(*container.InspectResponse) {}, nil},
		// What a Dill stack and Podman report for an ordinary container.
		"managed with mounts and capabilities": {func(c *container.InspectResponse) {
			c.Config.Labels = map[string]string{"dill.stack": "app"}
			c.HostConfig.CapAdd, c.HostConfig.SecurityOpt = []string{"NET_ADMIN"}, []string{"no-new-privileges"}
			c.HostConfig.NetworkMode, c.HostConfig.IpcMode, c.HostConfig.CgroupnsMode = "app_default", "shareable", "host"
			c.HostConfig.PidMode, c.HostConfig.UTSMode = "private", "private"
			c.Mounts = []container.MountPoint{{Source: "/var/lib/docker/volumes/data/_data", Destination: "/data"}, {Source: "/var/log", Destination: "/logs"}, {Destination: "/tmp"}}
		}, nil},
		"missing state":   {func(c *container.InspectResponse) { c.State = nil }, ErrConsoleUnavailable},
		"missing mounts":  {func(c *container.InspectResponse) { c.Mounts = nil }, ErrConsoleUnavailable},
		"wrong id":        {func(c *container.InspectResponse) { c.ID = strings.Repeat("b", 64) }, ErrConsoleUnavailable},
		"stopped":         {func(c *container.InspectResponse) { c.State.Running = false }, ErrConsoleNotRunning},
		"paused":          {func(c *container.InspectResponse) { c.State.Paused = true }, ErrConsoleNotRunning},
		"restarting":      {func(c *container.InspectResponse) { c.State.Restarting = true }, ErrConsoleNotRunning},
		"privileged":      {func(c *container.InspectResponse) { c.HostConfig.Privileged = true }, ErrConsolePrivileged},
		"host network":    {func(c *container.InspectResponse) { c.HostConfig.NetworkMode = "host" }, ErrConsoleHostNamespace},
		"host pid":        {func(c *container.InspectResponse) { c.HostConfig.PidMode = "host" }, ErrConsoleHostNamespace},
		"host ipc":        {func(c *container.InspectResponse) { c.HostConfig.IpcMode = "host" }, ErrConsoleHostNamespace},
		"host uts":        {func(c *container.InspectResponse) { c.HostConfig.UTSMode = "host" }, ErrConsoleHostNamespace},
		"host user":       {func(c *container.InspectResponse) { c.HostConfig.UsernsMode = "host" }, ErrConsoleHostNamespace},
		"docker socket":   {mounted("/var/run/docker.sock", "/var/run/docker.sock"), ErrConsoleEngineSocket},
		"renamed socket":  {mounted("/run/docker.sock", "/engine"), ErrConsoleEngineSocket},
		"desktop socket":  {mounted("/run/host/docker.raw", "/var/run/docker.sock"), ErrConsoleEngineSocket},
		"own socket":      {mounted(socket, "/engine"), ErrConsoleEngineSocket},
		"socket's folder": {mounted("/srv/engine", "/engine"), ErrConsoleEngineSocket},
		"run folder":      {mounted("/var/run", "/host-run"), ErrConsoleEngineSocket},
		"host root":       {mounted("/", "/host"), ErrConsoleEngineSocket},
		"podman folder":   {mounted("/run/podman/", "/podman"), ErrConsoleEngineSocket},
		"rootless podman": {mounted("/run/user/1000/podman", "/podman"), ErrConsoleEngineSocket},
	} {
		t.Run(name, func(t *testing.T) {
			c := consoleInspect(id)
			tc.change(&c)
			if err := consoleAdmitted(id, c, socket); err != tc.want {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
	if consoleAdmitted(strings.ToUpper(id), consoleInspect(id), socket) == nil {
		t.Fatal("uppercase ID admitted")
	}
}

// TestConsoleShell drives a daemon that has only the named programs.
func TestConsoleShell(t *testing.T) {
	id := strings.Repeat("a", 64)
	for name, tc := range map[string]struct {
		has        []string
		statStatus int
		shell      string
		want       error
	}{
		"bash first":   {has: []string{"/bin/bash", "/bin/sh"}, shell: "/bin/bash"},
		"sh":           {has: []string{"/bin/sh"}, shell: "/bin/sh"},
		"neither":      {want: ErrConsoleNoShell},
		"stat failing": {statStatus: 500, want: ErrConsoleUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			dir, err := os.MkdirTemp("/tmp", "con") // a unix socket path is short
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(dir)
			listener, err := net.Listen("unix", filepath.Join(dir, "e.sock"))
			if err != nil {
				t.Fatal(err)
			}
			var ran []string
			server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case strings.HasSuffix(r.URL.Path, "/json"):
					_ = json.NewEncoder(w).Encode(consoleInspect(id))
				case strings.HasSuffix(r.URL.Path, "/archive"):
					if tc.statStatus != 0 {
						w.WriteHeader(tc.statStatus)
						return
					}
					for _, p := range tc.has {
						if p == r.URL.Query().Get("path") {
							w.Header().Set("X-Docker-Container-Path-Stat", "e30=") // {}
							return
						}
					}
					w.WriteHeader(http.StatusNotFound)
				case strings.HasSuffix(r.URL.Path, "/exec"):
					var body container.ExecOptions
					_ = json.NewDecoder(r.Body).Decode(&body)
					ran = body.Cmd
					w.WriteHeader(http.StatusInternalServerError) // far enough
				}
			})}
			go func() { _ = server.Serve(listener) }()
			defer server.Close()
			cli, err := client.NewClientWithOpts(client.WithHost("unix://"+listener.Addr().String()), client.WithVersion("1.45"))
			if err != nil {
				t.Fatal(err)
			}
			defer cli.Close()
			_, err = (&DockerEngine{cli: cli}).OpenContainerConsole(t.Context(), id)
			if tc.shell != "" {
				if len(ran) != 2 || ran[0] != tc.shell || ran[1] != "-i" {
					t.Fatalf("ran %q, want %s", ran, tc.shell)
				}
			} else if !errors.Is(err, tc.want) || ran != nil {
				t.Fatalf("got %v and ran %q, want %v", err, ran, tc.want)
			}
		})
	}
}

func TestConsoleStreamCancellationClosesAttachment(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client, daemon := net.Pipe()
	defer daemon.Close()
	s := newConsoleStream(ctx, types.NewHijackedResponse(client, ""))
	defer s.Close()
	if err := client.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	cancel()
	buf := make([]byte, 1)
	if _, err := s.Read(buf); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("read after cancellation = %v, want closed pipe", err)
	}
}

func TestConsoleStreamResizesUntilClosed(t *testing.T) {
	client, daemon := net.Pipe()
	defer daemon.Close()
	s := newConsoleStream(t.Context(), types.NewHijackedResponse(client, ""))
	var got [][2]uint
	if err := s.ResizeConsole(t.Context(), 120, 40); err == nil {
		t.Fatal("a stream without an exec to resize accepted a size")
	}
	s.resize = func(_ context.Context, columns, rows uint) error {
		got = append(got, [2]uint{columns, rows})
		return nil
	}
	if err := s.ResizeConsole(t.Context(), 120, 40); err != nil {
		t.Fatal(err)
	}
	if err := s.ResizeConsole(t.Context(), 0, 40); err == nil {
		t.Fatal("a size without columns was accepted")
	}
	s.Close()
	if err := s.ResizeConsole(t.Context(), 100, 30); err == nil {
		t.Fatal("a closed stream accepted a size")
	}
	if len(got) != 1 || got[0] != [2]uint{120, 40} {
		t.Fatalf("resized %v", got)
	}
}
