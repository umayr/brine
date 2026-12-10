//go:build linux || darwin

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func newGate(t *testing.T) *gate {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return &gate{arm: filepath.Join(dir, "arm"), event: filepath.Join(dir, "event"), counts: filepath.Join(dir, "counts"), wait: time.Second}
}
func arm(t *testing.T, g *gate, id string) {
	t.Helper()
	if err := writeNew(g.arm, []byte(id+"\n")); err != nil {
		t.Fatal(err)
	}
}
func count(t *testing.T, g *gate, id string) int {
	t.Helper()
	data, err := privateRead(g.counts)
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]int
	if json.Unmarshal(data, &values) != nil {
		t.Fatal("counts unreadable")
	}
	return values[id]
}
func waitEvent(t *testing.T, g *gate, id string) {
	t.Helper()
	deadline := time.After(time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-deadline:
			t.Fatal("no post-204 event")
		case <-tick.C:
			data, err := privateRead(g.event)
			if err == nil {
				if string(data) != id+"\n" {
					t.Fatal("wrong immutable event")
				}
				return
			}
		}
	}
}

func TestResponseGateHoldsOnlyPost204WithoutReplay(t *testing.T) {
	for _, ending := range []string{"cancel", "timeout"} {
		t.Run(ending, func(t *testing.T) {
			g := newGate(t)
			if ending == "timeout" {
				g.wait = 50 * time.Millisecond
			}
			id := strings.Repeat("a", 64)
			arm(t, g, id)
			var calls atomic.Int32
			handler := g.handler(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method != "POST" || r.URL.Path != "/v1.43/containers/"+id+"/stop" {
					t.Error("wrong upstream Stop")
				}
				if _, err := os.Lstat(g.event); !os.IsNotExist(err) {
					t.Error("event preceded actual upstream result")
				}
				calls.Add(1)
				return &http.Response{StatusCode: 204, Header: make(http.Header), Body: http.NoBody, Request: r}, nil
			}))
			proxy := httptest.NewServer(handler)
			defer proxy.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			req, _ := http.NewRequestWithContext(ctx, "POST", proxy.URL+"/v1.43/containers/"+id+"/stop?t=2", nil)
			done := make(chan *http.Response, 1)
			go func() { resp, _ := proxy.Client().Do(req); done <- resp }()
			waitEvent(t, g, id)
			if count(t, g, id) != 1 || calls.Load() != 1 {
				t.Fatal("not exactly one upstream Stop")
			}
			if ending == "cancel" {
				select {
				case resp := <-done:
					if resp != nil {
						resp.Body.Close()
					}
					t.Fatal("reply escaped the gate before cancellation")
				default:
				}
				cancel()
			}
			select {
			case resp := <-done:
				if ending == "cancel" && resp != nil {
					resp.Body.Close()
					t.Fatal("canceled gate produced response")
				}
				if resp != nil {
					defer resp.Body.Close()
					if resp.StatusCode != 502 {
						t.Fatal("timeout manufactured success")
					}
				}
			case <-time.After(time.Second):
				t.Fatal("gate failed to end")
			}
			if calls.Load() != 1 {
				t.Fatal("transport gate replayed Stop")
			}
		})
	}
}

func TestGateRefusalsAndTransparentResponses(t *testing.T) {
	id := strings.Repeat("b", 64)
	for _, status := range []int{204, 304, 404, 500} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			g := newGate(t)
			if status != 204 {
				arm(t, g, id)
			}
			var calls atomic.Int32
			handler := g.handler(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				return &http.Response{StatusCode: status, Header: make(http.Header), Body: http.NoBody, Request: r}, nil
			}))
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest("POST", "http://fixture/containers/"+id+"/stop", nil))
			if w.Code != status || calls.Load() != 1 || count(t, g, id) != 1 {
				t.Fatal("unarmed/non-204 result changed or replayed")
			}
			if _, err := os.Lstat(g.event); !os.IsNotExist(err) {
				t.Fatal("unarmed/non-204 wrote effect marker")
			}
		})
	}
	for _, bad := range []string{"mismatch", "mode", "symlink", "hardlink", "oversize", "malformed", "counts-symlink", "orphan-counts-slot", "name"} {
		t.Run(bad, func(t *testing.T) {
			g := newGate(t)
			arm(t, g, id)
			path := "/containers/" + id + "/stop"
			switch bad {
			case "mismatch":
				os.WriteFile(g.arm, []byte(strings.Repeat("c", 64)+"\n"), 0600)
			case "mode":
				os.Chmod(g.arm, 0644)
			case "symlink":
				os.Rename(g.arm, g.arm+".original")
				os.Symlink(g.arm+".original", g.arm)
			case "hardlink":
				os.Link(g.arm, g.arm+".copy")
			case "oversize":
				os.WriteFile(g.arm, []byte(strings.Repeat("b", 4097)), 0600)
			case "malformed":
				os.WriteFile(g.arm, []byte(id), 0600)
			case "counts-symlink":
				os.Symlink(g.arm, g.counts)
			case "orphan-counts-slot":
				writeNew(g.counts+".pending", []byte("orphan"))
			case "name":
				path = "/containers/by-name/stop"
			}
			var calls atomic.Int32
			h := g.handler(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				return &http.Response{StatusCode: 204, Header: make(http.Header), Body: http.NoBody, Request: r}, nil
			}))
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("POST", "http://fixture"+path, nil))
			if w.Code != 403 || calls.Load() != 0 {
				t.Fatal("unsafe control reached upstream")
			}
		})
	}
	t.Run("ordinary-read", func(t *testing.T) {
		g := newGate(t)
		h := g.handler(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.Method != "GET" || r.URL.Path != "/info" {
				t.Error("read changed")
			}
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"ID":"synthetic"}`)), Request: r}, nil
		}))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "http://fixture/info", nil))
		if w.Code != 200 || !strings.Contains(w.Body.String(), "synthetic") {
			t.Fatal("read not transparent")
		}
		if _, err := os.Lstat(g.counts); !os.IsNotExist(err) {
			t.Fatal("read wrote counts")
		}
	})
}

func TestStartupGrant(t *testing.T) {
	if !allowed("true", "github-hosted", "linux") {
		t.Fatal("positive startup grant rejected")
	}
	for _, v := range [][3]string{{"", "github-hosted", "linux"}, {"true", "self-hosted", "linux"}, {"true", "github-hosted", "darwin"}} {
		if allowed(v[0], v[1], v[2]) {
			t.Fatal("unsafe startup allowed")
		}
	}
	t.Setenv("GITHUB_ACTIONS", "")
	t.Setenv("RUNNER_ENVIRONMENT", "github-hosted")
	if run(nil) == nil {
		t.Fatal("bare invocation allowed")
	}
}
