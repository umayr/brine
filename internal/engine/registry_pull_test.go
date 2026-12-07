package engine

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/registry"
	"github.com/docker/docker/client"
)

type pullProbe struct {
	Engine
	calls int
}

func (p *pullProbe) PullImageWithRegistryCredentials(_ context.Context, _ string, _ RegistryPullCredentials) (io.ReadCloser, error) {
	p.calls++
	return io.NopCloser(strings.NewReader("")), nil
}

func TestRegistryPullScope(t *testing.T) {
	c := RegistryPullCredentials{Registry: "registry.example:5000", Username: "synthetic-user", Password: "synthetic-marker"}
	probe := &pullProbe{}
	guard := &LifecycleGuard{Engine: probe}
	cases := []struct{ ref, registry string }{
		{"ubuntu", "registry.example:5000"}, {"other.example/repo", "registry.example:5000"},
		{"docker.io/library/ubuntu", "docker.io"}, {"index.docker.io/repo", "index.docker.io"},
		{"registry-1.docker.io/repo", "registry-1.docker.io"}, {"127.0.0.1:5000/repo", "127.0.0.1:5000"},
		{"localhost/repo", "localhost"}, {"registry.example:0/repo", "registry.example:0"},
		{"registry.example:65536/repo", "registry.example:65536"}, {"registry.example:/repo", "registry.example:"},
		{"https://registry.example/repo", "https://registry.example"}, {"user@registry.example/repo", "user@registry.example"},
		{"bad_.example/repo", "bad_.example"}, {"registry.example/repo ", "registry.example"},
		{"registry.example/INVALID", "registry.example"}, {"registry.example/path/repo", "registry.example/path"},
	}
	for _, tc := range cases {
		t.Run(tc.ref+"_"+tc.registry, func(t *testing.T) {
			cc := c
			cc.Registry = tc.registry
			r, err := guard.PullImageWithRegistryCredentials(context.Background(), tc.ref, cc)
			if r != nil {
				r.Close()
			}
			if err == nil || strings.Contains(err.Error(), c.Password) {
				t.Fatal("expected sanitized error")
			}
		})
	}
	if probe.calls != 0 {
		t.Fatalf("invalid scope invoked engine %d times", probe.calls)
	}
	r, err := guard.PullImageWithRegistryCredentials(context.Background(), "registry.example:5000/team/image:tag", c)
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
	if probe.calls != 1 {
		t.Fatal("valid request not forwarded")
	}
	if _, ok := any(&AlphaReadOnly{Engine: probe}).(RegistryCredentialPuller); ok {
		t.Fatal("read-only boundary exposes capability")
	}
	if _, err := (&LifecycleGuard{Engine: &AlphaReadOnly{Engine: probe}}).PullImageWithRegistryCredentials(context.Background(), "registry.example:5000/team/image:tag", c); err == nil {
		t.Fatal("capability bypassed read-only boundary")
	}
}

func TestDockerRegistryPullRequest(t *testing.T) {
	const marker = "synthetic-marker"
	var got registry.AuthConfig
	var fromImage string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fromImage = r.URL.Query().Get("fromImage")
		raw, err := base64.URLEncoding.DecodeString(r.Header.Get("X-Registry-Auth"))
		if err != nil {
			t.Error("invalid auth header")
			w.WriteHeader(500)
			return
		}
		if json.Unmarshal(raw, &got) != nil {
			t.Error("invalid auth payload")
			w.WriteHeader(500)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "{}")
	}))
	defer server.Close()
	cli, err := client.NewClientWithOpts(client.WithHost(server.URL), client.WithVersion("1.44"))
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	d := &DockerEngine{cli: cli}
	r, err := d.PullImageWithRegistryCredentials(context.Background(), "registry.example:5000/team/image:tag", RegistryPullCredentials{Registry: "registry.example:5000", Username: "synthetic-user", Password: marker})
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
	if got.Username != "synthetic-user" || got.Password != marker || got.ServerAddress != "registry.example:5000" {
		t.Fatal("unexpected decoded authentication")
	}
	if fromImage != "registry.example:5000/team/image" {
		t.Fatalf("unexpected image query: %q", fromImage)
	}
}
