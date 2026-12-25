package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/docker/docker/client"
	"github.com/umayr/brine/dill/internal/config"
)

type infoTransport struct {
	options []string
	calls   *[]string
}

func (i infoTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	*i.calls = append(*i.calls, r.Method+" "+r.URL.Path)
	body, _ := json.Marshal(map[string]any{"OSType": "linux", "SecurityOptions": i.options})
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(string(body))), Request: r}, nil
}

func secretService() *config.Service {
	return &config.Service{Image: "image", Secrets: []config.SecretGrant{{Name: "db", Target: "/run/secrets/db", Mode: 0400}}}
}

func resolvedContext() context.Context {
	return config.WithSecretFiles(context.Background(), config.SecretFiles{Dir: "/run/dill/secrets/app", Mounts: map[string][]config.ResolvedSecret{
		"web": {{Name: "db", Source: "file", Revision: "f1", Target: "/run/secrets/db", Mode: 0400, HostPath: "/run/dill/secrets/app/db"}},
	}})
}

func TestSecretFilesNeedRootfulUnmappedDocker(t *testing.T) {
	for _, tc := range []struct {
		options []string
		ok      bool
	}{
		{[]string{"name=seccomp,profile=builtin"}, true},
		{[]string{"name=seccomp", "name=rootless"}, false},
		{[]string{"name=userns"}, false},
		{nil, false},
	} {
		var calls []string
		cli, err := client.NewClientWithOpts(client.WithHost("http://engine"), client.WithHTTPClient(&http.Client{Transport: infoTransport{tc.options, &calls}}), client.WithAPIVersionNegotiation())
		if err != nil {
			t.Fatal(err)
		}
		engine := &DockerEngine{cli: cli}
		err = engine.SecretFilesSupported(context.Background())
		if tc.ok != (err == nil) || !tc.ok && !errors.Is(err, ErrSecretFilesUnsupported) {
			t.Fatal(tc.options, err)
		}
		if tc.ok {
			continue
		}
		calls = nil
		if _, err := engine.StartService(resolvedContext(), "web", secretService(), "app", StartOptions{}); !errors.Is(err, ErrSecretFilesUnsupported) {
			t.Fatal(err)
		}
		for _, call := range calls {
			if !strings.HasSuffix(call, "/info") && !strings.HasSuffix(call, "/_ping") {
				t.Fatal("unsupported engine was mutated:", calls)
			}
		}
	}
}

func TestSecretServiceNeedsResolvedFiles(t *testing.T) {
	for name, ctx := range map[string]context.Context{
		"none":          context.Background(),
		"other service": config.WithSecretFiles(context.Background(), config.SecretFiles{Dir: "/x"}),
	} {
		for _, engine := range []Engine{&DockerEngine{}, &PodmanEngine{}} {
			if _, err := engine.StartService(ctx, "web", secretService(), "app", StartOptions{}); !errors.Is(err, config.ErrSecretUnavailable) {
				t.Fatal(name, err)
			}
		}
	}
}
