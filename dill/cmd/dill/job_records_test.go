package main

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// retryingEngine holds the container of job seed's failed attempt in run r1.
type retryingEngine struct{ *markedFake }

func (e *retryingEngine) LocalImageID(context.Context, string, string) (string, error) {
	return "sha256:busybox", nil
}
func (e *retryingEngine) CreateJob(context.Context, orchestrator.JobSpec) (string, error) {
	e.change("create job")
	return "next", nil
}
func (e *retryingEngine) StartJob(context.Context, string) error { e.change("start job"); return nil }
func (e *retryingEngine) WaitJob(context.Context, string) (orchestrator.JobResult, error) {
	return orchestrator.JobResult{}, nil
}
func (e *retryingEngine) RemoveJob(context.Context, string) error {
	e.change("remove job")
	return nil
}
func (e *retryingEngine) InspectJob(context.Context, string) (orchestrator.JobState, error) {
	return orchestrator.JobState{ID: "attempt", Exited: true, ExitCode: 1, Labels: map[string]string{
		orchestrator.JobStackLabel: "app", orchestrator.JobNameLabel: "seed", orchestrator.JobRunLabel: "r1",
		orchestrator.JobRevisionLabel: "rev", orchestrator.JobStartedLabel: "true",
	}}, nil
}
func (e *retryingEngine) ListJobs(context.Context, string) ([]string, error) {
	return []string{"dill-job-app-seed"}, nil
}

// TestJobRefusesARunThatHasNotEnded: between two attempts the container has
// exited, and only the records say that its run goes on.
func TestJobRefusesARunThatHasNotEnded(t *testing.T) {
	cfg := testConfig()
	cfg.Jobs = map[string]*config.Job{"seed": {Image: "busybox", Command: []string{"true"}, Trigger: "manual"}}
	engineID, err := host.EngineIdentity(host.EngineKind("docker"), "D1", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	record := func(state string) string {
		return fmt.Sprintf(`{"version":1,"engine":%q,"stack":"app","jobs":{"seed":{"runs":[{"id":"r1","job":"seed","cause":"ask","state":%q}]}}}`, engineID, state)
	}
	for _, tc := range []struct{ name, records, refusal string }{
		{"waiting for another attempt", record("waiting"), "has a run"},
		{"records that cannot be read", "{", "cannot be read"},
		{"ended", record("failed"), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, marker := agentFolder(t)
			state, err := coordination.OpenExisting(openContext(t), dir)
			if err != nil {
				t.Fatal(err)
			}
			defer state.Close()
			if err := state.WriteJobs(engineID, "app", []byte(tc.records)); err != nil {
				t.Fatal(err)
			}
			engine := &retryingEngine{&markedFake{fakeEngine: newFakeEngine(), marker: marker}}
			withTestRuntime(t, engine, cfg, func() {
				_, _, err := captureCommand(t, "", func() error { return run([]string{"job", "seed", "--retry"}) })
				removed := strings.Contains(strings.Join(engine.changes, ","), "remove job")
				if tc.refusal == "" {
					if !removed {
						t.Fatalf("the ended run's container stayed: %v %v", engine.changes, err)
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), tc.refusal) || removed {
					t.Fatalf("err %v, changes %v", err, engine.changes)
				}
			})
		})
	}
}
