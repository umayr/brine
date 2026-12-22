package orchestrator

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/docker/docker/client"
)

// guardrailAdapter is guardrailAdapterRaw with every image present.
func guardrailAdapter(t *testing.T, adapter string, transport contextTransport) Engine {
	t.Helper()
	return guardrailAdapterRaw(t, adapter, contextTransport(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/images/") {
			return contextResponse(r, 200, `{"Id":"prepared-image","Config":{}}`), nil
		}
		return transport(r)
	}))
}

// guardrailAdapterRaw is a real adapter whose engine is the transport.
func guardrailAdapterRaw(t *testing.T, adapter string, transport contextTransport) Engine {
	t.Helper()
	if adapter == "podman" {
		p, conn := newContextTestEngine(t, context.Background())
		conn.Client.Transport = transport
		return p
	}
	cli, err := client.NewClientWithOpts(client.WithHost("http://localhost"), client.WithVersion("1.43"), client.WithHTTPClient(&http.Client{Transport: transport}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cli.Close() })
	return &DockerEngine{cli: cli}
}
