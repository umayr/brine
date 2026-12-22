//go:build linux

package agentcmd

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/hostagent"
)

func TestObserveContainerMemory(t *testing.T) {
	id := strings.Repeat("a", 64)
	for _, tc := range []struct {
		name    string
		failure error
		calls   int32
	}{
		{"zero", nil, 3},
		{"daemon mismatch", errMemoryBinding, 1},
		{"closed connection", errMemoryUnavailable, 1},
		{"unmanaged", errMemoryNotFound, 2},
		{"wrong stats identity", errMemoryUnavailable, 3},
		{"missing usage", errMemoryUnavailable, 3},
		{"stale", errMemoryUnavailable, 3},
		{"oversize", errMemoryLimit, 3},
	} {
		for _, endpoint := range []string{"memory", "metrics"} {
			t.Run(endpoint+"/"+tc.name, func(t *testing.T) {
				dir, err := os.MkdirTemp("/tmp", "dill-memory-") // Unix socket paths have a short native limit.
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.RemoveAll(dir) })
				path := filepath.Join(dir, "engine.sock")
				listener, err := net.Listen("unix", path)
				if err != nil {
					t.Fatal(err)
				}
				var connections, calls atomic.Int32
				server := &http.Server{
					ConnState: func(_ net.Conn, s http.ConnState) {
						if s == http.StateNew {
							connections.Add(1)
						}
					},
					Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						calls.Add(1)
						if r.Method != http.MethodGet {
							t.Error("unexpected native write")
							w.WriteHeader(405)
							return
						}
						switch r.URL.Path {
						case "/info":
							daemon := "fixture"
							if tc.name == "daemon mismatch" {
								daemon = "other"
							}
							if tc.name == "closed connection" {
								w.Header().Set("Connection", "close")
							}
							_ = json.NewEncoder(w).Encode(map[string]string{"ID": daemon})
						case "/containers/" + id + "/json":
							managed := "true"
							if tc.name == "unmanaged" {
								managed = "false"
							}
							_ = json.NewEncoder(w).Encode(map[string]any{"Id": id, "Config": map[string]any{"Labels": map[string]string{"dill.managed": managed, "dill.stack": "stack", "dill.service": "app"}}})
						case "/containers/" + id + "/stats":
							if r.URL.RawQuery != "stream=0" {
								t.Error("request was not a single non-streaming read")
							}
							if tc.name == "oversize" {
								_, _ = w.Write([]byte(strings.Repeat(" ", memoryUpstreamLimit+1)))
								return
							}
							memory := map[string]uint64{"usage": 0}
							read, observedID := time.Now(), id
							if tc.name == "missing usage" {
								delete(memory, "usage")
							}
							if tc.name == "wrong stats identity" {
								observedID = strings.Repeat("b", 64)
							}
							if tc.name == "stale" {
								read = read.Add(-time.Minute)
							}
							_ = json.NewEncoder(w).Encode(map[string]any{
								"id": observedID, "read": read, "memory_stats": memory,
								"networks": map[string]any{"fixture0": map[string]uint64{"rx_bytes": 0, "tx_bytes": 123}},
							})
						default:
							t.Error("unexpected native path")
							w.WriteHeader(404)
						}
					}),
				}
				done := make(chan struct{})
				go func() { defer close(done); _ = server.Serve(listener) }()
				t.Cleanup(func() { _ = server.Close(); <-done })
				if endpoint == "memory" {
					got, err := observeContainerMemory(context.Background(), path, "fixture", id)
					if !errors.Is(err, tc.failure) {
						t.Fatalf("got error %v, want %v", err, tc.failure)
					}
					if tc.failure == nil && (got.UsageBytes != 0 || got.ObservedAt.IsZero()) {
						t.Fatalf("invalid zero observation: %+v", got)
					}
					if tc.failure != nil && got != (containerMemory{}) {
						t.Fatal("failure retained a sample")
					}
				} else {
					want := tc.failure
					if tc.name == "missing usage" {
						want = nil // Missing memory cannot invalidate other measurements.
					}
					got, err := observeContainerMetrics(context.Background(), path, "fixture", id)
					if !errors.Is(err, want) {
						t.Fatalf("got error %v, want %v", err, want)
					}
					if want == nil {
						if got.ObservedAt.IsZero() || got.CPUBasisPoints != nil || got.NetworkRxBytes == nil || *got.NetworkRxBytes != 0 || got.NetworkTxBytes == nil || *got.NetworkTxBytes != 123 {
							t.Fatalf("invalid metrics observation: %+v", got)
						}
						if tc.name == "missing usage" && got.MemoryUsageBytes != nil || tc.name == "zero" && (got.MemoryUsageBytes == nil || *got.MemoryUsageBytes != 0) {
							t.Fatalf("invalid memory reading: %+v", got)
						}
					} else if got != (hostagent.ContainerMetrics{}) {
						t.Fatal("failure retained a sample")
					}
				}
				if calls.Load() != tc.calls || connections.Load() != 1 {
					t.Fatalf("native calls=%d connections=%d", calls.Load(), connections.Load())
				}
			})
		}
	}
}
