package engine

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/docker/docker/client"
)

// killedEngine lists containers and answers their inspection, as Docker or as
// Podman, and counts what it is asked beyond the list.
type killedEngine struct {
	mu     sync.Mutex
	podman bool
	status map[string]string // by ID, the list's text
	state  map[string]string // by ID, the fields inspection adds
	fails  bool
	asked  int
}

func (k *killedEngine) set(change func()) { k.mu.Lock(); defer k.mu.Unlock(); change() }

func (k *killedEngine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if r.URL.Path == "/v1.41/containers/json" {
		var rows []string
		for id, status := range k.status {
			rows = append(rows, fmt.Sprintf(`{"Id":%q,"Names":["/%s"],"State":"exited","Status":%q,"HostConfig":{"NetworkMode":"bridge"}}`, id, id, status))
		}
		fmt.Fprintf(w, "[%s]", strings.Join(rows, ","))
		return
	}
	id, own := strings.CutPrefix(r.URL.Path, "/v4.0.0/libpod/containers/")
	if !own {
		id = strings.TrimPrefix(r.URL.Path, "/v1.41/containers/")
	}
	k.asked++
	switch state, ok := k.state[strings.TrimSuffix(id, "/json")]; {
	case k.fails:
		w.WriteHeader(http.StatusInternalServerError)
	case !ok || own && !k.podman:
		http.NotFound(w, r)
	default:
		fmt.Fprintf(w, `{"Id":%q,"Name":"/x","Config":{},"NetworkSettings":{},%s}`, strings.TrimSuffix(id, "/json"), state)
	}
}

func (k *killedEngine) open(t *testing.T) *DockerEngine {
	t.Helper()
	server := httptest.NewServer(k)
	t.Cleanup(server.Close)
	cli, err := client.NewClientWithOpts(client.WithHost("tcp://"+server.Listener.Addr().String()), client.WithVersion("1.41"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cli.Close() })
	// The server always answers: how long that takes says nothing here.
	return &DockerEngine{cli: cli, killedWait: time.Minute}
}

func killedOf(t *testing.T, e *DockerEngine) map[string]string {
	t.Helper()
	list, err := e.ListContainers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, c := range list {
		out[c.ID] = c.Killed
	}
	return out
}

func TestWhyAContainerWasKilled(t *testing.T) {
	docker := func(policy, more string) string {
		return fmt.Sprintf(`"State":{"Status":"exited","ExitCode":137%s},"HostConfig":{"RestartPolicy":{"Name":%q}}`, more, policy)
	}
	podman := func(more string) string { return `"State":{"Status":"exited","ExitCode":137` + more + `}` }
	for _, tc := range []struct {
		name, state, want string
		podman            bool
	}{
		{"docker always", docker("always", ""), KilledByStop, false},
		{"docker unless-stopped", docker("unless-stopped", ""), KilledByStop, false},
		{"docker no", docker("no", ""), "", false},
		{"docker without a policy", docker("", ""), "", false},
		{"docker on-failure", docker("on-failure", ""), "", false},
		{"docker out of memory", docker("always", `,"OOMKilled":true`), KilledByMemory, false},
		{"docker with an error", docker("always", `,"Error":"port is already allocated"`), "", false},
		{"docker, running again", `"State":{"Status":"running","ExitCode":0},"HostConfig":{"RestartPolicy":{"Name":"always"}}`, "", false},
		{"podman stopped", podman(`,"StoppedByUser":true`), KilledByStop, true},
		// Its policy proves nothing: a reboot leaves containers down.
		{"podman does not say", podman(`},"HostConfig":{"RestartPolicy":{"Name":"always"}`), "", true},
		{"podman out of memory", podman(`,"StoppedByUser":true,"OOMKilled":true`), KilledByMemory, true},
	} {
		k := &killedEngine{podman: tc.podman, status: map[string]string{"a": "Exited (137) 3 hours ago"}, state: map[string]string{"a": tc.state}}
		if got := killedOf(t, k.open(t))["a"]; got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// One read for each end: 60 containers cost nothing more once they are read,
// and other codes cost nothing at all.
func TestWhyKilledIsReadOnceForEachEnd(t *testing.T) {
	const stopped = `"State":{"Status":"exited","ExitCode":137,"StoppedByUser":true}`
	k := &killedEngine{podman: true, status: map[string]string{"zero": "Exited (0) 1 hour ago", "one": "Exited (1) 1 hour ago", "asked": "Exited (143) 1 hour ago"}, state: map[string]string{}}
	for i := range 60 {
		id := fmt.Sprintf("c%d", i)
		k.status[id], k.state[id] = "Exited (137) 2 hours ago", stopped
	}
	e := k.open(t)
	for range 3 {
		if got := killedOf(t, e); got["c0"] != KilledByStop || got["c59"] != KilledByStop || got["one"] != "" {
			t.Fatal(got)
		}
	}
	if k.asked != 60 {
		t.Fatalf("asked %d times for 60 ends", k.asked)
	}

	// It ran again and was killed since the last list: the old answer is not
	// its answer.
	k.set(func() {
		k.status["c0"], k.state["c0"] = "Exited (137) Less than a second ago", `"State":{"Status":"exited","ExitCode":137}`
	})
	if got := killedOf(t, e); got["c0"] != "" || got["c1"] != KilledByStop {
		t.Fatalf("a crash after a stop: %q, %q", got["c0"], got["c1"])
	}
	// So too when nobody looked for longer than that.
	e.killed["c1"] = killedAnswer{why: KilledByStop, at: time.Now().Add(-3 * time.Hour)}
	k.set(func() { k.state["c1"] = `"State":{"Status":"exited","ExitCode":137}` })
	if got := killedOf(t, e)["c1"]; got != "" {
		t.Fatalf("a crash that nobody saw: %q", got)
	}
}

func TestWhyKilledIsNotAskedAgainAtOnceAfterAFailure(t *testing.T) {
	k := &killedEngine{podman: true, fails: true, status: map[string]string{"a": "Exited (137) 2 hours ago"},
		state: map[string]string{"a": `"State":{"Status":"exited","ExitCode":137,"StoppedByUser":true}`}}
	e := k.open(t)
	for range 3 {
		if got := killedOf(t, e)["a"]; got != "" {
			t.Fatalf("not read, and %q", got)
		}
	}
	if k.asked != 1 {
		t.Fatalf("asked %d times", k.asked)
	}
	k.set(func() { k.fails = false })
	e.killed["a"] = killedAnswer{failed: true, at: time.Now().Add(-killedRetry)}
	if got := killedOf(t, e)["a"]; got != KilledByStop {
		t.Fatalf("after a minute: %q", got)
	}
}

// One container is told in the words of the list, with its code.
func TestInspectSaysHowAContainerEnded(t *testing.T) {
	ended := time.Now().Add(-3 * time.Hour).UTC().Format(time.RFC3339Nano)
	k := &killedEngine{state: map[string]string{
		"a": `"State":{"Status":"exited","ExitCode":137,"FinishedAt":"` + ended + `"},"HostConfig":{"RestartPolicy":{"Name":"always"}}`,
		"b": `"State":{"Status":"exited","ExitCode":1,"FinishedAt":"0001-01-01T00:00:00Z"}`,
	}}
	e := k.open(t)
	for id, want := range map[string][2]string{"a": {"Exited (137) 3 hours ago", KilledByStop}, "b": {"Exited (1)", ""}} {
		c, err := e.InspectContainer(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if c.Status != want[0] || c.Killed != want[1] {
			t.Errorf("%s: %q, %q", id, c.Status, c.Killed)
		}
	}
}

func TestEndedAgo(t *testing.T) {
	const day = 24 * time.Hour
	for status, want := range map[string]time.Duration{
		"Exited (1) 3 hours ago":            3 * time.Hour,
		"Exited (1) About an hour ago":      time.Hour,
		"Exited (1) About a minute ago":     time.Minute,
		"Exited (1) 1 second ago":           time.Second,
		"Exited (1) Less than a second ago": 0,
		"Exited (1) 6 days ago":             6 * day,
		"Exited (1) 7 days ago":             7 * day,
		"Exited (1) 3 weeks ago":            21 * day,
		"Exited (1) 2 years ago":            730 * day,
		"Exited (1) 292 years ago":          0,
		"Exited (1)":                        0,
		"Dead":                              0,
		"Up 8 days":                         0,
	} {
		if got := EndedAgo(status); got != want {
			t.Errorf("%q: %s, want %s", status, got, want)
		}
	}
}
