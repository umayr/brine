package hostagent

import (
	"context"
	"crypto/ed25519"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/golden"
)

type goldenLogs struct{ chunks []logResult }

func (b *goldenLogs) OpenLogs(context.Context, string, int, bool, bool) (LogReader, error) {
	return &goldenLogReader{append([]logResult(nil), b.chunks...)}, nil
}

type goldenLogReader struct{ chunks []logResult }

func (r *goldenLogReader) Next() (string, []byte, error) {
	if len(r.chunks) == 0 {
		return "", nil, io.EOF
	}
	next := r.chunks[0]
	r.chunks = r.chunks[1:]
	return next.stream, next.chunk, next.err
}
func (*goldenLogReader) Close() error { return nil }

type failingIdentity struct{}

func (failingIdentity) DaemonID(context.Context) (string, error) {
	return "", errors.New("AGENT_SENTINEL")
}

func TestAgentReadGoldens(t *testing.T) {
	set := golden.Open(t, "agent-read")
	const observed = "2026-01-01T00:00:00Z"
	first, second := strings.Repeat("a", 64), strings.Repeat("b", 64)
	labels := map[string]string{"dill.managed": "true", "dill.stack": "demo", "dill.service": "web", "private": "AGENT_SENTINEL"}
	containers := []InventoryContainer{
		{ID: first, Name: "demo_web", State: "running", Image: "example/web:1", Labels: labels},
		{ID: second, Name: "demo_db", State: "exited", Image: "example/db:1", Labels: map[string]string{"dill.managed": "true", "dill.stack": "demo", "dill.service": "db"}},
	}
	inventory := &inventoryMock{rows: containers, inspections: map[string]InventoryContainer{first: containers[0], second: containers[1]}}
	user, created, restart, network := "1000", observed, "unless-stopped", "demo"
	profile := InspectProfile{ID: first, Name: "demo_web", Image: "example/web:1", ImageID: "sha256:" + strings.Repeat("c", 64), State: "running", CreatedAt: &created, RestartPolicy: &restart, User: &user,
		Command: []string{"serve"}, EnvKeys: []string{"MODE", "PASSWORD"}, Labels: map[string]string{},
		Ports:       []InspectPort{{Protocol: "tcp", HostIP: "0.0.0.0", HostPort: 8080, ContainerPort: 80}},
		Mounts:      []InspectMount{{Type: "volume", Source: "demo_data", Destination: "/data"}},
		Networks:    []string{"demo"},
		Attachments: []InspectAttachment{{Network: "demo", Aliases: []string{"web"}}},
		Health:      InspectHealth{Test: []string{"CMD", "true"}},
		Security:    InspectSecurity{CapAdd: []string{}, NetworkMode: &network}}
	revealKey := ed25519.NewKeyFromSeed(make([]byte, 32))
	cpu, memory, rx := uint64(1250), uint64(1<<60), uint64(0)
	config := Config{EngineID: "11111111-1111-4111-8111-111111111111", Generation: 1, EngineKind: "docker", EngineSocket: "unix:///run/docker.sock", DaemonID: "synthetic-daemon",
		PrivateKey: ed25519.NewKeyFromSeed(make([]byte, 32)), Identity: identity("synthetic-daemon"), InventoryBackend: inventory,
		InspectBackend: &inspectMock{InspectResult{Labels: labels, Profile: profile}},
		LogsBackend:    &goldenLogs{[]logResult{{stream: "stdout", chunk: []byte("listening\n")}, {stream: "stderr", chunk: []byte("synthetic warning\n")}}},
		RevealKey:      revealKey.Public().(ed25519.PublicKey),
		RevealBackend:  &revealMock{labels: labels, env: []string{"MODE=example", "PASSWORD=synthetic-value"}},
		ContainerMemory: func(context.Context, string) (ContainerMemory, error) {
			return ContainerMemory{ObservedAt: time.Now(), UsageBytes: 1 << 20}, nil
		},
		ContainerMetrics: func(context.Context, string) (ContainerMetrics, error) {
			// A null value is an unavailable measurement, not zero.
			return ContainerMetrics{ObservedAt: time.Now(), ContainerMetricValues: ContainerMetricValues{CPUBasisPoints: &cpu, MemoryUsageBytes: &memory, NetworkRxBytes: &rx}}, nil
		}}
	newServer := func(change func(*Config)) *Server {
		t.Helper()
		c := config
		if change != nil {
			change(&c)
		}
		s, err := New(c)
		if err != nil {
			t.Fatal(err)
		}
		// The epoch is random per process.
		s.epoch = raw.EncodeToString(make([]byte, 32))
		return s
	}
	s := newServer(nil)
	const requestID = "00000000000000000000000000000001"
	request := func(s *Server, path, body string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Request-Id", requestID)
		r.Header.Set("X-Brine-Binding", "1")
		r.Header.Set("X-Agent-Epoch", s.epoch)
		return r
	}
	check := func(name string, s *Server, r *http.Request, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatal(name, w.Code, w.Body.String())
		}
		body := golden.Pin(w.Body.Bytes(), "observedAt", observed)
		set.Check(name, golden.Pin(body, "nextCursor", "synthetic-cursor"))
	}
	target := `{"containerId":"` + first + `"}`

	check("session.json", s, request(s, "/v1/session", `{"nonce":"`+raw.EncodeToString(make([]byte, 32))+`"}`), 200)
	check("inventory.json", s, request(s, "/v1/inventory", `{"cursor":null,"limit":100}`), 200)
	check("inventory-page.json", s, request(s, "/v1/inventory", `{"cursor":null,"limit":1}`), 200)
	check("inspect.json", s, request(s, "/v1/inspect", target), 200)
	check("container-memory.json", s, request(s, ContainerMemoryPath, target), 200)
	check("container-metrics.json", s, request(s, ContainerMetricsPath, target), 200)

	now := time.Now().Unix()
	grant := Grant{AgentID: s.agentID, EngineID: s.c.EngineID, Generation: 1, Epoch: s.epoch, ContainerID: first, SessionID: raw.EncodeToString(make([]byte, 16)), RequestID: requestID, Nonce: raw.EncodeToString(make([]byte, 32)), IssuedAt: now, ExpiresAt: now + 20, Scope: "env.values", Interactive: true}
	message, err := RevealBytes(grant)
	if err != nil {
		t.Fatal(err)
	}
	grant.Signature = raw.EncodeToString(ed25519.Sign(revealKey, message))
	reveal := `{"containerId":"` + first + `","grant":{"agentId":"` + grant.AgentID + `","engineId":"` + grant.EngineID + `","generation":1,"epoch":"` + grant.Epoch + `","containerId":"` + first + `","sessionId":"` + grant.SessionID + `","requestId":"` + requestID + `","nonce":"` + grant.Nonce + `","issuedAt":` + strconv.FormatInt(now, 10) + `,"expiresAt":` + strconv.FormatInt(now+20, 10) + `,"scope":"env.values","interactive":true,"signature":"` + grant.Signature + `"}}`
	check("reveal.json", s, request(s, "/v1/reveal", reveal), 200)

	// Log streams need a real connection for write deadlines.
	logs := func(name string, s *Server) {
		t.Helper()
		server := httptest.NewServer(s)
		defer server.Close()
		r := request(s, "/v1/logs", `{"containerId":"`+first+`","tail":10,"follow":false,"timestamps":false}`)
		r.RequestURI = ""
		r.URL.Scheme, r.URL.Host = "http", strings.TrimPrefix(server.URL, "http://")
		response, err := server.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != 200 {
			t.Fatal(name, response.StatusCode, err)
		}
		set.Check(name, body)
	}
	logs("logs.ndjson", s)
	logs("logs-error.ndjson", newServer(func(c *Config) {
		c.LogsBackend = &goldenLogs{[]logResult{{stream: "stdout", chunk: []byte("listening\n")}, {err: errors.New("AGENT_SENTINEL")}}}
	}))

	// Every error code, with its HTTP status in the file name.
	check("error-invalid-request-400.json", s, request(s, "/v1/unknown", "{}"), 400)
	stale := request(s, "/v1/inventory", "{}")
	stale.Header.Set("X-Agent-Epoch", "stale")
	check("error-unauthorized-403.json", s, stale, 403)
	moved := request(s, "/v1/inventory", "{}")
	moved.Header.Set("X-Brine-Binding", "2")
	check("error-binding-changed-409.json", s, moved, 409)
	check("error-not-found-404.json", s, request(s, "/v1/inspect", `{"containerId":"`+strings.Repeat("f", 64)+`"}`), 404)
	check("error-limit-exceeded-413.json", s, request(s, ContainerMemoryPath, strings.Repeat(" ", 129)), 413)
	s.memory <- struct{}{}
	check("error-busy-429.json", s, request(s, ContainerMemoryPath, target), 429)
	<-s.memory
	bare := newServer(func(c *Config) { c.InspectBackend = nil })
	check("error-unsupported-501.json", bare, request(bare, "/v1/inspect", target), 501)
	broken := newServer(func(c *Config) {
		bad := profile
		bad.EnvKeys = []string{"A", "A"}
		c.InspectBackend = &inspectMock{InspectResult{Labels: labels, Profile: bad}}
	})
	check("error-internal-500.json", broken, request(broken, "/v1/inspect", target), 500)
	down := newServer(func(c *Config) { c.Identity = failingIdentity{} })
	check("error-engine-unavailable-503.json", down, request(down, "/v1/inventory", `{"cursor":null,"limit":1}`), 503)
	expired, cancel := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer cancel()
	check("error-deadline-504.json", down, request(down, "/v1/inventory", `{"cursor":null,"limit":1}`).WithContext(expired), 504)
}
