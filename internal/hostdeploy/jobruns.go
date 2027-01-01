package hostdeploy

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
)

// HeldRun is a run of a job in the way of a request that does not stop it by
// itself.
type HeldRun struct {
	ID      string        `json:"id"`
	Job     string        `json:"job"`
	Started time.Time     `json:"started,omitzero"`
	Usual   time.Duration `json:"usual,omitempty"`
	// OnDeploy is "ask" or "wait".
	OnDeploy string `json:"on_deploy"`
}

// CanStop reports whether a person may agree to stop the run.
func (h HeldRun) CanStop() bool { return h.OnDeploy == onDeployAsk }

const onDeployAsk, onDeployWait = "ask", "wait"

func heldRun(id, job string, onDeploy agentapi.JobOnDeploy) HeldRun {
	h := HeldRun{ID: id, Job: job, OnDeploy: onDeployWait}
	if onDeploy == agentapi.JobOnDeploy_JOB_ON_DEPLOY_ASK {
		h.OnDeploy = onDeployAsk
	}
	return h
}

// planHolds are the runs of plan that would hold its request up. A run that has
// not started, and one that says restart, Dill stops by itself.
func planHolds(plan *agentapi.DeployPlan) []HeldRun {
	var out []HeldRun
	for _, r := range plan.GetRuns() {
		if r.GetUnstarted() || r.GetOnDeploy() == agentapi.JobOnDeploy_JOB_ON_DEPLOY_RESTART {
			continue
		}
		h := heldRun(r.GetRun(), r.GetJob(), r.GetOnDeploy())
		if r.GetStarted() != nil {
			h.Started = r.GetStarted().AsTime()
		}
		h.Usual = r.GetUsual().AsDuration()
		out = append(out, h)
	}
	return out
}

// HeldUpBy are the runs in the way of r's plan that would hold it up.
func (r *Record) HeldUpBy() ([]HeldRun, error) {
	plan, err := PlanOf(r)
	if err != nil {
		return nil, ErrUnreadable
	}
	return planHolds(plan), nil
}

// HeldError refuses a request that something holds up: runs of jobs, or
// services that say not now. Its reason is Dill's, job_running or not_now.
type HeldError struct {
	Runs []HeldRun
	// NotNow says services said no, and Asked which, as far as the host said.
	NotNow bool
	Asked  []NotNow
	// Gone is set when a run to stop is not one of the plan's, or a service to
	// stop anyway has not said no.
	Gone bool
}

// Reason is Dill's word for what holds the request up.
func (e *HeldError) Reason() host.Reason {
	if e.NotNow {
		return host.ReasonNotNow
	}
	return host.ReasonJobRunning
}

func (e *HeldError) Error() string {
	switch {
	case e.NotNow && e.Gone:
		return "A service to stop anyway has not said not now. Review the stack again."
	case e.NotNow:
		return NotNowTitle(e.Asked) + "."
	case e.Gone:
		return "A run to stop has ended or is not in this plan. Review the stack again."
	}
	switch jobs := e.JobNames(); len(jobs) {
	case 0:
		return "A job of this stack is running. Try again once its run has ended."
	case 1:
		return "Job " + jobs[0] + " is running. Try again once its run has ended."
	default:
		return "Jobs " + strings.Join(jobs, ", ") + " are running. Try again once their runs have ended."
	}
}

// JobNames are the jobs that are in the way, each once.
func (e *HeldError) JobNames() []string {
	var out []string
	for _, r := range e.Runs {
		if !slices.Contains(out, r.Job) {
			out = append(out, r.Job)
		}
	}
	return out
}

// Unwrap makes it a refusal of Dill's that sent nothing, under Dill's word.
func (e *HeldError) Unwrap() []error {
	reason := string(e.Reason())
	refused := &Refused{Refusal: &agentapi.Refusal{Reason: reason, Detail: e.Error()}}
	return []error{Named(reason, refused), &NotSent{e.Error()}}
}

// JobsDeclined is the refusal of a request Dill declined over a run that its
// plan did not have, or nil.
func (r *Record) JobsDeclined() *HeldError {
	if r == nil || r.Outcome != OutcomeDeclined || r.Reason != host.ReasonJobRunning {
		return nil
	}
	return &HeldError{Runs: r.Held}
}

// HeldBy is the refusal err is, or that the sent request of out ended with, of
// a request that runs of jobs or a "not now" held up.
func HeldBy(out AutomateResult, err error) *HeldError {
	if held := (*HeldError)(nil); errors.As(err, &held) {
		return held
	}
	// A job's own start is declined while it runs, which holds nothing up.
	if out.Sent && out.Record != nil && !IsJob(out.Record.ActionName()) {
		return cmp.Or(out.Record.JobsDeclined(), out.Record.NotNowDeclined())
	}
	return nil
}

// CurrentRuns asks the host for the runs of stack's jobs that have not ended, by
// ID. An answer that cannot be told is an error.
func CurrentRuns(ctx context.Context, c agentapi.HostServiceClient, stack string) (map[string]HeldRun, map[string]bool, error) {
	ctx, cancel := context.WithTimeout(ctx, PlanAnswerTimeout)
	defer cancel()
	resp, err := c.ListJobs(ctx, &agentapi.ListJobsRequest{Stack: stack})
	switch {
	case err != nil:
		return nil, nil, err
	case resp.GetRefusal() != nil:
		return nil, nil, &Refused{Refusal: resp.GetRefusal()}
	case resp.GetJobs() == nil:
		return nil, nil, errors.New("the host's answer has no jobs")
	}
	// A list that is not of a deploy still has every run that has not ended.
	// all has every run that has not ended, holding only those a request does
	// not stop by itself.
	holding, all := map[string]HeldRun{}, map[string]bool{}
	for _, job := range resp.GetJobs().GetItems() {
		run := job.GetCurrent()
		if run.GetId() == "" {
			continue
		}
		all[run.GetId()] = true
		if job.GetOnDeploy() == agentapi.JobOnDeploy_JOB_ON_DEPLOY_RESTART {
			continue
		}
		h := heldRun(run.GetId(), job.GetName(), job.GetOnDeploy())
		if run.GetStarted() != nil {
			h.Started = run.GetStarted().AsTime()
		}
		h.Usual = job.GetUsual().AsDuration()
		holding[h.ID] = h
	}
	return holding, all, nil
}

type agreedKey struct{}

// AgreedToStop carries the IDs of the runs a person agreed to stop with their
// request, to the Apply it leads to. Nothing that works by itself calls it.
func AgreedToStop(ctx context.Context, ids []string) context.Context {
	return context.WithValue(ctx, agreedKey{}, ids)
}

// agreedTo is stop, or what ctx carries where stop says nothing.
func agreedTo(ctx context.Context, stop []string) []string {
	if ids, ok := ctx.Value(agreedKey{}).([]string); ok && stop == nil {
		return ids
	}
	return stop
}

// jobsInTheWay refuses, before anything is sent, a request Dill would certainly
// decline: one with a run that is never stopped, or that nobody agreed to stop.
// A run of the plan that the host says has ended holds nothing up, and one it
// cannot answer for still does.
func (s *Service) jobsInTheWay(ctx context.Context, rec *Record, plan *agentapi.DeployPlan, stop []string) error {
	listed := map[string]bool{}
	for _, r := range plan.GetRuns() {
		listed[r.GetRun()] = true
	}
	if slices.ContainsFunc(stop, func(id string) bool { return !listed[id] }) {
		return &HeldError{Runs: planHolds(plan), Gone: true}
	}
	held := slices.DeleteFunc(planHolds(plan), func(h HeldRun) bool { return h.CanStop() && slices.Contains(stop, h.ID) })
	if len(held) == 0 {
		return nil
	}
	if client, err := s.Dir.Client(rec.Host); err == nil {
		if _, current, err := CurrentRuns(ctx, client, rec.Stack); err == nil {
			held = slices.DeleteFunc(held, func(h HeldRun) bool { return !current[h.ID] })
		}
	}
	if len(held) == 0 {
		return nil
	}
	return &HeldError{Runs: held}
}

// runsNow are the runs that would hold a request up now, for one Dill declined
// over a run that came after its plan. None when the host cannot say.
func runsNow(ctx context.Context, c agentapi.HostServiceClient, stack string) []HeldRun {
	holding, _, err := CurrentRuns(ctx, c, stack)
	if err != nil {
		return nil
	}
	var out []HeldRun
	for _, h := range holding {
		out = append(out, h)
	}
	slices.SortFunc(out, func(a, b HeldRun) int { return strings.Compare(a.ID, b.ID) })
	return out
}
