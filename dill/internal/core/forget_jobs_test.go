package core_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// A deployment of the whole stack removes what a job that left the recipe ran,
// when it succeeded, and no other job container.
func TestDeployForgetsJobsThatLeftTheRecipe(t *testing.T) {
	name := func(job string) string { return fmt.Sprintf("dill-job-%x", sha256.Sum256([]byte("stack\x00"+job))) }
	left := func(job string, exit int, change func(*orchestrator.JobState)) orchestrator.JobState {
		s := orchestrator.JobState{ID: job, Exited: true, ExitCode: exit, Labels: map[string]string{
			orchestrator.JobStackLabel: "stack", orchestrator.JobNameLabel: job,
			orchestrator.JobRevisionLabel: "revision", orchestrator.JobStartedLabel: "then",
			orchestrator.JobTimeoutLabel: ""}}
		if change != nil {
			change(&s)
		}
		return s
	}
	seed := func() *jobFake {
		f := newJobFake()
		f.jobs = map[string]orchestrator.JobState{
			name("gone"):    left("gone", 0, nil),
			name("failed"):  left("failed", 1, nil),
			name("running"): left("running", 0, func(s *orchestrator.JobState) { s.Exited, s.Running = false, true }),
			name("created"): left("created", 0, func(s *orchestrator.JobState) { s.Exited, s.Created = false, true }),
			name("unrecorded"): left("unrecorded", 0, func(s *orchestrator.JobState) {
				delete(s.Labels, orchestrator.JobRevisionLabel)
			}),
			name("overran"): left("overran", 0, func(s *orchestrator.JobState) {
				s.Labels[orchestrator.JobTimeoutLabel], s.StartedAt = "1", time.Unix(0, 0).Add(time.Second)
				s.FinishedAt = s.StartedAt.Add(time.Minute)
			}),
			name("managed"): left("managed", 0, func(s *orchestrator.JobState) { s.Labels["dill.managed"] = "true" }),
			"someones":      left("someones", 0, nil), // not the name Dill gives this job
		}
		return f
	}
	cfg := jobConfig(config.Job{})
	deploy := func(f *jobFake, services []string) {
		t.Helper()
		err := core.Deploy(context.Background(), cfg, core.DeployOptions{Stack: "stack", Timeout: time.Second, Selection: core.Selection{Services: services},
			Open: func(context.Context, *core.Config) (core.DeployEngine, error) { return f, nil }})
		if err != nil {
			t.Fatal(err)
		}
	}
	ids := func(f *jobFake) (out []string) {
		for _, s := range f.jobs {
			out = append(out, s.Labels[orchestrator.JobNameLabel])
		}
		slices.Sort(out)
		return out
	}

	f := seed()
	deploy(f, []string{"web"})
	if len(f.jobs) != 9 { // those seeded and the hook's own
		t.Fatal("a deployment of one service removed job containers", ids(f))
	}
	f = seed()
	deploy(f, nil)
	want := []string{"created", "failed", "init", "managed", "overran", "running", "someones", "unrecorded"}
	if got := ids(f); !slices.Equal(got, want) {
		t.Fatal("left:", got)
	}
	// The job the recipe has keeps its container, which is its record.
	deploy(f, nil)
	if _, ok := f.jobs[name("init")]; !ok {
		t.Fatal(ids(f))
	}
}
