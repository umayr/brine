package deploys

import (
	"errors"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
)

func jobContainerOf(id, state string) engine.ContainerInfo {
	return engine.ContainerInfo{ID: id, State: state, Labels: map[string]string{"dill.job-stack": "web", "dill.job-name": "migrate"}}
}

// seeing is a rig with a clock, whose host lists the job "migrate".
type seeing struct {
	*rig
	at time.Time
}

func newSeeing(t *testing.T) *seeing {
	t.Helper()
	s := &seeing{rig: newRig(t), at: time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)}
	s.waiter.now = func() time.Time { return s.at }
	s.lists(nil, nil)
	return s
}

// lists is what the host says of the job from now.
func (s *seeing) lists(current, last *agentapi.JobRun) {
	s.host.Jobs = &agentapi.Jobs{Known: true, Items: []*agentapi.JobStatus{{Name: "migrate", Manual: true, Current: current, Last: last}}}
}

func (s *seeing) all(t *testing.T) []*store.Stack {
	t.Helper()
	return []*store.Stack{s.stack(t)}
}

// see judges with these containers on this machine, waits for what that had
// read, and says what is known before the read and how often the host was asked.
func (s *seeing) see(t *testing.T, containers ...engine.ContainerInfo) (StackRuns, int) {
	t.Helper()
	runs := s.JobRunsSeen(s.all(t), map[string][]engine.ContainerInfo{hostdeploy.LocalHost: containers})["web"]
	s.WaitForJobRuns()
	return runs, int(s.host.JobCalls.Load())
}

func ended(id, container string, state agentapi.JobRunState) *agentapi.JobRun {
	return &agentapi.JobRun{Id: id, Job: "migrate", State: state, Container: container}
}

func TestRunsAreReadOnlyWhenSomethingMayHaveChanged(t *testing.T) {
	t.Parallel()
	s := newSeeing(t)
	s.lists(nil, ended("a", "c1", agentapi.JobRunState_JOB_RUN_STATE_FAILED))
	exited := jobContainerOf("c1", "exited")
	step := func(name string, after time.Duration, want int, containers ...engine.ContainerInfo) StackRuns {
		t.Helper()
		s.at = s.at.Add(after)
		runs, calls := s.see(t, containers...)
		if calls != want {
			t.Fatalf("%s: asked %d times, want %d", name, calls, want)
		}
		return runs
	}
	if first := step("the first judgement", 0, 1, exited); first.Answered || first.Current {
		t.Fatalf("known before anything was read: %+v", first)
	}
	if runs := step("nothing changed", time.Hour, 1, exited); !runs.Current || runs.Job("migrate").Last.ID != "a" || len(runs.Others) != 0 {
		t.Fatalf("read: %+v", runs)
	}
	running := jobContainerOf("c2", "running")
	s.lists(ended("b", "c2", agentapi.JobRunState_JOB_RUN_STATE_RUNNING), ended("a", "c1", agentapi.JobRunState_JOB_RUN_STATE_FAILED))
	step("another container", 0, 2, running)
	if runs := step("within the minute", 30*time.Second, 2, running); !runs.Current {
		t.Fatalf("read: %+v", runs)
	}
	step("a run that has not ended", 30*time.Second, 3, running)
	// Its end changes the container, which is read no sooner for that.
	done := jobContainerOf("c2", "exited")
	s.lists(nil, ended("b", "c2", agentapi.JobRunState_JOB_RUN_STATE_SUCCEEDED))
	if runs := step("it ended at once", time.Second, 3, done); runs.Current {
		t.Fatalf("current before it was read: %+v", runs)
	}
	step("a minute later", time.Minute, 4, done)
	if runs := step("and is done", time.Hour, 4, done); !runs.Current || runs.Job("migrate").Last.State != host.JobRunSucceeded {
		t.Fatalf("read: %+v", runs)
	}
	step("the container was pruned", time.Minute, 5)
	step("and stays so", time.Hour, 5)
	// A request may have started a run that leaves no container.
	s.requestEnded(&hostdeploy.Record{StackID: "web", Action: hostdeploy.ActionStop})
	step("after a request", time.Minute, 6)
	step("once", time.Hour, 6)
}

// The list names two runs of a job; the runs are read for a container of neither.
func TestTheRunsOfAJobAreReadForAContainerTheListDoesNotName(t *testing.T) {
	t.Parallel()
	s := newSeeing(t)
	s.lists(nil, ended("b", "", agentapi.JobRunState_JOB_RUN_STATE_STOPPED))
	s.host.Runs = []*agentapi.JobRun{ended("b", "", agentapi.JobRunState_JOB_RUN_STATE_STOPPED), ended("a", "c1", agentapi.JobRunState_JOB_RUN_STATE_FAILED)}
	s.see(t, jobContainerOf("c1", "exited"), jobContainerOf("own", "exited"))
	runs, _ := s.see(t, jobContainerOf("c1", "exited"), jobContainerOf("own", "exited"))
	if runs.Others["c1"] || !runs.Others["own"] {
		t.Fatalf("of no run: %v", runs.Others)
	}
}

func TestASilentHostLeavesRunsNotCurrent(t *testing.T) {
	t.Parallel()
	s := newSeeing(t)
	exited := jobContainerOf("c1", "exited")
	s.lists(nil, ended("a", "c1", agentapi.JobRunState_JOB_RUN_STATE_FAILED))
	s.see(t, exited)
	s.host.JobsErr = errors.New("synthetic")
	s.at = s.at.Add(time.Minute)
	s.see(t, jobContainerOf("c2", "running"))
	runs, calls := s.see(t, jobContainerOf("c2", "running"))
	if !runs.Failed || runs.Current || runs.Job("migrate").Last.ID != "a" || calls != 2 {
		t.Fatalf("after a failed read (%d calls): %+v", calls, runs)
	}
	s.host.JobsErr = nil
	s.at = s.at.Add(time.Minute)
	s.see(t, jobContainerOf("c2", "running"))
	if runs, _ := s.see(t, jobContainerOf("c2", "running")); !runs.Current || runs.Failed {
		t.Fatalf("asked again: %+v", runs)
	}
}

func TestAHostThatCannotBeReachedIsNotAsked(t *testing.T) {
	t.Parallel()
	s := newSeeing(t)
	if err := s.stacks.SetHost("web", "h1"); err != nil {
		t.Fatal(err)
	}
	s.host.Images = []*agentapi.PlannedImage{{Reference: "app:1", Services: []string{"web"}, Jobs: []string{"migrate"}}}
	s.deploy(t)
	// A directory gives no client of a host it has no connection to.
	s.hosts.Paired = &hosttest.DeployDir{Host: s.host}
	containers := map[string][]engine.ContainerInfo{"h1": {jobContainerOf("c1", "exited")}}
	s.JobRunsSeen(s.all(t), containers)
	s.WaitForJobRuns()
	runs := s.JobRunsSeen(s.all(t), containers)["web"]
	if !runs.Failed || runs.Current || s.host.JobCalls.Load() != 0 {
		t.Fatalf("asked %d times: %+v", s.host.JobCalls.Load(), runs)
	}
}

// What was read of a host is not current once it cannot be reached, though
// nothing was seen to change.
func TestRunsOfAHostThatWentAreNotCurrent(t *testing.T) {
	t.Parallel()
	s := newSeeing(t)
	if err := s.stacks.SetHost("web", "h1"); err != nil {
		t.Fatal(err)
	}
	s.lists(nil, ended("a", "c1", agentapi.JobRunState_JOB_RUN_STATE_FAILED))
	containers := map[string][]engine.ContainerInfo{"h1": {jobContainerOf("c1", "exited")}}
	s.JobRunsSeen(s.all(t), containers)
	s.WaitForJobRuns()
	if runs := s.JobRunsSeen(s.all(t), containers)["web"]; !runs.Current {
		t.Fatalf("read: %+v", runs)
	}
	s.hosts.Paired = &hosttest.DeployDir{Host: s.host}
	if runs := s.JobRunsSeen(s.all(t), nil)["web"]; runs.Current || runs.Job("migrate") == nil {
		t.Fatalf("the host went: %+v", runs)
	}
}

// A stack whose last deploy had no jobs is not asked about, and one that had is
// read after a restart although no container is left.
func TestOnlyStacksWithJobsAreAskedAbout(t *testing.T) {
	t.Parallel()
	s := newSeeing(t)
	s.deploy(t)
	s.see(t)
	s.at = s.at.Add(time.Hour)
	if runs, calls := s.see(t); calls != 0 || runs.Answered {
		t.Fatalf("without jobs: %d calls, %+v", calls, runs)
	}

	s.host.Images = []*agentapi.PlannedImage{{Reference: "app:1", Services: []string{"web"}, Jobs: []string{"migrate"}}}
	s.deploy(t)
	if _, calls := s.see(t); calls != 1 {
		t.Fatalf("after a deploy with a job: %d calls", calls)
	}
	again, err := New(s.deps)
	if err != nil {
		t.Fatal(err)
	}
	s.Service = again
	s.see(t)
	if runs, calls := s.see(t); calls != 2 || !runs.Current {
		t.Fatalf("after a restart: %d calls, %+v", calls, runs)
	}
}

func TestAStackMadeAgainDoesNotShowTheRunsOfTheEarlierOne(t *testing.T) {
	t.Parallel()
	s := newSeeing(t)
	s.lists(nil, ended("a", "c1", agentapi.JobRunState_JOB_RUN_STATE_FAILED))
	exited := jobContainerOf("c1", "exited")
	s.see(t, exited)
	if runs, _ := s.see(t, exited); !runs.Answered || runs.Job("migrate").Last == nil {
		t.Fatalf("the runs were not read: %+v", runs)
	}
	again := *s.stack(t)
	again.CreatedAt = again.CreatedAt.Add(time.Hour)
	runs := s.JobRunsSeen([]*store.Stack{&again}, map[string][]engine.ContainerInfo{hostdeploy.LocalHost: {exited}})[again.ID]
	s.WaitForJobRuns()
	if runs.Answered || len(runs.Jobs) != 0 {
		t.Fatalf("it shows the earlier stack's: %+v", runs)
	}
}
