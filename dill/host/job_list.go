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
	// Saves are the services with a snapshot block, by name. What an earlier
	// release recorded has none.
	Saves map[string]deployedSave `json:"saves,omitempty"`
}

type deployedSave struct {
	Schedule     JobSchedule `json:"schedule,omitzero"`
	WhileRunning bool        `json:"whileRunning,omitempty"`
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
// jobs and saves: an up those of its recipe, and what takes the whole stack away
// none.
// The caller holds the stack's lock. Failing to is logged and fails nothing:
// the deployment is done.
func (a *applyRun) noteDeployedJobs(ctx context.Context) {
	r := a.req.Request
	var deployed *deployedJobs
	switch {
	case r.Action == Up && a.ev != nil:
		deployed = &deployedJobs{Request: a.req.RequestID, At: time.Now().UTC(), Jobs: a.h.jobsOf(a.ev.cfg), Saves: savesOf(a.ev.cfg)}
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
		// One that runs in a service is no job to list or to start.
		if job.RunIn != "" {
			continue
		}
		noted := deployedJob{Manual: job.Manual(), OnDeploy: cmp.Or(JobOnDeploy(job.OnDeploy), JobAsk), Recipe: h.state.Sign(marshal(job))}
		if job.Timeout != nil {
			noted.Timeout = time.Duration(*job.Timeout) * time.Second
		}
		noted.Schedule = scheduleOf(job.Schedule)
		out[name] = noted
	}
	return out
}

// scheduleOf is the zero one for none.
func scheduleOf(s *config.Schedule) JobSchedule {
	if s == nil {
		return JobSchedule{}
	}
	return JobSchedule{Every: s.Period(), At: s.At, Day: s.Day, Zone: s.Zone}
}

func savesOf(cfg *config.DillConfig) map[string]deployedSave {
	out := map[string]deployedSave{}
	for _, name := range cfg.SnapshotServices() {
		s := cfg.Services[name].Snapshot
		out[name] = deployedSave{Schedule: scheduleOf(s.Schedule), WhileRunning: s.WhileRunning()}
	}
	return out
}

// planSaveSchedules are the schedules of cfg's saves that are not as the last up
// noted them, in the order of their services. Nothing else of a save counts.
func planSaveSchedules(cfg *config.DillConfig, deployed *deployedJobs) []PlanSaveSchedule {
	var before map[string]deployedSave
	if deployed != nil {
		before = deployed.Saves
	}
	now := savesOf(cfg)
	names := slices.AppendSeq(slices.Collect(maps.Keys(now)), maps.Keys(before))
	slices.Sort(names)
	var out []PlanSaveSchedule
	for _, name := range slices.Compact(names) {
		was, is := before[name].Schedule, now[name].Schedule
		switch {
		case was == is:
		case was == JobSchedule{}:
			out = append(out, PlanSaveSchedule{name, JobAdded})
		case is == JobSchedule{}:
			out = append(out, PlanSaveSchedule{name, JobRemoved})
		default:
			out = append(out, PlanSaveSchedule{name, JobChanged})
		}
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
	// Saves are the services of the last up that have a snapshot block, in the
	// order of their names. An up that an earlier release recorded has none.
	Saves []DeployedSave
}

// DeployedSave is a service with a snapshot block as it was last deployed.
type DeployedSave struct {
	Service string
	// Schedule is when Brine saves its data. Dill saves nothing at its times.
	Schedule JobSchedule
	// WhileRunning means the service is not stopped for a save.
	WhileRunning bool
}

// Jobs lists the jobs of a stack on this host's engine with what is kept of
// their runs, and the saves of the last up. It reads the records, evaluates no
// recipe and changes nothing.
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
		for _, name := range slices.Sorted(maps.Keys(file.Deployed.Saves)) {
			save := file.Deployed.Saves[name]
			out.Saves = append(out.Saves, DeployedSave{Service: name, Schedule: save.Schedule, WhileRunning: save.WhileRunning})
		}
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
