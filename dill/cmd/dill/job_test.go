package main

import (
	"context"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/orchestrator"
)

type jobRecordEngine struct {
	*failingLifecycleEngine
	removed []string
}

func (e *jobRecordEngine) CreateJob(context.Context, orchestrator.JobSpec) (string, error) {
	return "", nil
}
func (e *jobRecordEngine) StartJob(context.Context, string) error { return nil }
func (e *jobRecordEngine) WaitJob(context.Context, string) (orchestrator.JobResult, error) {
	return orchestrator.JobResult{}, nil
}
func (e *jobRecordEngine) RemoveJob(_ context.Context, id string) error {
	e.removed = append(e.removed, id)
	return nil
}
func (e *jobRecordEngine) InspectJob(context.Context, string) (orchestrator.JobState, error) {
	return orchestrator.JobState{ID: "job-id", Exited: true, Labels: map[string]string{orchestrator.JobStackLabel: "app"}}, nil
}
func (e *jobRecordEngine) ListJobs(context.Context, string) ([]string, error) {
	return []string{"dill-job-record"}, nil
}

func TestRemovalCommandsRemoveJobRecords(t *testing.T) {
	for _, tc := range []struct {
		args []string
		keep bool
	}{
		{[]string{"down"}, false},
		{[]string{"rm", "--yes"}, false},
		{[]string{"teardown", "--yes"}, false},
		{[]string{"down", "web"}, true},
		{[]string{"rm", "--yes", "web"}, true},
		{[]string{"down", "--dry-run"}, true},
		{[]string{"rm", "--dry-run"}, true},
		{[]string{"teardown", "--dry-run"}, true},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			e := &jobRecordEngine{failingLifecycleEngine: &failingLifecycleEngine{fakeEngine: newFakeEngine()}}
			e.statuses["app_web"] = &orchestrator.ContainerStatus{Name: "app_web", State: "exited"}
			withTestRuntime(t, e, testConfig(), func() {
				out, _, err := captureCommand(t, "", func() error { return run(tc.args) })
				if err != nil {
					t.Fatal(err)
				}
				if (len(e.removed) == 0) != tc.keep {
					t.Fatalf("removed %v", e.removed)
				}
				if strings.Contains(strings.Join(tc.args, " "), "dry-run") && !strings.Contains(out, "dill-job-record") {
					t.Fatalf("dry run omits job: %q", out)
				}
			})
		})
	}
}

func TestJobAcceptsRetryOnEitherSide(t *testing.T) {
	cfg := testConfig()
	for _, args := range [][]string{{"job", "--retry", "missing"}, {"job", "missing", "--retry"}} {
		withTestRuntime(t, newFakeEngine(), cfg, func() {
			_, _, err := captureCommand(t, "", func() error { return run(args) })
			if err == nil || !strings.Contains(err.Error(), "unknown job") {
				t.Fatalf("%v: %v", args, err)
			}
		})
	}
}
