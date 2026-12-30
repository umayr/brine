package host

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	logger "github.com/umayr/brine/dill/internal/log"
)

// What jobs a stack has is noted when it is deployed, so that listing them
// takes no recipe.

// deployedJobs are the jobs of the recipe of the last up that succeeded.
type deployedJobs struct {
	Request string                 `json:"request"`
	At      time.Time              `json:"at"`
	Jobs    map[string]deployedJob `json:"jobs"`
}

type deployedJob struct {
	Manual   bool          `json:"manual,omitempty"`
	OnDeploy JobOnDeploy   `json:"onDeploy"`
	Timeout  time.Duration `json:"timeout,omitempty"`
	Schedule JobSchedule   `json:"schedule,omitzero"`
	// Recipe is a keyed hash of all that the recipe says of the job, so that no
	// value of its environment can be guessed from it.
	Recipe string `json:"recipe,omitempty"`
}

// noteDeployedJobs records what a request that succeeded leaves of the stack's
// jobs: an up those of its recipe, and what takes the whole stack away none.
// The caller holds the stack's lock. Failing to is logged and fails nothing:
// the deployment is done.
func (a *applyRun) noteDeployedJobs(ctx context.Context) {
	r := a.req.Request
	var deployed *deployedJobs
	switch {
	case r.Action == Up && a.ev != nil:
		deployed = &deployedJobs{Request: a.req.RequestID, At: time.Now().UTC(), Jobs: a.h.jobsOf(a.ev.cfg)}
	case (r.Action == Down || r.Action == Remove || r.Action == Teardown) && len(r.Services) == 0:
	default:
		return
	}
	err := a.h.changeJobs(context.WithoutCancel(ctx), a.engineID, a.stack, func(f *jobFile) error {
		if deployed == nil && f.Deployed == nil {
			return errUnchanged
		}
		f.Deployed = deployed
		return nil
	})
	if err != nil {
		logger.Warn("what jobs the stack has could not be recorded", "id", a.req.RequestID, "stack", a.stack, "err", err)
	}
}

func (h *Host) jobsOf(cfg *config.DillConfig) map[string]deployedJob {
	out := map[string]deployedJob{}
	for name, job := range cfg.Jobs {
		noted := deployedJob{Manual: job.Manual(), OnDeploy: cmp.Or(JobOnDeploy(job.OnDeploy), JobAsk), Recipe: h.state.Sign(marshal(job))}
		if job.Timeout != nil {
			noted.Timeout = time.Duration(*job.Timeout) * time.Second
		}
		if s := job.Schedule; s != nil {
			noted.Schedule = JobSchedule{Every: s.Period(), At: s.At, Day: s.Day, Zone: s.Zone}
		}
		out[name] = noted
	}
	return out
}

// planJobs are the jobs of cfg that are not as the last up noted them.
func (h *Host) planJobs(cfg *config.DillConfig, deployed *deployedJobs) []PlanJob {
	var before map[string]deployedJob
	if deployed != nil {
		before = deployed.Jobs
	}
	var out []PlanJob
	now := h.jobsOf(cfg)
	for name, job := range now {
		if was, ok := before[name]; !ok {
			out = append(out, PlanJob{name, JobAdded})
		} else if was != job {
			out = append(out, PlanJob{name, JobChanged})
		}
	}
	for name := range before {
		if _, ok := now[name]; !ok {
			out = append(out, PlanJob{name, JobRemoved})
		}
	}
	slices.SortFunc(out, func(a, b PlanJob) int { return cmp.Compare(a.Job, b.Job) })
	return out
}

// JobList is the jobs of a stack on this host.
type JobList struct {
	// Known is false when no up is recorded, as before the first one and after a
	// down: the stack may have jobs, and Jobs has only those with a run that has
	// not ended.
	Known bool
	// Jobs are those of the last up, and those no longer among them that have a
	// run which has not ended, in the order of their names.
	Jobs []JobStatus
}

// Jobs lists the jobs of a stack on this host's engine with what is kept of
// their runs. It reads the records, evaluates no recipe and changes nothing.
func (h *Host) Jobs(ctx context.Context, stack string) (JobList, error) {
	engineID, err := h.engineNow(ctx)
	if err != nil {
		return JobList{}, err
	}
	file, err := h.readJobs(engineID, stack)
	if err != nil {
		return JobList{}, err
	}
	out := JobList{Known: file.Deployed != nil}
	var deployed map[string]deployedJob
	if out.Known {
		deployed = file.Deployed.Jobs
	}
	names := slices.Collect(maps.Keys(deployed))
	for name, notes := range file.Jobs {
		if _, ok := deployed[name]; !ok && notes.current() != nil {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		notes := file.Jobs[name]
		job, ok := deployed[name]
		status := JobStatus{Name: name, Manual: job.Manual, OnDeploy: job.OnDeploy, Timeout: job.Timeout, Schedule: job.Schedule}
		if !ok {
			// Only what the run was started with is known of it.
			run := file.entry(name, notes.current().ID)
			status.OnDeploy, status.Timeout = cmp.Or(run.OnDeploy, JobAsk), run.Timeout
			status.Removed = out.Known
		}
		out.Jobs = append(out.Jobs, notes.status(status))
	}
	return out, nil
}
