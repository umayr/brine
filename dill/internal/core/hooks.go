package core

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/dag"
	"github.com/umayr/brine/dill/internal/log"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"io"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// RunHookJobs executes a hook's deduplicated job set on an authorized engine.
// Manual jobs are not run: each must already have succeeded. On an ambiguous
// start or wait, the exact container is retained and never retried.
func RunHookJobs(ctx context.Context, engine orchestrator.Engine, stack string, cfg *config.DillConfig, names []string) error {
	return runJobs(ctx, engine, stack, cfg, names, "", false)
}

// RunJob runs the job the operator named, manual or not. retry allows a new
// attempt when the last one never reached a known exit and is not running.
func RunJob(ctx context.Context, engine orchestrator.Engine, stack string, cfg *config.DillConfig, name string, retry bool) error {
	if cfg != nil && cfg.Jobs[name] != nil && cfg.Jobs[name].RunIn != "" {
		return fmt.Errorf("job %q has runIn, so only a hook of a service runs it", name)
	}
	return runJobs(ctx, engine, stack, cfg, []string{name}, name, retry)
}

func runJobs(ctx context.Context, engine orchestrator.Engine, stack string, cfg *config.DillConfig, names []string, named string, retry bool) error {
	if len(names) == 0 {
		return nil
	}
	r, err := readyJobs(ctx, engine, stack, cfg, names, named, retry)
	if err != nil {
		return err
	}
	return r.run(ctx, names)
}

// readyJobs makes the checks, and what they need, before any of the jobs.
func readyJobs(ctx context.Context, engine orchestrator.Engine, stack string, cfg *config.DillConfig, names []string, named string, retry bool) (*jobRun, error) {
	if engine == nil || cfg == nil || stack == "" {
		return nil, errors.New("missing job execution context")
	}
	if err := config.ValidateRuntime(cfg); err != nil {
		return nil, err
	}
	if config.RejectUnresolvedSecretDelivery(cfg) != nil {
		return nil, ErrSecretDeployUnsupported
	}
	if err := orchestrator.CheckNotMoving(ctx, engine, stack); err != nil {
		return nil, err
	}
	r := &jobRun{engine: engine, stack: stack, cfg: cfg, named: named, retry: retry}
	if err := r.running(names, func(n string, j *config.Job) error { return r.checkEngine(ctx, n, j) }); err != nil {
		return nil, err
	}
	if err := r.probe(ctx, names); err != nil {
		return nil, err
	}
	if r.onStackNetwork(names) {
		if err := orchestrator.CheckStackNetwork(ctx, engine, stack); err != nil {
			return nil, err
		}
		if err := engine.EnsureNetwork(ctx, stack); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// hookPrerequisites are the services that the jobs of an up phase need.
func hookPrerequisites(c *config.DillConfig, h *config.LifecycleHooks, phase string) []string {
	seen := map[string]bool{}
	deps := map[string]bool{}
	var visit func(string)
	visit = func(n string) {
		if seen[n] {
			return
		}
		seen[n] = true
		// A manual job is only checked, so deployment does not need what it runs against.
		if j := c.Jobs[n]; j != nil && !j.Manual() {
			for _, d := range j.DependsOn {
				deps[d] = true
			}
			for _, d := range j.AfterJobs {
				visit(d)
			}
		}
	}
	for _, ch := range []string{"create", "replace"} {
		for _, n := range config.MatchedJobs(h, phase, ch) {
			visit(n)
		}
	}
	var out []string
	for n := range deps {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

type jobRun struct {
	mu        sync.Mutex
	engine    orchestrator.Engine
	stack     string
	cfg       *config.DillConfig
	completed map[string]error

	named string // the job `dill job` named: it runs even if manual
	retry bool   // applies to the named job only

	// instead, if set, is called in place of running each job.
	instead func(context.Context, string, *config.Job) error

	// checking says that the jobs are a deployment's checks, and checked is
	// told how each of them ended.
	checking bool
	checked  func(string, CheckResult, error)

	made []string // the containers it created
}

// jobExit is a job that ended without success, and is not tried again.
type jobExit struct {
	id, name, job string
	code          int
	timedOut      bool
}

func (e *jobExit) Error() string {
	reason := fmt.Sprintf("exited %d", e.code)
	if e.timedOut {
		reason = "timed out"
	}
	return fmt.Sprintf("job %q %s; container %s retained", e.job, reason, e.name)
}

// CheckResult is how a deployment's check ended.
type CheckResult int

const (
	CheckPassed  CheckResult = iota
	CheckFailed              // it did not pass, or could not run
	CheckStopped             // the deployment was over, and it is not running
	CheckUnknown             // whether it has ended cannot be told
)

// ErrUnknownEnd is matched by the error of a job whose end the engine does not
// tell.
//
// A [HookError] of one that runs in a service matches it too.
var ErrUnknownEnd = errors.New("outcome unknown")

func (r *jobRun) run(ctx context.Context, names []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.completed == nil {
		r.completed = map[string]error{}
	}
	for _, n := range names {
		if err := r.visit(ctx, n); err != nil {
			return err
		}
	}
	return nil
}
func (r *jobRun) visit(ctx context.Context, n string) error {
	if err, ok := r.completed[n]; ok {
		return err
	}
	r.completed[n] = errors.New("cyclic job dependency")
	j := r.cfg.Jobs[n]
	if j == nil {
		return fmt.Errorf("unknown job %q", n)
	}
	var err error
	if j.Manual() && n != r.named {
		err = r.requireSuccess(ctx, n, j)
	} else {
		for _, d := range j.AfterJobs {
			if err := r.visit(ctx, d); err != nil {
				return err
			}
		}
		each := r.execute
		if r.instead != nil {
			each = r.instead
		}
		err = each(ctx, n, j)
		if r.checking {
			err = r.report(ctx, n, err)
		}
	}
	r.completed[n] = err
	return err
}

// report names the check in why it did not pass, and tells how it ended.
func (r *jobRun) report(ctx context.Context, n string, err error) error {
	result := CheckPassed
	switch {
	case err == nil:
	case errors.Is(err, ErrUnknownEnd):
		result, err = CheckUnknown, fmt.Errorf("check %q: %w", n, err)
	case ctx.Err() != nil:
		result, err = CheckStopped, fmt.Errorf("check %q stopped: %w", n, err)
	default:
		result, err = CheckFailed, fmt.Errorf("check %q failed: %w", n, err)
	}
	if r.checked != nil {
		r.checked(n, result, err)
	}
	return err
}

// preflight refuses, before anything changes, when a hook's job cannot run:
// a manual job has no success for its current revision, or a job's last attempt
// is running or never reached a known exit.
func (r *jobRun) preflight(ctx context.Context, names []string) error {
	seen := map[string]bool{}
	var visit func(string) error
	visit = func(n string) error {
		if seen[n] {
			return nil
		}
		seen[n] = true
		j := r.cfg.Jobs[n]
		if j == nil {
			return fmt.Errorf("unknown job %q", n)
		}
		if j.RunIn != "" {
			return nil // it has no container to be in the way
		}
		if j.Manual() {
			return r.requireSuccess(ctx, n, j)
		}
		for _, d := range j.AfterJobs {
			if err := visit(d); err != nil {
				return err
			}
		}
		if err := r.checkEngine(ctx, n, j); err != nil {
			return err
		}
		last, err := r.read(ctx, n, j, "")
		if err != nil {
			return err
		}
		run, err := stopping(ctx, n)
		if err != nil {
			return err
		}
		// Another container of the job's name is none of that run's.
		if run != "" && (last.id == "" || last.run == run) {
			return nil
		}
		return r.blocked(ctx, n, last, false)
	}
	for _, n := range names {
		if err := visit(n); err != nil {
			return err
		}
	}
	return nil
}

func (r *jobRun) requireSuccess(ctx context.Context, n string, j *config.Job) error {
	// Without the image there is no current revision to compare, and an older
	// success must not count.
	exists, err := r.engine.ImageExists(ctx, j.ImageRef(), "")
	if err != nil {
		return err
	}
	if !exists {
		return &ManualJobError{n, fmt.Sprintf("manual job %q: image %s is not present, so its current revision cannot be checked: run `dill job %s` first", n, j.Image, n)}
	}
	revision, err := r.revision(ctx, j)
	if err != nil {
		return err
	}
	last, err := r.read(ctx, n, j, revision)
	if err != nil {
		return err
	}
	if last.outcome == jobSucceeded {
		return nil
	}
	hint := "dill job " + n
	if last.outcome == jobCreated || last.outcome == jobUnknown {
		hint += " --retry"
	}
	return &ManualJobError{n, fmt.Sprintf("manual job %q has no successful run of its current revision (last: %s, container %s): run `%s` first", n, last.outcome, jobContainerName(r.stack, n), hint)}
}

// ErrManualJobRequired is matched by the error of a deployment refused because
// a manual job it needs has not succeeded.
var ErrManualJobRequired = errors.New("manual job has not succeeded")

// ManualJobError is that error, and names the job.
type ManualJobError struct{ Job, text string }

func (e *ManualJobError) Error() string        { return e.text }
func (e *ManualJobError) Is(target error) bool { return target == ErrManualJobRequired }

// ManualJob is the manual job err is over, or "".
func ManualJob(err error) string {
	if required, ok := errors.AsType[*ManualJobError](err); ok {
		return required.Job
	}
	return ""
}

func (r *jobRun) execute(ctx context.Context, n string, j *config.Job) error {
	last, err := r.read(ctx, n, j, "")
	if err != nil {
		return err
	}
	retry := r.retry && n == r.named
	if err := r.blocked(ctx, n, last, retry); err != nil {
		return err
	}
	for _, d := range j.DependsOn {
		s, id, err := r.need(ctx, d)
		if err != nil {
			return err
		}
		if err := r.waitFor(ctx, d, s, id); err != nil {
			return fmt.Errorf("job %q was not started: %w", n, err)
		}
	}
	spec, err := r.spec(ctx, n, j)
	if err != nil {
		return err
	}
	revision, name := spec.Labels[orchestrator.JobRevisionLabel], spec.Name
	previous := last.id
	for attempt := 1; ; attempt++ {
		id, err := r.create(ctx, n, previous, spec)
		if err != nil {
			return err
		}
		done, err := r.attempt(ctx, n, j, id, revision)
		if err != nil {
			return err
		}
		if done.outcome == jobSucceeded {
			return nil
		}
		if attempt >= j.Attempts {
			return &jobExit{id: id, name: name, job: n, code: done.exit, timedOut: done.timedOut}
		}
		logger.Warn("job attempt failed; retrying", "name", name)
		previous = id
	}
}

// need is a service that a job needs, and the ID of its container.
func (r *jobRun) need(ctx context.Context, d string) (*config.Service, string, error) {
	s := r.cfg.Services[d]
	if s == nil {
		return nil, "", fmt.Errorf("unknown job dependency %q", d)
	}
	name := s.EffectiveContainerName(r.stack, d)
	live, err := r.engine.InspectConfig(ctx, name)
	if err != nil {
		return nil, "", err
	}
	if err = orchestrator.CheckOwnership(name, r.stack, d, live); err != nil {
		return nil, "", err
	}
	return s, live.ID, nil
}

// spec pulls the job's image and has its networks made, and returns what its
// container is created from.
func (r *jobRun) spec(ctx context.Context, n string, j *config.Job) (orchestrator.JobSpec, error) {
	none := orchestrator.JobSpec{}
	exists, err := r.engine.ImageExists(ctx, j.ImageRef(), "")
	if err != nil {
		return none, err
	}
	// A check's image was pulled before anything changed, and is not pulled
	// again beside the new containers.
	if pullsJob(j, exists) && !(r.checking && exists) {
		if err = dag.Pull(ctx, r.engine, j.Image, "", io.Discard); err != nil {
			return none, fmt.Errorf("pull job %q image failed", n)
		}
	}
	revision, err := r.revision(ctx, j)
	if err != nil {
		return none, err
	}
	mounts, secrets, err := jobStorage(r.cfg.Files, n, j)
	if err != nil {
		return none, fmt.Errorf("job %q: %w", n, err)
	}
	env := make([]string, 0, len(j.Environment))
	for k, v := range j.Environment {
		env = append(env, k+"="+v)
	}
	sort.Strings(env)
	networks, err := r.makeNetworks(ctx, j)
	if err != nil {
		return none, fmt.Errorf("job %q: %w", n, err)
	}
	timeout := ""
	if j.Timeout != nil {
		timeout = strconv.FormatInt(int64(*j.Timeout), 10)
	}
	return orchestrator.JobSpec{Check: r.checking, Name: jobContainerName(r.stack, n), Image: j.ImageRef(), Command: j.Command, Entrypoint: j.Entrypoint, Env: env, User: j.User, Network: r.stack, CapDrop: j.CapDrop, NoNewPrivileges: j.NoNewPrivileges, Stack: r.stack, Mounts: mounts, Secrets: secrets, Container: j.Container(), Networks: networks, Labels: map[string]string{
		orchestrator.JobStackLabel:    r.stack,
		orchestrator.JobNameLabel:     n,
		orchestrator.JobRevisionLabel: revision,
		orchestrator.JobTimeoutLabel:  timeout,
	}}, nil
}

// create removes the job's previous container, if there is one, and creates
// the new one, which it does not start.
func (r *jobRun) create(ctx context.Context, n, previous string, spec orchestrator.JobSpec) (string, error) {
	if previous != "" {
		// Not forced: the engine refuses if the container started meanwhile.
		remove := func(ctx context.Context) error { return r.engine.RemoveJob(ctx, previous) }
		if err := dag.Whole(ctx, 0, remove); err != nil {
			return "", fmt.Errorf("job %q: cannot remove previous container %s: %w", n, spec.Name, err)
		}
	}
	spec.Labels = maps.Clone(spec.Labels)
	spec.Labels[orchestrator.JobStartedLabel] = time.Now().UTC().Format(time.RFC3339Nano)
	var id string
	err := dag.Whole(ctx, 0, func(ctx context.Context) (err error) {
		id, err = r.engine.CreateJob(ctx, spec)
		return err
	})
	if err != nil {
		return "", fmt.Errorf("create job %q: outcome unknown; inspect container name %s before retry: %w", n, spec.Name, err)
	}
	r.made = append(r.made, id)
	return id, nil
}

// attempt starts a created job container and waits for it. It returns an error
// unless the engine shows a known success or failure.
func (r *jobRun) attempt(ctx context.Context, n string, j *config.Job, id, revision string) (jobRecord, error) {
	unknown := r.unknownEnd(n, id)
	if err := ctx.Err(); err != nil {
		return jobRecord{}, fmt.Errorf("job %q was not started; container %s retained: %w", n, jobContainerName(r.stack, n), err)
	}
	start := func(ctx context.Context) error { return r.engine.StartJob(ctx, id) }
	if err := dag.Whole(ctx, 0, start); err != nil {
		if r.checking {
			return jobRecord{}, r.unfinished(ctx, n, id, err)
		}
		return jobRecord{}, fmt.Errorf("%w: %w", unknown, err)
	}
	waitCtx := ctx
	if j.Timeout != nil {
		var cancel context.CancelFunc
		waitCtx, cancel = context.WithTimeout(ctx, time.Duration(*j.Timeout)*time.Second)
		defer cancel()
	}
	result, err := r.engine.WaitJob(waitCtx, id)
	if err != nil || !result.Known {
		// Only the job's own deadline stops it. Cancellation leaves it alone.
		if j.Timeout == nil || ctx.Err() != nil || !errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
			if r.checking {
				return jobRecord{}, r.unfinished(ctx, n, id, err)
			}
			return jobRecord{}, unknown
		}
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), jobStopTimeout)
		defer cancel()
		if err := r.engine.StopService(stopCtx, id); err != nil {
			return jobRecord{}, fmt.Errorf("%w: timed out and stop failed: %w", unknown, err)
		}
		if result, err = r.engine.WaitJob(stopCtx, id); err != nil || !result.Known {
			return jobRecord{}, unknown
		}
	}
	read, cancel := context.WithTimeout(context.WithoutCancel(ctx), jobStopTimeout)
	defer cancel()
	done, err := r.read(read, n, j, revision)
	if err != nil || done.id != id || (done.outcome != jobSucceeded && done.outcome != jobFailed) {
		return jobRecord{}, unknown
	}
	return done, nil
}

const jobStopTimeout = time.Minute

func (r *jobRun) unknownEnd(n, id string) error {
	return fmt.Errorf("job %q %w; inspect container %s (%s)", n, ErrUnknownEnd, jobContainerName(r.stack, n), id)
}

// unfinished stops a check whose end was not seen, so that nothing is put back
// while it runs, and says why it did not pass. cause is what the engine said.
func (r *jobRun) unfinished(ctx context.Context, n, id string, cause error) error {
	stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), jobStopTimeout)
	defer cancel()
	// One that has ended or never started may refuse: the container says.
	_ = r.engine.StopService(stop, id)
	state, err := r.engine.InspectJob(stop, id)
	if err != nil || !state.Exited && !state.Created {
		return r.unknownEnd(n, id)
	}
	name := jobContainerName(r.stack, n)
	switch {
	case ctx.Err() != nil:
		return fmt.Errorf("job %q did not end; container %s retained: %w", n, name, ctx.Err())
	case state.Created:
		return fmt.Errorf("job %q did not start; container %s retained: %w", n, name, cause)
	}
	return fmt.Errorf("job %q ended with no result; container %s retained: %w", n, name, cmp.Or(cause, errUnknownResult))
}

var errUnknownResult = errors.New("the engine gave no exit status")

type jobOutcome int

const (
	jobAbsent  jobOutcome = iota
	jobRunning            // still running, paused or stopping
	jobCreated            // never started
	jobUnknown            // no known exit, or no record labels
	jobStale              // finished, but for another revision
	jobFailed
	jobSucceeded
)

func (o jobOutcome) String() string {
	return [...]string{"never run", "running", "created, not started", "unknown", "stale", "failed", "succeeded"}[o]
}

type jobRecord struct {
	id       string
	run      string // the recorded run the container was made for
	outcome  jobOutcome
	exit     int
	timedOut bool
}

// JobContainerName is the name of the container of a job's last attempt.
func JobContainerName(stack, job string) string { return jobContainerName(stack, job) }

func jobContainerName(stack, job string) string {
	return fmt.Sprintf("dill-job-%x", sha256.Sum256([]byte(stack+"\x00"+job)))
}

// jobExecution is what an attempt runs, and so what its revision covers. Policy
// and ordering fields (trigger, timeout, attempts, successExitCodes, pullPolicy,
// dependsOn, afterJobs) are left out: changing them must not force a rerun.
// Field order and omitempty are part of the digest.
type jobExecution struct {
	Image           string            `json:"image"` // engine image ID
	Command         []string          `json:"command"`
	Entrypoint      []string          `json:"entrypoint,omitempty"`
	Env             map[string]string `json:"env,omitempty"`
	User            string            `json:"user,omitempty"`
	Network         string            `json:"network"`
	CapDrop         []string          `json:"capDrop,omitempty"`
	NoNewPrivileges bool              `json:"noNewPrivileges,omitempty"`
	// The grants, never a secret's content or a digest of it.
	Mounts  []config.HashedMount `json:"mounts,omitempty"`
	Secrets []config.SecretGrant `json:"secrets,omitempty"`
	// As a service's config hash covers them. The host's defaults are not in it.
	Networks   []config.HashedNetwork `json:"networks,omitempty"`
	ExtraHosts []config.ExtraHost     `json:"extraHosts,omitempty"`
	Resources  *config.ResourceLimits `json:"resources,omitempty"`
	Devices    []config.Device        `json:"devices,omitempty"`
	Init       *bool                  `json:"init,omitempty"`
	Logging    *config.Logging        `json:"logging,omitempty"`
}

// revision identifies what a run executed. Unkeyed like the dill.config-hash
// label, which the same readers can see.
func (r *jobRun) revision(ctx context.Context, j *config.Job) (string, error) {
	image, err := r.engine.LocalImageID(ctx, j.ImageRef(), "")
	if err != nil || image == "" {
		return "", fmt.Errorf("resolve job image %s: %w", j.Image, errors.Join(err, orchestrator.ErrNotFound))
	}
	w := j.Workload()
	volumes, err := w.NormalizedVolumes()
	if err != nil {
		return "", err
	}
	networks, err := j.ResolveNetworks(r.stack)
	if err != nil {
		return "", err
	}
	limits, err := config.NormalizeResources(w)
	if err != nil {
		return "", err
	}
	var resources *config.ResourceLimits
	if !limits.IsZero() {
		resources = &limits
	}
	var mounts []config.HashedMount
	if len(volumes) > 0 {
		mounts = config.HashedMounts(config.ResolveVolumes(volumes, r.stack))
		slices.SortFunc(mounts, func(a, b config.HashedMount) int { return strings.Compare(a.Target, b.Target) })
	}
	secrets := slices.Clone(j.Secrets)
	slices.SortFunc(secrets, func(a, b config.SecretGrant) int { return strings.Compare(a.Name, b.Name) })
	data, err := json.Marshal(jobExecution{Image: image, Command: j.Command, Entrypoint: j.Entrypoint, Env: j.Environment, User: j.User, Network: r.stack,
		CapDrop: w.NormalizedCapDrop(), NoNewPrivileges: j.NoNewPrivileges, Mounts: mounts, Secrets: secrets,
		Networks: config.HashedNetworks(networks, ""), ExtraHosts: w.NormalizedExtraHosts(), Resources: resources,
		Devices: config.HashedDevices(j.Devices), Init: j.Init, Logging: config.HashedLogging(j.Logging)})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
}

// read derives the last outcome from the retained job container. With an empty
// revision, any finished attempt counts, whatever it ran.
func (r *jobRun) read(ctx context.Context, n string, j *config.Job, revision string) (jobRecord, error) {
	name := jobContainerName(r.stack, n)
	state, err := r.engine.InspectJob(ctx, name)
	if errors.Is(err, orchestrator.ErrNotFound) {
		return jobRecord{}, nil
	}
	if err != nil {
		return jobRecord{}, fmt.Errorf("job %q: inspect container %s: %w", n, name, err)
	}
	stack, job := state.Labels[orchestrator.JobStackLabel], state.Labels[orchestrator.JobNameLabel]
	if state.Labels["dill.managed"] != "" || (stack != "" && stack != r.stack) || (job != "" && job != n) {
		return jobRecord{}, fmt.Errorf("job %q: %w: container %s is not this job's", n, orchestrator.ErrOwnershipConflict, name)
	}
	record := jobRecord{id: state.ID, run: state.Labels[orchestrator.JobRunLabel], outcome: jobUnknown, exit: state.ExitCode}
	ran := state.Labels[orchestrator.JobRevisionLabel]
	switch {
	case state.Running:
		record.outcome = jobRunning
	case state.Created:
		record.outcome = jobCreated
		if unstarted(ctx, n, state.Labels[orchestrator.JobRunLabel]) {
			record.outcome = jobAbsent
		}
	case !state.Exited || state.ExitCode < 0 || stack == "" || job == "" || ran == "" || state.Labels[orchestrator.JobStartedLabel] == "":
	case revision != "" && ran != revision:
		record.outcome = jobStale
	default:
		// The engine's own times decide, so an overrun stays a failure even if
		// the job exited zero on the stop signal or Dill never enforced it.
		// The timeout is the attempt's own, so raising it later cannot turn an
		// overrun into success. Empty means it had none.
		if limit := state.Labels[orchestrator.JobTimeoutLabel]; limit != "" {
			seconds, err := strconv.ParseInt(limit, 10, 64)
			if err != nil {
				record.outcome = jobUnknown
				break
			}
			record.timedOut = Overran(state, time.Duration(seconds)*time.Second)
		}
		record.outcome = jobFailed
		if !record.timedOut && j.Succeeded(state.ExitCode) {
			record.outcome = jobSucceeded
		}
	}
	return record, nil
}

// Overran is whether, by the engine's own times, a container that has ended ran
// as long as its timeout or longer.
func Overran(state orchestrator.JobState, timeout time.Duration) bool {
	return !state.StartedAt.IsZero() && state.FinishedAt.Sub(state.StartedAt) >= timeout
}

// forgetJobs removes, after a deployment of the whole stack, the containers of
// jobs the recipe no longer has that ran and succeeded: nothing reads those. A
// job it has keeps its container, which is its record, and one that did not
// succeed stays for its log. It is best effort: what cannot be read stays.
func (d *deployment) forgetJobs(ctx context.Context) error {
	if len(d.Services) > 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, jobStopTimeout)
	defer cancel()
	left, err := orchestrator.StackJobs(ctx, d.engine, d.Stack)
	if err != nil {
		logger.Warn("old job containers were not looked at", "err", err)
		return nil
	}
	r := jobRun{engine: d.engine, stack: d.Stack}
	for _, c := range left {
		state, err := d.engine.InspectJob(ctx, c.Name)
		if err != nil {
			continue
		}
		job := state.Labels[orchestrator.JobNameLabel]
		if d.cfg.Jobs[job] != nil || c.Name != jobContainerName(d.Stack, job) {
			continue // the recipe's, or not a job's container
		}
		// Without the job's own exit codes only zero is success.
		last, err := r.read(ctx, job, &config.Job{}, "")
		if err != nil || last.outcome != jobSucceeded {
			continue
		}
		// Not forced: the engine refuses one that has been started again.
		if err := d.engine.RemoveJob(ctx, last.id); err != nil {
			logger.Warn("an old job container was not removed", "name", c.Name, "err", err)
		}
	}
	return nil
}

// blocked reports why a new attempt must not start. A check that never started
// does not block: it changes nothing, so it is just run.
func (r *jobRun) blocked(ctx context.Context, n string, last jobRecord, retry bool) error {
	name := jobContainerName(r.stack, n)
	busy, err := pending(ctx, n)
	if err != nil {
		return err
	}
	switch {
	case busy:
		return blockedError{fmt.Errorf("job %q has a run that has not ended: wait for it, or stop it", n)}
	case last.outcome == jobRunning:
		return blockedError{fmt.Errorf("job %q is still running in container %s: wait for it, or stop it yourself", n, name)}
	case !retry && (last.outcome == jobCreated && !r.checking && !r.cfg.Checks()[n] || last.outcome == jobUnknown):
		return blockedError{fmt.Errorf("job %q last outcome is %s (container %s): check what it changed, then run `dill job %s --retry`", n, last.outcome, name, n)}
	}
	return nil
}
