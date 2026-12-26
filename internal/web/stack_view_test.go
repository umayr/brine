package web

import (
	"net/http/httptest"
	"testing"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/store"
)

func ci(name, service, state, status string) engine.ContainerInfo {
	return engine.ContainerInfo{ID: name, Name: name, State: state, Status: status, Labels: map[string]string{"dill.service": service}}
}

func TestStackContainerState(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		state, status string
		tone          string
		running, prob bool
	}{
		{"running", "Up 3 hours", "ok", true, false},
		{"exited", "Exited (0) 3 hours ago", "neutral", false, false},
		{"exited", "Exited (1) 3 hours ago", "err", false, true},
		{"restarting", "Restarting (1) 5 seconds ago", "warn", false, true},
		{"exited", "Exited", "unknown", false, true},
		{"", "", "unknown", false, true},
	} {
		tone, _, running, problem := stackContainerState(engine.ContainerInfo{State: tc.state, Status: tc.status})
		if tone != tc.tone || running != tc.running || problem != tc.prob {
			t.Errorf("%q %q = %s running=%v problem=%v, want %s %v %v", tc.state, tc.status, tone, running, problem, tc.tone, tc.running, tc.prob)
		}
	}
}

func TestClassifyUnhealthyRunningIsAProblem(t *testing.T) {
	t.Parallel()
	unhealthy := "unhealthy"
	tone, _, running, problem := stackContainerState(engine.ContainerInfo{State: "running", HealthStatus: &unhealthy})
	if tone != "warn" || !running || !problem {
		t.Fatalf("unhealthy = %s running=%v problem=%v", tone, running, problem)
	}
}

func TestSummarizeStackUnavailableIsNotZero(t *testing.T) {
	t.Parallel()
	s := summarizeStack("x", nil, false)
	if s.Available || s.Label != "Unavailable" || s.Tone != "unknown" || s.Chip != chipAttention {
		t.Fatalf("unavailable summary = %+v", s)
	}
}

func TestSummarizeStackStates(t *testing.T) {
	t.Parallel()
	run := ci("a-web-1", "web", "running", "Up")
	bad := ci("a-web-2", "web", "exited", "Exited (1) 1m ago")
	stopped := ci("a-job-1", "job", "exited", "Exited (0) 1m ago")
	for _, tc := range []struct {
		name  string
		in    []engine.ContainerInfo
		label string
		chip  string
	}{
		{"none", nil, "Not running", chipStopped},
		{"all up", []engine.ContainerInfo{run}, "Running", chipRunning},
		{"degraded", []engine.ContainerInfo{run, bad}, "Degraded", chipAttention},
		{"failed", []engine.ContainerInfo{bad}, "Failed", chipAttention},
		{"stopped", []engine.ContainerInfo{stopped}, "Stopped", chipStopped},
		{"partial", []engine.ContainerInfo{run, stopped}, "Partial", chipAttention},
	} {
		s := summarizeStack("a", tc.in, true)
		if s.Label != tc.label || s.Chip != tc.chip {
			t.Errorf("%s: %s/%s, want %s/%s", tc.name, s.Label, s.Chip, tc.label, tc.chip)
		}
	}
}

func TestSummarizeBigStackTopProblemsAndGroups(t *testing.T) {
	t.Parallel()
	var in []engine.ContainerInfo
	for i := 0; i < 20; i++ {
		in = append(in, ci("s-w-"+string(rune('a'+i)), "w", "running", "Up"))
	}
	for i := 0; i < 8; i++ {
		in = append(in, ci("s-bad-"+string(rune('a'+i)), "bad", "exited", "Exited (2) 1m ago"))
	}
	s := summarizeStack("s", in, true)
	if !s.Big || len(s.TopProblems) != maxTopProblems || s.MoreProblems != 2 {
		t.Fatalf("big summary: big=%v top=%d more=%d", s.Big, len(s.TopProblems), s.MoreProblems)
	}
	page := (newHandler(t, Deps{})).stacks.stackOverviewOf(httptest.NewRequest("GET", "/", nil), &store.Stack{Name: "s"}, hostReading{known: true, by: map[string][]engine.ContainerInfo{"s": in}}, nil, stackRow{})
	if len(page.Services) != 2 || page.Services[0].Name != "bad" || page.Services[0].Bad != 8 || len(page.Services[0].Rows) != 8 {
		t.Fatalf("problem group must come first: %+v", page.Services)
	}
}
