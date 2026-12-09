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

func metricsEnvelope(req, id string) string {
	return fmt.Sprintf(`{"version":"brine.agent.read/1","requestId":%q,"data":{"containerId":%q,"observedAt":"2026-12-07T00:00:00Z","cpuBasisPoints":0,"memoryUsageBytes":"18446744073709551615","networkRxBytes":null,"networkTxBytes":"0"}}`, req, id)
}

func TestReadContainerMetrics(t *testing.T) {
	id := strings.Repeat("c", 64)
	for _, tc := range []struct {
		name, monitorCap, bearer, deploy string
		status, calls                    int
		oversized                        bool
		want                             error
	}{
		{"sample", "container-metrics-v1", "synthetic-monitor", "", 200, 2, false, nil},
		{"older agent", "container-memory-v1", "synthetic-monitor", "", 200, 1, false, ErrContainerMetricsUnsupported},
		{"busy", "container-metrics-v1", "synthetic-monitor", "", 429, 2, false, ErrProtocol},
		{"too large", "container-metrics-v1", "synthetic-monitor", "", 200, 2, true, ErrProtocol},
		{"forwarded Unix", "container-metrics-v1", "", "", 200, 0, false, ErrProtocol},
		{"deploy", "container-metrics-v1", "synthetic-monitor", "synthetic-deploy", 200, 0, false, ErrProtocol},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := &Client{binding: Binding{Generation: 4}, baseURL: "https://synthetic.test", bearer: tc.bearer, deployBearer: tc.deploy, epoch: testEpoch, epochCtx: context.Background(), forward: context.Background()}
			c.http = &http.Client{Transport: deploymentLookupTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Header.Get("Authorization") != "Bearer synthetic-monitor" {
					t.Fatal("wrong credential")
				}
				var body string
				status := http.StatusOK
				switch r.URL.Path {
				case "/v1/capabilities":
					if calls != 1 || r.Method != http.MethodGet {
						t.Fatal("unexpected discovery")
					}
					body = fmt.Sprintf(`{"schema":"dill.agent.capabilities.v1","monitor":["session","capabilities",%q],"deployment_grants":["container-metrics-v1"]}`, tc.monitorCap)
				case "/v1/container-metrics":
					req := r.Header.Get("X-Request-Id")
					if calls != 2 || r.Method != http.MethodPost || r.Header.Get("X-Agent-Epoch") != testEpoch || r.Header.Get("X-Brine-Binding") != "4" || r.Header.Get("Cache-Control") != "no-store" || !validRequestID(req) {
						t.Fatal("missing session binding")
					}
					var payload map[string]string
					if json.NewDecoder(r.Body).Decode(&payload) != nil || len(payload) != 1 || payload["containerId"] != id {
						t.Fatal("invalid request")
					}
					body, status = metricsEnvelope(req, id), tc.status
					if tc.oversized {
						body += strings.Repeat(" ", 1025)
					}
				default:
					t.Fatal("unexpected route")
				}
				return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
			got, err := c.ReadContainerMetrics(context.Background(), testEpoch, id)
			if !errors.Is(err, tc.want) || calls != tc.calls {
				t.Fatalf("err=%v calls=%d", err, calls)
			}
			if tc.want == nil {
				if got.ContainerID != id || got.ObservedAt.IsZero() || got.CPUBasisPoints == nil || *got.CPUBasisPoints != 0 || got.MemoryUsageBytes == nil || *got.MemoryUsageBytes != "18446744073709551615" || got.NetworkRxBytes != nil || got.NetworkTxBytes == nil || *got.NetworkTxBytes != "0" {
					t.Fatal("sample fields not preserved", got)
				}
			} else if got != (ContainerMetrics{}) {
				t.Fatal("failure retained sample")
			}
		})
	}
}

func TestParseContainerMetrics(t *testing.T) {
	id, req := strings.Repeat("c", 64), strings.Repeat("d", 32)
	valid := metricsEnvelope(req, id)
	for _, change := range []struct{ old, new string }{
		{req, strings.Repeat("e", 32)}, {id, strings.Repeat("b", 64)}, {`Z"`, `+00:00"`},
		{`"cpuBasisPoints":0`, `"cpuBasisPoints":9007199254740992`}, {`"cpuBasisPoints":0`, `"cpuBasisPoints":1.5`},
		{`18446744073709551615`, `18446744073709551616`}, {`"networkTxBytes":"0"`, `"networkTxBytes":"00"`},
		{`"networkTxBytes":"0"`, `"networkTxBytes":0`}, {`"networkTxBytes":"0"`, `"networkTxBytes":"-1"`},
		{`,"networkRxBytes":null`, ``}, {`"networkRxBytes":null`, `"networkRxBytes":null,"extra":null`},
		{`"networkRxBytes":null`, `"networkRxBytes":null,"networkRxBytes":"0"`},
	} {
		if _, err := parseContainerMetrics([]byte(strings.Replace(valid, change.old, change.new, 1)), req, id); !errors.Is(err, ErrProtocol) {
			t.Errorf("accepted %q → %q", change.old, change.new)
		}
	}
	allNull := strings.NewReplacer(`"cpuBasisPoints":0`, `"cpuBasisPoints":null`, `"18446744073709551615"`, `null`, `"networkTxBytes":"0"`, `"networkTxBytes":null`).Replace(valid)
	if got, err := parseContainerMetrics([]byte(allNull), req, id); err != nil || got.CPUBasisPoints != nil || got.MemoryUsageBytes != nil || got.NetworkRxBytes != nil || got.NetworkTxBytes != nil {
		t.Fatalf("valid observation with unavailable values rejected: %v", err)
	}
}
