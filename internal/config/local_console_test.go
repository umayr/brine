package config

import "testing"

func TestLocalConsoleConfig(t *testing.T) {
	for _, tt := range []struct {
		name, origin, socket, engine string
		noAuth, dev, secure, want    bool
	}{
		{name: "off", engine: "podman", noAuth: true, want: true},
		{name: "HTTPS", origin: "https://brine.example.test", socket: "unix:///run/docker.sock", engine: "docker", secure: true, want: true},
		{name: "loopback", origin: "http://127.0.0.1:4880", socket: "/run/docker.sock", engine: "docker", want: true},
		{name: "IPv6 loopback", origin: "http://[::1]:4880", socket: "/run/docker.sock", engine: "docker", want: true},
		{name: "no secure cookie", origin: "https://brine.example.test", socket: "/run/docker.sock", engine: "docker"},
		{name: "cleartext nonloopback", origin: "http://brine.example.test", socket: "/run/docker.sock", engine: "docker"},
		{name: "implicit socket", origin: "http://127.0.0.1:4880", engine: "docker"},
		{name: "tcp", origin: "http://127.0.0.1:4880", socket: "tcp://127.0.0.1:2375", engine: "docker"},
		{name: "unsafe path", origin: "http://127.0.0.1:4880", socket: "unix:///run/../docker.sock", engine: "docker"},
		{name: "origin path", origin: "http://127.0.0.1:4880/", socket: "/run/docker.sock", engine: "docker"},
		{name: "origin userinfo", origin: "http://operator@127.0.0.1:4880", socket: "/run/docker.sock", engine: "docker"},
		{name: "auth disabled", origin: "http://127.0.0.1:4880", socket: "/run/docker.sock", engine: "docker", noAuth: true},
		{name: "dev mode", origin: "http://127.0.0.1:4880", socket: "/run/docker.sock", engine: "docker", dev: true},
		// The switch is also for paired Docker hosts, so a Podman Brine may set it.
		{name: "Podman", origin: "http://127.0.0.1:4880", socket: "/run/podman.sock", engine: "podman", want: true},
		{name: "Podman without a socket", origin: "http://127.0.0.1:4880", engine: "podman", want: true},
		{name: "Podman with auth disabled", origin: "http://127.0.0.1:4880", engine: "podman", noAuth: true},
		{name: "Podman with a bad origin", origin: "http://brine.example.test", engine: "podman"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := &Config{LocalConsoleOrigin: tt.origin, EngineSocket: tt.socket, Engine: tt.engine, NoAuth: tt.noAuth, Dev: tt.dev, SecureCookies: tt.secure}
			if err := c.validateLocalConsole(); (err == nil) != tt.want {
				t.Fatalf("unexpected config result: %v", err)
			}
		})
	}
}
