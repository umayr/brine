package core_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// jobFake keeps job containers like an engine does: by name, with their labels,
// state and exit code.
type jobFake struct {
	deployFake
	jmu      sync.Mutex
	jobs     map[string]orchestrator.JobState
	created  []string // job names, in creation order
	exits    []int    // consumed by started jobs; empty means 0
	image    string
	startErr error
	hang     bool // Wait blocks until the context ends
	lost     bool // the job exits, but Wait fails
	noImage  bool
}

func (f *jobFake) ImageExists(context.Context, string, string) (bool, error) { return !f.noImage, nil }

func newJobFake() *jobFake {
	return &jobFake{jobs: map[string]orchestrator.JobState{}, image: "sha256:one"}
}

func (f *jobFake) LocalImageID(context.Context, string, string) (string, error) { return f.image, nil }
func (f *jobFake) CreateJob(_ context.Context, s orchestrator.JobSpec) (string, error) {
	f.jmu.Lock()
	defer f.jmu.Unlock()
	if _, ok := f.jobs[s.Name]; ok {
		return "", errors.New("name in use")
	}
	f.created = append(f.created, s.Labels[orchestrator.JobNameLabel])
	id := strings.Repeat("a", len(f.created))
	f.jobs[s.Name] = orchestrator.JobState{ID: id, Labels: s.Labels, Created: true}
	return id, nil
}
func (f *jobFake) find(id string) (string, orchestrator.JobState) {
	for name, s := range f.jobs {
		if s.ID == id {
			return name, s
		}
	}
	return "", orchestrator.JobState{}
}
func (f *jobFake) exit(id string, code int) {
	name, s := f.find(id)
	s.Running, s.Created, s.Exited, s.ExitCode, s.FinishedAt = false, false, true, code, time.Now()
	f.jobs[name] = s
}
func (f *jobFake) StartJob(_ context.Context, id string) error {
	f.jmu.Lock()
	defer f.jmu.Unlock()
	if f.startErr != nil {
		return f.startErr
	}
	name, s := f.find(id)
	s.Created, s.Running, s.StartedAt = false, true, time.Now()
	f.jobs[name] = s
	if !f.hang {
		code := 0
		if len(f.exits) > 0 {
			code, f.exits = f.exits[0], f.exits[1:]
		}
		f.exit(id, code)
	}
	return nil
}
func (f *jobFake) WaitJob(ctx context.Context, id string) (orchestrator.JobResult, error) {
	f.jmu.Lock()
	_, s := f.find(id)
	f.jmu.Unlock()
	if s.Running {
		<-ctx.Done()
		return orchestrator.JobResult{}, ctx.Err()
	}
	if f.lost {
		return orchestrator.JobResult{}, errors.New("connection lost")
	}
	return orchestrator.JobResult{Known: true, ExitCode: int64(s.ExitCode)}, nil
}
func (f *jobFake) StopService(_ context.Context, id string) error {
	f.jmu.Lock()
	defer f.jmu.Unlock()
	f.record("stop:" + id)
	f.exit(id, 0) // a job that traps the stop signal and exits zero
	return nil
}
func (f *jobFake) RemoveJob(_ context.Context, id string) error {
	f.jmu.Lock()
	defer f.jmu.Unlock()
	name, s := f.find(id)
	if name == "" || s.Running {
		return errors.New("cannot remove")
	}
	delete(f.jobs, name)
	return nil
}
func (f *jobFake) InspectJob(_ context.Context, name string) (orchestrator.JobState, error) {
	f.jmu.Lock()
	defer f.jmu.Unlock()
	s, ok := f.jobs[name]
	if !ok {
		return s, orchestrator.ErrNotFound
	}
	return s, nil
}
func (f *jobFake) ListJobs(_ context.Context, stack string) ([]string, error) {
	f.jmu.Lock()
	defer f.jmu.Unlock()
	var names []string
	for name, s := range f.jobs {
		if s.Labels[orchestrator.JobStackLabel] == stack {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names, nil
}

// only returns the single retained job container.
func (f *jobFake) only(t *testing.T) (string, orchestrator.JobState) {
	t.Helper()
	if len(f.jobs) != 1 {
		t.Fatalf("jobs: %v", f.jobs)
	}
	for name, s := range f.jobs {
		return name, s
	}
	panic("unreachable")
}

func jobConfig(j config.Job) *core.Config {
	if j.Image == "" {
		j.Image, j.Command = "img", []string{"true"}
	}
	j.Environment = map[string]string{"TOKEN": "synthetic-env-value"}
	return &core.Config{Name: "stack", Engine: "docker", Jobs: map[string]*config.Job{"init": &j}, Services: map[string]*config.Service{
		"web": {Image: "web", PullPolicy: "missing", Hooks: &config.LifecycleHooks{BeforeUp: []config.Hook{{Job: "init"}}}},
	}}
}

func runNamed(f *jobFake, cfg *core.Config, retry bool) error {
	return core.RunJob(context.Background(), f, "stack", cfg, "init", retry)
}

// runHook is what a beforeUp hook does: a manual job is only checked.
func runHook(f *jobFake, cfg *core.Config) error {
	return core.RunHookJobs(context.Background(), f, "stack", cfg, []string{"init"})
}

func TestJobOutcomes(t *testing.T) {
	exited := func(code int) func(*orchestrator.JobState) {
		return func(s *orchestrator.JobState) { s.ExitCode = code }
	}
	for _, tc := range []struct {
		name         string
		mutate       func(*orchestrator.JobState)
		prerequisite bool   // satisfies a manual prerequisite
		plain, retry bool   // a new attempt starts without and with --retry
		outcome      string // named in the refusal
	}{
		// The record alone decides, whether or not Dill saw the exit.
		{"succeeded", exited(0), true, true, true, ""},
		{"listed code", exited(3), true, true, true, ""},
		{"failed", exited(1), false, true, true, "failed"},
		{"stale", func(s *orchestrator.JobState) { s.Labels[orchestrator.JobRevisionLabel] = "old" }, false, true, true, "stale"},
		{"created", func(s *orchestrator.JobState) { s.Exited, s.Created = false, true }, false, false, true, "created, not started"},
		{"running", func(s *orchestrator.JobState) { s.Exited, s.Running = false, true }, false, false, false, "running"},
		{"no exit code", func(s *orchestrator.JobState) { s.Exited = false }, false, false, true, "unknown"},
		{"negative exit code", exited(-1), false, false, true, "unknown"},
		{"missing labels", func(s *orchestrator.JobState) { s.Labels = nil }, false, false, true, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := jobConfig(config.Job{Trigger: "manual", SuccessExitCodes: []int{0, 3}})
			seed := func() *jobFake {
				f := newJobFake()
				if err := runNamed(f, cfg, false); err != nil {
					t.Fatal(err)
				}
				name, s := f.only(t)
				tc.mutate(&s)
				f.jobs[name] = s
				f.created = nil
				return f
			}
			f := seed()
			err := runHook(f, cfg)
			if (err == nil) != tc.prerequisite || len(f.created) != 0 {
				t.Fatalf("prerequisite: err=%v created=%v", err, f.created)
			}
			if err != nil {
				name, _ := f.only(t)
				if job := core.ManualJob(err); job != "init" {
					t.Fatalf("the refusal is over job %q", job)
				}
				for _, want := range []string{tc.outcome, "dill job init", name} {
					if !strings.Contains(err.Error(), want) {
						t.Fatalf("refusal %q lacks %q", err, want)
					}
				}
				if strings.Contains(err.Error(), "synthetic-env-value") {
					t.Fatal("env value in error")
				}
			}
			for _, retry := range []bool{false, true} {
				want := tc.plain
				if retry {
					want = tc.retry
				}
				f := seed()
				name, before := f.only(t)
				err := runNamed(f, cfg, retry)
				if (err == nil) != want || (len(f.created) == 1) != want {
					t.Fatalf("retry=%v: err=%v created=%v", retry, err, f.created)
				}
				if !want {
					if _, after := f.only(t); after.ID != before.ID || !strings.Contains(err.Error(), name) {
						t.Fatalf("retry=%v: replaced or unnamed: %v", retry, err)
					}
				}
			}
		})
	}
}

// A new run removes the container of the one before, and no other's that has its
// name.
func TestJobKeepsTheContainerOfAnother(t *testing.T) {
	for label, value := range map[string]string{orchestrator.JobStackLabel: "other", orchestrator.JobNameLabel: "other", "dill.managed": "true"} {
		cfg := jobConfig(config.Job{Trigger: "manual"})
		f := newJobFake()
		if err := runNamed(f, cfg, false); err != nil {
			t.Fatal(err)
		}
		_, before := f.only(t)
		before.Labels[label] = value
		if err := runNamed(f, cfg, true); !errors.Is(err, orchestrator.ErrOwnershipConflict) {
			t.Errorf("%s=%s: %v", label, value, err)
		}
		if _, after := f.only(t); after.ID != before.ID || len(f.created) != 1 {
			t.Errorf("%s=%s: the container was replaced", label, value)
		}
	}
}

func TestJobAttempts(t *testing.T) {
	for _, tc := range []struct {
		name     string
		job      config.Job
		fake     func(*jobFake)
		attempts int
		want     string
	}{
		{"retried until success", config.Job{Attempts: 3}, func(f *jobFake) { f.exits = []int{1, 1, 0} }, 3, ""},
		{"exhausted", config.Job{Attempts: 2}, func(f *jobFake) { f.exits = []int{1, 7} }, 2, "exited 7"},
		{"one by default", config.Job{}, func(f *jobFake) { f.exits = []int{1} }, 1, "exited 1"},
		{"listed code is not retried", config.Job{Attempts: 3, SuccessExitCodes: []int{2}}, func(f *jobFake) { f.exits = []int{2} }, 1, ""},
		{"zero can fail", config.Job{SuccessExitCodes: []int{2}}, func(*jobFake) {}, 1, "exited 0"},
		{"start unknown", config.Job{Attempts: 3}, func(f *jobFake) { f.startErr = errors.New("start") }, 1, "outcome unknown"},
		{"wait unknown", config.Job{Attempts: 3}, func(f *jobFake) { f.lost = true }, 1, "outcome unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newJobFake()
			tc.fake(f)
			err := runHook(f, jobConfig(tc.job))
			if (tc.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err=%v want %q", err, tc.want)
			}
			if len(f.created) != tc.attempts {
				t.Fatalf("attempts %v", f.created)
			}
			f.only(t) // the last attempt is retained
		})
	}
}

func TestJobTimeoutAndCancellation(t *testing.T) {
	second := config.GracePeriod(1)
	cfg := jobConfig(config.Job{Trigger: "manual", Timeout: &second})
	f := newJobFake()
	f.hang = true
	err := runNamed(f, cfg, false)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("timeout: %v", err)
	}
	// Exiting zero on the stop signal does not turn a timeout into success, even
	// after the configured timeout is raised.
	hour := config.GracePeriod(3600)
	cfg.Jobs["init"].Timeout = &hour
	if err := runHook(f, cfg); err == nil || !strings.Contains(err.Error(), "failed") {
		t.Fatalf("after timeout: %v", err)
	}
	cfg.Jobs["init"].Timeout = &second

	f = newJobFake()
	f.hang = true
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err = core.RunJob(ctx, f, "stack", cfg, "init", false)
	if err == nil || !strings.Contains(err.Error(), "outcome unknown") {
		t.Fatalf("cancel: %v", err)
	}
	if _, s := f.only(t); !s.Running || len(f.calls) != 1 { // only the network
		t.Fatalf("cancellation touched the job: %+v %v", s, f.calls)
	}
}

func TestManualPrerequisiteGatesDeploy(t *testing.T) {
	cfg := jobConfig(config.Job{Trigger: "manual"})
	f := newJobFake()
	deploy := func() error {
		f.calls = nil
		return core.Deploy(context.Background(), cfg, core.DeployOptions{Stack: "stack", Timeout: time.Second, Open: func(context.Context, *core.Config) (core.DeployEngine, error) { return f, nil }})
	}
	mutated := func() bool {
		return slices.ContainsFunc(f.calls, func(c string) bool { return c == "network" || strings.HasPrefix(c, "start:") })
	}
	if err := deploy(); err == nil || !strings.Contains(err.Error(), "dill job init") || mutated() || len(f.created) != 0 {
		t.Fatalf("never run: %v %v", err, f.calls)
	}
	if err := runNamed(f, cfg, false); err != nil {
		t.Fatal(err)
	}
	if err := deploy(); err != nil || len(f.created) != 1 {
		t.Fatalf("after success: %v %v", err, f.created)
	}
	f.image = "sha256:two"
	if err := deploy(); err == nil || !strings.Contains(err.Error(), "stale") || mutated() {
		t.Fatalf("new image: %v", err)
	}
}

func TestEachDeploymentPreflightAndRerun(t *testing.T) {
	cfg := jobConfig(config.Job{})
	f := newJobFake()
	deploy := func() error {
		f.calls = nil
		return core.Deploy(context.Background(), cfg, core.DeployOptions{Stack: "stack", Timeout: time.Second, Open: func(context.Context, *core.Config) (core.DeployEngine, error) { return f, nil }})
	}
	f.exits = []int{1}
	if err := deploy(); err == nil || !strings.Contains(err.Error(), "exited 1") {
		t.Fatalf("failure: %v", err)
	}
	f.image = "sha256:two" // a finished attempt on an older revision reruns
	if err := deploy(); err != nil || len(f.created) != 2 {
		t.Fatalf("rerun: %v %v", err, f.created)
	}
	name, s := f.only(t)
	s.Exited, s.Running = false, true
	f.jobs[name] = s
	if err := deploy(); err == nil || !strings.Contains(err.Error(), "still running") || len(f.created) != 2 {
		t.Fatalf("running: %v", err)
	}
	if slices.Contains(f.calls, "network") {
		t.Fatalf("changed before refusing: %v", f.calls)
	}
}

// A teardown stops a job that runs, and rm leaves it. A job container that says
// it is another stack's stops both.
func TestRemovalOfJobs(t *testing.T) {
	for action, want := range map[core.RemovalAction][]string{core.RemovalTeardown: nil, core.RemovalStopped: {"busy"}} {
		f := newJobFake()
		for name, running := range map[string]bool{"done": false, "busy": true} {
			f.jobs[name] = orchestrator.JobState{ID: name, Running: running, Exited: !running, Labels: map[string]string{orchestrator.JobStackLabel: "stack"}}
		}
		request := core.RemovalRequest{Action: action, Stack: "stack", Config: &core.Config{}}
		if err := remove(context.Background(), jobsOnly{jobFake: f}, request); err != nil || !slices.Equal(slices.Collect(maps.Keys(f.jobs)), want) {
			t.Fatalf("%s: %v, left %v", action, err, f.jobs)
		}
		f.jobs["other"] = orchestrator.JobState{ID: "other", Exited: true, Labels: map[string]string{orchestrator.JobStackLabel: "another"}}
		if err := remove(context.Background(), jobsOnly{f, []string{"other"}}, request); !errors.Is(err, orchestrator.ErrOwnershipConflict) || f.jobs["other"].ID == "" {
			t.Fatalf("%s: %v, left %v", action, err, f.jobs)
		}
	}
}

// jobsOnly has no services. Its jobs are listed too, whosever they are.
type jobsOnly struct {
	*jobFake
	jobs []string
}

func (jobsOnly) ListStack(context.Context, string) ([]string, error)        { return nil, nil }
func (jobsOnly) ListStackVolumes(context.Context, string) ([]string, error) { return nil, nil }
func (e jobsOnly) ListJobs(ctx context.Context, stack string) ([]string, error) {
	names, err := e.jobFake.ListJobs(ctx, stack)
	return append(names, e.jobs...), err
}

// The digest is stored on containers: changing it makes every recorded manual
// success stale. It is the SHA-256 of the JSON in the comment.
func TestJobRevisionStable(t *testing.T) {
	// {"image":"sha256:one","command":["true"],"env":{"TOKEN":"synthetic-env-value"},"network":"stack","capDrop":["CHOWN","KILL"],"noNewPrivileges":true}
	const want = "da73c3cf72b82c149ac33bf09ca23009c2735b178af3979c7e47d2c9c77fd31a"
	f := newJobFake()
	if err := runNamed(f, jobConfig(config.Job{Image: "img", Command: []string{"true"}, CapDrop: []string{"KILL", "CHOWN"}, NoNewPrivileges: true}), false); err != nil {
		t.Fatal(err)
	}
	if _, s := f.only(t); s.Labels[orchestrator.JobRevisionLabel] != want {
		t.Fatalf("revision = %s", s.Labels[orchestrator.JobRevisionLabel])
	}
}

func TestJobRevisionCoversOnlyExecution(t *testing.T) {
	cfg := jobConfig(config.Job{Trigger: "manual"})
	f := newJobFake()
	if err := runNamed(f, cfg, false); err != nil {
		t.Fatal(err)
	}
	second := config.GracePeriod(1)
	j := cfg.Jobs["init"]
	j.Attempts, j.Timeout, j.SuccessExitCodes, j.PullPolicy = 3, &second, []int{0, 2}, "always"
	if err := runHook(f, cfg); err != nil {
		t.Fatalf("policy change: %v", err)
	}
	j.Environment["TOKEN"] = "other"
	if err := runHook(f, cfg); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("env change: %v", err)
	}
}

// A pruned image may come back under the same tag as something else.
func TestManualPrerequisiteNeedsImage(t *testing.T) {
	cfg := jobConfig(config.Job{Trigger: "manual"})
	f := newJobFake()
	if err := runNamed(f, cfg, false); err != nil {
		t.Fatal(err)
	}
	f.noImage = true
	err := runHook(f, cfg)
	if err == nil || !strings.Contains(err.Error(), "not present") || !strings.Contains(err.Error(), "dill job init") {
		t.Fatalf("missing image: %v", err)
	}
}
