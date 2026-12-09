package engine

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/docker/docker/client"
)

func TestContainerMetricsHTTP(t *testing.T) {
	tests := []struct {
		name, stats     string
		sample, cpu, rx bool
	}{
		{"zero", `{"read":"2024-01-01T00:00:00Z","cpu_stats":{"cpu_usage":{"total_usage":10},"system_cpu_usage":30,"online_cpus":2},"precpu_stats":{"cpu_usage":{"total_usage":10},"system_cpu_usage":20},"memory_stats":{"usage":0,"limit":0},"networks":{"eth0":{"rx_bytes":0,"tx_bytes":0}}}`, true, true, true},
		{"missing", `{}`, false, false, false},
		{"null", `null`, false, false, false},
		{"regressed", `{"read":"2024-01-01T00:00:00Z","cpu_stats":{"cpu_usage":{"total_usage":1},"system_cpu_usage":30,"online_cpus":1},"precpu_stats":{"cpu_usage":{"total_usage":2},"system_cpu_usage":20},"networks":{"a":{"rx_bytes":18446744073709551615},"b":{"rx_bytes":1}}}`, true, false, false},
		{"oversize", `{"padding":"` + strings.Repeat("x", 256*1024) + `"}`, false, false, false},
		{"malformed", `secret invalid`, false, false, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/json"):
					fmt.Fprint(w, `{"Id":"abc","State":{"Status":"running","Running":true},"Config":{},"RestartCount":0}`)
				case strings.HasSuffix(r.URL.Path, "/stats"):
					if r.Method != http.MethodGet || r.URL.Query().Get("stream") != "0" {
						t.Error("expected non-streaming stats")
					}
					fmt.Fprint(w, tc.stats)
				default:
					http.Error(w, "secret", http.StatusInternalServerError)
				}
			}))
			defer server.Close()
			cli, err := client.NewClientWithOpts(client.WithHost(server.URL), client.WithVersion("1.41"))
			if err != nil {
				t.Fatal(err)
			}
			defer cli.Close()
			m, err := (&DockerEngine{cli: cli}).ReadContainerMetrics(context.Background(), "abc")
			if err != nil {
				t.Fatal(err)
			}
			if m.RestartCount == nil || *m.RestartCount != 0 || m.HealthConfigured == nil || *m.HealthConfigured {
				t.Fatalf("inspect: %+v", m)
			}
			if m.SampleAvailable != tc.sample || (m.CPUPercent != nil) != tc.cpu || (m.NetworkRX != nil) != tc.rx {
				t.Fatalf("metrics: %+v", m)
			}
			if tc.name == "zero" && (*m.CPUPercent != 0 || *m.NetworkRX != 0 || m.MemoryUsage == nil || *m.MemoryUsage != 0 || m.MemoryLimit == nil) {
				t.Fatalf("zero lost: %+v", m)
			}
		})
	}
}

func TestContainerMetricsSanitizedInspectFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "secret", 500) }))
	defer server.Close()
	cli, err := client.NewClientWithOpts(client.WithHost(server.URL), client.WithVersion("1.41"))
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	_, err = (&DockerEngine{cli: cli}).ReadContainerMetrics(context.Background(), "abc")
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("unsanitized error: %v", err)
	}
}
