package engine

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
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

func TestConsoleAdmission(t *testing.T) {
	id := strings.Repeat("a", 64)
	valid := func() container.InspectResponse {
		return container.InspectResponse{
			ContainerJSONBase: &container.ContainerJSONBase{ID: id, State: &container.State{Running: true}, HostConfig: &container.HostConfig{}},
			Config:            &container.Config{Labels: map[string]string{"io.brine.console": "allowed"}},
			Mounts:            []container.MountPoint{},
		}
	}
	if !consoleAdmitted(id, valid()) {
		t.Fatal("expected admission")
	}
	cases := map[string]func(*container.InspectResponse){
		"missing state":    func(c *container.InspectResponse) { c.State = nil },
		"missing mounts":   func(c *container.InspectResponse) { c.Mounts = nil },
		"wrong id":         func(c *container.InspectResponse) { c.ID = strings.Repeat("b", 64) },
		"paused":           func(c *container.InspectResponse) { c.State.Paused = true },
		"restarting":       func(c *container.InspectResponse) { c.State.Restarting = true },
		"missing opt-in":   func(c *container.InspectResponse) { delete(c.Config.Labels, "io.brine.console") },
		"empty dill label": func(c *container.InspectResponse) { c.Config.Labels["dill.any"] = "" },
		"privileged":       func(c *container.InspectResponse) { c.HostConfig.Privileged = true },
		"host pid":         func(c *container.InspectResponse) { c.HostConfig.PidMode = "host" },
		"shared network":   func(c *container.InspectResponse) { c.HostConfig.NetworkMode = "container:other" },
		"user namespace":   func(c *container.InspectResponse) { c.HostConfig.UsernsMode = "host" },
		"bind":             func(c *container.InspectResponse) { c.HostConfig.Binds = []string{"/a:/b"} },
		"mount":            func(c *container.InspectResponse) { c.HostConfig.Mounts = []mount.Mount{{}} },
		"capability":       func(c *container.InspectResponse) { c.HostConfig.CapAdd = []string{"SYS_ADMIN"} },
		"security option":  func(c *container.InspectResponse) { c.HostConfig.SecurityOpt = []string{"seccomp=unconfined"} },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			c := valid()
			mutate(&c)
			if consoleAdmitted(id, c) {
				t.Fatal("unexpected admission")
			}
		})
	}
	if consoleAdmitted(strings.ToUpper(id), valid()) {
		t.Fatal("uppercase ID admitted")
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

func TestConsoleGuardDoesNotUnwrapAlpha(t *testing.T) {
	g := &LifecycleGuard{Engine: &AlphaReadOnly{Engine: &DockerEngine{}}}
	if _, err := g.OpenContainerConsole(context.Background(), strings.Repeat("a", 64)); err == nil {
		t.Fatal("read-only wrapper must deny")
	}
}
