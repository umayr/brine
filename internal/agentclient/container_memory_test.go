package agentclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestReadContainerMemory(t *testing.T) {
	id := strings.Repeat("c", 64)
	for _, tc := range []struct {
		name            string
		capable         bool
		forward, deploy bool
		status, calls   int
		want            error
	}{
		{"sample", true, false, false, 200, 2, nil},
		{"older agent", false, false, false, 200, 1, ErrContainerMemoryUnsupported},
		{"monitor unavailable", true, false, false, 503, 2, ErrProtocol},
		{"forwarded Unix", true, true, false, 200, 0, ErrProtocol},
		{"deployment credential", true, false, true, 200, 0, ErrProtocol},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			c := &Client{binding: Binding{Generation: 4}, baseURL: "https://synthetic.test", bearer: "fixture-monitor", epoch: testEpoch, epochCtx: context.Background(), forward: context.Background()}
			if tc.forward {
				c.bearer = ""
			}
			if tc.deploy {
				c.deployBearer = "fixture-deploy"
			}
			c.http = &http.Client{Transport: deploymentLookupTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Header.Get("Authorization") != "Bearer fixture-monitor" {
					t.Fatal("wrong credential used")
				}
				var body string
				status := 200
				switch r.URL.Path {
				case "/v1/capabilities":
					if r.Method != http.MethodGet {
						t.Fatal("discovery method changed")
					}
					optional := ""
					if tc.capable {
						optional = `,"container-memory-v1"`
					}
					body = `{"schema":"dill.agent.capabilities.v1","monitor":["session","capabilities"` + optional + `],"deployment_grants":["container-memory-v1"]}`
				case "/v1/container-memory":
					if r.Method != http.MethodPost || r.Header.Get("X-Agent-Epoch") != testEpoch || r.Header.Get("X-Brine-Binding") != "4" || r.Header.Get("Cache-Control") != "no-store" || !validRequestID(r.Header.Get("X-Request-Id")) {
						t.Fatal("missing session binding")
					}
					var p map[string]string
					if json.NewDecoder(r.Body).Decode(&p) != nil || len(p) != 1 || p["containerId"] != id {
						t.Fatal("invalid request data")
					}
					status = tc.status
					body = fmt.Sprintf(`{"version":"brine.agent.read/1","requestId":%q,"data":{"containerId":%q,"observedAt":"2026-12-07T00:00:00Z","memoryUsageBytes":0}}`, r.Header.Get("X-Request-Id"), id)
				default:
					t.Fatal("unexpected route")
				}
				return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
			got, err := c.ReadContainerMemory(context.Background(), testEpoch, id)
			if !errors.Is(err, tc.want) || calls != tc.calls {
				t.Fatalf("error=%v calls=%d", err, calls)
			}
			if tc.want == nil && (got.ContainerID != id || got.ObservedAt.IsZero() || got.MemoryUsageBytes != 0) {
				t.Fatal("zero sample not preserved", got)
			}
			if tc.want != nil && got != (ContainerMemory{}) {
				t.Fatal("error retained a sample")
			}
		})
	}
}

func TestParseContainerMemoryRejectsInvalidEvidence(t *testing.T) {
	id := strings.Repeat("c", 64)
	req := strings.Repeat("d", 32)
	valid := fmt.Sprintf(`{"version":"brine.agent.read/1","requestId":%q,"data":{"containerId":%q,"observedAt":"2026-12-07T00:00:00Z","memoryUsageBytes":0}}`, req, id)
	for _, change := range []struct{ old, new string }{
		{req, strings.Repeat("e", 32)}, {id, strings.Repeat("a", 64)},
		{`,"memoryUsageBytes":0`, ``}, {`:0`, `:null`}, {`:0`, `:9007199254740992`},
		{`Z"`, `+00:00"`}, {`"memoryUsageBytes":0`, `"memoryUsageBytes":0,"memoryUsageBytes":1`},
	} {
		body := strings.Replace(valid, change.old, change.new, 1)
		if _, err := parseContainerMemory([]byte(body), req, id); !errors.Is(err, ErrProtocol) {
			t.Errorf("accepted change %q → %q", change.old, change.new)
		}
	}
}
