//go:build linux || darwin

package server

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

// leftEngine is an engine with what a test says it lists.
type leftEngine struct {
	engine.Engine
	containers []engine.ContainerInfo
}

func (e *leftEngine) ListContainers(context.Context) ([]engine.ContainerInfo, error) {
	return slices.Clone(e.containers), nil
}

func (e *leftEngine) InspectContainer(_ context.Context, id string) (*engine.ContainerInfo, error) {
	return &engine.ContainerInfo{ID: id, State: "exited"}, nil
}

// jobsRig is a server whose stack "blog" has the job "migrate", with an alert
// destination for failed jobs.
type jobsRig struct {
	t      *testing.T
	s      *Server
	engine *leftEngine
	host   *hosttest.DeployHost
}

func newJobsRig(t *testing.T) *jobsRig {
	t.Helper()
	d := webhookDeps(t)
	rig := &jobsRig{t: t, engine: &leftEngine{}, host: &hosttest.DeployHost{}}
	runner := dill.New()
	runner.Engine, runner.Socket = "docker", filepath.Join(t.TempDir(), "not-an-engine.sock")
	d.Agent = agent.NewLocalAgent(rig.engine, runner)
	d.Hosts = &deploys.Hosts{Local: rig.host}
	_, err := d.Stacks.Create("blog", "amends \"x\"\n")
	testutil.OK(t, err)
	rig.start(newServer(t, d))
	_, err = rig.s.webhooks.SaveAlertDestination(t.Context(), webhooks.AlertInput{Kind: webhooks.AlertNtfy, Address: "https://ntfy.example.invalid/topic", Kinds: []string{"job_failed"}})
	testutil.OK(t, err)
	return rig
}

func (r *jobsRig) start(s *Server) {
	r.s = s
	s.deploys.SetRunsEvery(0)
}

// restart is Brine started again on what it had.
func (r *jobsRig) restart() {
	r.t.Helper()
	r.start(remake(r.t, r.s, func(*Deps) {}))
}

// has is what the engine lists from now.
func (r *jobsRig) has(containers ...engine.ContainerInfo) {
	r.engine.containers = containers
}

// says is the host's line of the job from now, and its runs.
func (r *jobsRig) says(current, last *agentapi.JobRun, older ...*agentapi.JobRun) {
	r.host.Jobs = &agentapi.Jobs{Known: true, Items: []*agentapi.JobStatus{{Name: "migrate", Manual: true, Current: current, Last: last}}}
	r.host.Runs = nil
	for _, run := range append([]*agentapi.JobRun{current, last}, older...) {
		if run != nil {
			r.host.Runs = append(r.host.Runs, run)
		}
	}
}

// judged samples the engine and judges twice, around the reads of runs that the
// first had made. It gives what is said of jobs, and fails unless so many alerts
// were made in all.
func (r *jobsRig) judged(step string, alerts int) []string {
	t := r.t
	t.Helper()
	testutil.OK(t, r.s.sampleLocalRuntime(t.Context()))
	for range 2 {
		testutil.OK(t, r.s.judgeAlerts(t.Context()))
		r.s.deploys.WaitForJobRuns()
	}
	list, err := r.s.webhooks.AlertDestinations(t.Context())
	testutil.OK(t, err)
	if list[0].Waiting != alerts {
		t.Fatalf("%s: %d alerts were made, want %d", step, list[0].Waiting, alerts)
	}
	_, result := r.s.web.HeldFindings(t.Context())
	r.s.deploys.WaitForJobRuns()
	var out []string
	for _, f := range result.Findings {
		if f.Subject.Job != "" {
			out = append(out, f.Word+": "+f.Reason)
		}
	}
	if slices.ContainsFunc(result.NotJudged, func(n findings.NotJudged) bool { return n.Source == findings.SourceJobRuns }) {
		out = append(out, "not judged")
	}
	return out
}

func (r *jobsRig) expect(step string, alerts int, want ...string) {
	r.t.Helper()
	if got := r.judged(step, alerts); !slices.Equal(got, want) {
		r.t.Fatalf("%s: %q, want %q", step, got, want)
	}
}

func failedRun(id, container string, exit int32) *agentapi.JobRun {
	return &agentapi.JobRun{Id: id, Job: "migrate", State: agentapi.JobRunState_JOB_RUN_STATE_FAILED, Reason: "exited", ExitCode: &exit,
		Container: container, Asked: timestamppb.Now(), Started: timestamppb.Now(), Ended: timestamppb.Now()}
}

func otherRun(id, container string, state agentapi.JobRunState) *agentapi.JobRun {
	r := &agentapi.JobRun{Id: id, Job: "migrate", State: state, Container: container, Asked: timestamppb.Now(), Started: timestamppb.Now()}
	if state != agentapi.JobRunState_JOB_RUN_STATE_RUNNING {
		r.Ended = timestamppb.Now()
	}
	return r
}

func exited(id, code string) engine.ContainerInfo {
	return jobLeft(id, "blog", "Exited ("+code+") 1 minute ago")
}

func stillRunning(id string) engine.ContainerInfo {
	c := jobLeft(id, "blog", "Up 1 minute")
	c.State = "running"
	return c
}

func TestAStoppedRunIsNotAFailedJob(t *testing.T) {
	t.Parallel()
	rig := newJobsRig(t)
	byPerson := otherRun("r1", "c1", agentapi.JobRunState_JOB_RUN_STATE_STOPPED)
	byPerson.StoppedBy = "admin"
	rig.says(nil, byPerson)
	rig.has(exited("c1", "137"))
	rig.expect("stopped by a person", 0)

	byDeploy := otherRun("r2", "c2", agentapi.JobRunState_JOB_RUN_STATE_STOPPED)
	byDeploy.StoppedByDeploy = "d1"
	rig.says(nil, byDeploy, byPerson)
	rig.has(exited("c2", "143"))
	rig.expect("stopped by a deploy", 0)
}

func TestEachFailedRunIsAlertedOfOnce(t *testing.T) {
	t.Parallel()
	rig := newJobsRig(t)
	first := failedRun("r1", "c1", 3)
	rig.says(nil, first)
	rig.has(exited("c1", "3"))
	rig.expect("a failed run", 1, "Job failed: Exited with 3")
	rig.expect("judged again", 1, "Job failed: Exited with 3")
	rig.has()
	rig.expect("its container was removed", 1, "Job failed: Exited with 3")

	second := failedRun("r2", "c2", 4)
	rig.says(nil, second, first)
	rig.has(exited("c2", "4"))
	rig.expect("another fails", 2, "Job failed: Exited with 4")

	never := failedRun("r3", "", 0)
	never.Reason, never.ExitCode, never.Started = "image_unavailable", nil, nil
	rig.says(nil, never, second)
	rig.has()
	rig.expect("one that never had a container", 3, "Job failed: Image not pulled")

	rig.says(otherRun("r4", "c4", agentapi.JobRunState_JOB_RUN_STATE_RUNNING), never)
	rig.has(stillRunning("c4"))
	rig.expect("a new start runs", 3)
	succeeded := otherRun("r4", "c4", agentapi.JobRunState_JOB_RUN_STATE_SUCCEEDED)
	rig.says(nil, succeeded, never)
	rig.has(exited("c4", "0"))
	rig.expect("it succeeded", 3)

	rig.says(nil, failedRun("r5", "c5", 5), succeeded)
	rig.has(exited("c5", "5"))
	rig.expect("one fails after a success", 4, "Job failed: Exited with 5")
}

func TestASilentHostAndARestartTellNothingAgain(t *testing.T) {
	t.Parallel()
	rig := newJobsRig(t)
	rig.says(nil, failedRun("r1", "c1", 3))
	rig.has(exited("c1", "3"))
	rig.expect("a failed run", 1, "Job failed: Exited with 3")

	rig.restart()
	rig.expect("after a restart", 1, "Job failed: Exited with 3")

	rig.host.JobsErr = errors.New("synthetic")
	rig.has(exited("c2", "137"))
	rig.expect("the host is silent", 1, "Job failed: Exited with 3", "not judged")

	rig.restart()
	rig.expect("silent since the start", 1, "not judged")
	rig.host.JobsErr = nil
	rig.expect("it answers", 1, "Job failed: Exited with 3")

	rig.says(nil, failedRun("r2", "c2", 6))
	rig.has(exited("c2", "6"))
	rig.restart()
	rig.expect("one that failed while Brine was away", 2, "Job failed: Exited with 6")
}

// A run whose container is gone, from before runs were judged, may have been
// told by its container: it is listed and not told.
func TestARunFromBeforeWhoseContainerIsGoneIsNotTold(t *testing.T) {
	t.Parallel()
	rig := newJobsRig(t)
	old := failedRun("r1", "c1", 3)
	old.Ended = timestamppb.New(time.Now().Add(-48 * time.Hour))
	rig.says(nil, old)
	// The stack is known to have jobs by a container of another.
	rig.has(exited("own", "0"))
	rig.expect("after an upgrade", 0, "Job failed: Exited with 3")
	rig.restart()
	rig.expect("and after a restart", 0, "Job failed: Exited with 3")
}

// `dill job`, hooks and checks leave a container and no run, and the old action a
// record.
func TestWhatLeavesNoRunIsAlertedOfAsBefore(t *testing.T) {
	t.Parallel()
	rig := newJobsRig(t)
	ran := otherRun("r1", "c1", agentapi.JobRunState_JOB_RUN_STATE_SUCCEEDED)
	ran.Asked = timestamppb.New(time.Now().Add(-48 * time.Hour))
	rig.says(nil, ran)
	rig.has(exited("own", "1"))
	rig.expect("dill job's container", 1, "Job failed: Exited (1) 1 minute ago")

	stacks, err := rig.s.Stacks.List()
	testutil.OK(t, err)
	record := jobRecord(stacks[0], "0123456789abcdef0123456789abcdef", "admin", "failed", nil).Record
	record.Host, record.CreatedAt, record.UpdatedAt = "local", time.Now(), time.Now()
	record.SentAt = &record.CreatedAt
	testutil.OK(t, rig.s.deploys.Requests.Store.Save(record))
	rig.has(exited("own2", "1"))
	if got := rig.judged("the old action fails", 2); len(got) != 1 {
		t.Fatalf("one finding for the job: %q", got)
	}
}

func TestAJobNotStartedAgainIsAlertedOfOnce(t *testing.T) {
	t.Parallel()
	rig := newJobsRig(t)
	stopped := otherRun("r1", "c1", agentapi.JobRunState_JOB_RUN_STATE_STOPPED)
	stopped.StoppedByDeploy, stopped.ReplacementDue = "d1", true
	rig.says(nil, stopped)
	rig.has(exited("c1", "143"))
	rig.expect("stopped and not yet tried", 0)

	stacks, err := rig.s.Stacks.List()
	testutil.OK(t, err)
	// The stack has no deploy to start the job from, so the start is refused.
	rig.s.deploys.StartDue(t.Context(), stacks[0].ID)
	why := rig.judged("it could not be started", 1)
	if len(why) != 1 || why[0][:len("Job migrate not started again: ")] != "Job migrate not started again: " {
		t.Fatalf("%q", why)
	}
	rig.restart()
	rig.expect("after a restart, before it is tried", 1)
	rig.s.deploys.StartDue(t.Context(), stacks[0].ID)
	rig.expect("tried again", 1, why...)

	rig.says(otherRun("r2", "c2", agentapi.JobRunState_JOB_RUN_STATE_RUNNING), stopped)
	rig.has(stillRunning("c2"))
	rig.expect("it was started", 1)
}
