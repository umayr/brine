package host

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"path/filepath"
	"slices"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// Which runs of jobs a request is in the way of. What a run uses and what the
// request touches are read from the engine, so that a recipe which has moved on
// says nothing of containers that have not.

// chains are the runs that have not ended, each with those that follow it, the
// current one first, in the order of their jobs' names.
func (f *jobFile) chains() [][]jobRunEntry {
	open, followed := map[string]jobRunEntry{}, map[string]bool{}
	for _, job := range slices.Sorted(maps.Keys(f.Jobs)) {
		for _, run := range f.Jobs[job].Runs {
			if !run.State.Ended() {
				open[run.ID], followed[run.Next] = run, true
			}
		}
	}
	var out [][]jobRunEntry
	for _, job := range slices.Sorted(maps.Keys(f.Jobs)) {
		for _, run := range f.Jobs[job].Runs {
			if run.State.Ended() || followed[run.ID] {
				continue
			}
			var chain []jobRunEntry
			for next, ok := run, true; ok; next, ok = open[next.Next] {
				chain = append(chain, next)
				delete(open, next.ID)
			}
			out = append(out, chain)
		}
	}
	return out
}

// follows is whether the run comes after another of its chain. That one may have
// ended, and its work would be done again.
func (f *jobFile) follows(id string) bool {
	for _, notes := range f.Jobs {
		if slices.ContainsFunc(notes.Runs, func(r jobRunEntry) bool { return r.Next == id }) {
			return true
		}
	}
	return false
}

// touched is what a request does that a run can be in the way of.
type touched struct {
	all        bool // every run of the stack is in the way
	containers []takenDown
	storage    []Resource // networks and volumes that are removed or recreated
	files      []hostPath // shipped files and folders that are written or removed
	hooked     map[string]bool
}

// takenDown is a container that the request replaces, stops, restarts, removes,
// takes over or puts data back into. One without a service is a job's.
type takenDown struct {
	resource Resource
	mounts   []config.VolumeMount
}

type hostPath struct {
	resource Resource
	path     string
}

// runUse is what a run's container uses. The zero value is one that is gone.
type runUse struct {
	container string
	needs     []jobNeed
	mounts    []config.VolumeMount
	networks  []string
}

// runsInWay lists the chains of runs that what is planned is in the way of. cfg
// is nil without a recipe, and bindRoot is where the files of the plan are.
// Without a run that has not ended the engine is not asked.
func (h *Host) runsInWay(ctx context.Context, engine orchestrator.Engine, engineID, stack string, plan Plan, cfg *config.DillConfig, bindRoot string) ([]PlanRun, error) {
	file, err := h.readJobs(engineID, stack)
	if err != nil {
		return nil, err
	}
	chains := file.chains()
	if len(chains) == 0 {
		return nil, nil
	}
	does, err := touches(ctx, engine, stack, plan, cfg, bindRoot)
	if err != nil {
		return nil, err
	}
	var out []PlanRun
	for _, chain := range chains {
		first := chain[0]
		found := PlanRun{Run: first.ID, Job: first.Job, State: first.State, Started: first.Started,
			Usual:    file.Jobs[first.Job].usual(),
			OnDeploy: JobRestart, Unstarted: !file.follows(first.ID), Named: chain[len(chain)-1].Job}
		for _, run := range chain {
			use, started, err := lookAtRun(ctx, engine, run, len(does.storage) > 0)
			if err != nil {
				return nil, err
			}
			found.Unstarted = found.Unstarted && !started
			found.OnDeploy = stricter(found.OnDeploy, run.OnDeploy)
			found.About = append(found.About, does.inWay(run.Job, use)...)
		}
		if len(found.About) == 0 && !does.all {
			continue
		}
		slices.SortFunc(found.About, func(a, b Resource) int {
			return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Service, b.Service))
		})
		found.About = slices.Compact(found.About)
		out = append(out, found)
	}
	return out, nil
}

// planRuns puts the runs in the way into a plan, and who will be asked.
func (h *Host) planRuns(ctx context.Context, engine orchestrator.Engine, engineID, stack string, plan *Plan, cfg *config.DillConfig, bindRoot string) (err error) {
	// First: a run of a job that a hook of these runs is in the way too.
	if err = planHooks(ctx, engine, stack, plan, cfg, bindRoot); err != nil {
		return err
	}
	if plan.Runs, err = h.runsInWay(ctx, engine, engineID, stack, *plan, cfg, bindRoot); err != nil {
		return err
	}
	return planAsks(ctx, engine, stack, plan, cfg, bindRoot)
}

// lookAtRun reads what the run's container uses, and whether the run has
// started. What the engine does not say is an error.
func lookAtRun(ctx context.Context, engine orchestrator.Engine, run jobRunEntry, networks bool) (runUse, bool, error) {
	started := run.Attempt > 0 || run.State == JobRunRunning
	if run.Starting && !started {
		state, err := engine.InspectJob(ctx, run.Container)
		switch {
		case errors.Is(err, orchestrator.ErrNotFound):
			started = true // it may have run
		case err != nil:
			return runUse{}, false, err
		default:
			started = !run.unstarted(state)
		}
	}
	live, err := engine.InspectConfig(ctx, run.Container)
	switch {
	case errors.Is(err, orchestrator.ErrNotFound):
		return runUse{}, started, nil
	case err != nil:
		return runUse{}, false, err
	case !live.MountsKnown || networks && !live.NetworksKnown:
		return runUse{}, false, errors.New("the engine does not say what the container of job " + run.Job + " uses")
	}
	return runUse{container: live.InspectedName, needs: run.Needs, mounts: live.Volumes, networks: live.Networks}, started, nil
}

// touches reads what the plan does to what is there now. Creating or starting
// something that does not run holds nothing back.
func touches(ctx context.Context, engine orchestrator.Engine, stack string, plan Plan, cfg *config.DillConfig, bindRoot string) (touched, error) {
	out := touched{all: plan.Action == Remove || plan.Action == Teardown, hooked: map[string]bool{}}
	// container adds one the request takes down. planned are the mounts to go
	// by for one that is not there, which only a restore writes to.
	container := func(res Resource, restart bool, planned []config.VolumeMount) error {
		live, err := engine.InspectConfig(ctx, res.Name)
		switch {
		case errors.Is(err, orchestrator.ErrNotFound):
			live = nil
		case err != nil:
			return err
		}
		if live != nil {
			if !live.MountsKnown {
				return errors.New("the engine does not say what " + res.Name + " mounts")
			}
			planned = live.Volumes
			res.Service = cmp.Or(res.Service, live.SystemLabels["dill.service"])
		}
		if restart {
			// Restarting one that does not run is starting it.
			if live == nil {
				return nil
			}
			status, err := engine.ServiceStatus(ctx, res.Name)
			switch {
			case errors.Is(err, orchestrator.ErrNotFound):
				return nil
			case err != nil:
				return err
			case status == nil || status.State == "":
				return errors.New("the engine gave no state of " + res.Name)
			case status.State != "paused" && stopped(liveState{State: status.State, Live: live}):
				return nil
			}
		}
		out.containers = append(out.containers, takenDown{res, planned})
		return nil
	}
	for _, change := range plan.Changes {
		res, verb := change.Resource, change.Verb
		switch res.Kind {
		case Container:
			switch verb {
			case VerbRecreate, VerbStop, VerbRestart, VerbRemove, VerbTakeOver:
				if err := container(res, verb == VerbRestart, nil); err != nil {
					return out, err
				}
			}
		case Network, Volume:
			if verb == VerbRecreate || verb == VerbRemove {
				out.storage = append(out.storage, res)
			}
		case File, Folder:
			switch verb {
			case VerbCreate, VerbUpdate, VerbRemove, VerbRestore:
				out.files = append(out.files, hostPath{res, filepath.Join(bindRoot, filepath.FromSlash(res.Name))})
			}
		}
	}
	if cfg == nil {
		return out, nil
	}
	var hooks []string
	for _, hook := range plan.Hooks {
		if !hook.Manual {
			hooks = append(hooks, hook.Job)
		}
	}
	for _, job := range jobChain(cfg, hooks) {
		out.hooked[job] = true
	}
	for _, step := range plan.Snapshots {
		if step.Action != SnapshotRestore {
			continue
		}
		service := cfg.Services[step.Service]
		volumes, err := service.NormalizedVolumes()
		if err != nil {
			return out, err
		}
		for i := range volumes {
			volumes[i].Source = volumes[i].EngineName(stack)
		}
		res := Resource{Kind: Container, Name: service.EffectiveContainerName(stack, step.Service), Service: step.Service}
		if err := container(res, false, volumes); err != nil {
			return out, err
		}
		for _, name := range step.Stops {
			if err := container(Resource{Kind: Container, Name: name}, false, nil); err != nil {
				return out, err
			}
		}
	}
	return out, nil
}

// inWay is what of the request a run of the job, which uses this, is in the way
// of.
func (t touched) inWay(job string, use runUse) []Resource {
	var out []Resource
	own := false
	for _, c := range t.containers {
		mine := use.container != "" && c.resource.Name == use.container
		own = own || mine
		if mine || c.resource.Service != "" && (use.needsService(c.resource) || sharesData(use.mounts, c.mounts)) {
			out = append(out, c.resource)
		}
	}
	for _, r := range t.storage {
		if r.Kind == Network && slices.Contains(use.networks, r.Name) ||
			r.Kind == Volume && slices.ContainsFunc(use.mounts, func(m config.VolumeMount) bool { return m.Type == "volume" && m.Source == r.Name }) {
			out = append(out, r)
		}
	}
	for _, f := range t.files {
		if slices.ContainsFunc(use.mounts, func(m config.VolumeMount) bool { return m.Type == "bind" && nested(m.Source, f.path) }) {
			out = append(out, f.resource)
		}
	}
	if t.hooked[job] {
		out = append(out, Resource{Kind: JobRun, Name: job})
	}
	// Its own container goes with the whole stack.
	if t.all && !own && use.container != "" {
		out = append(out, Resource{Kind: Container, Name: use.container})
	}
	return out
}

func (u runUse) needsService(c Resource) bool {
	return slices.ContainsFunc(u.needs, func(n jobNeed) bool { return n.Service == c.Service || n.Container == c.Name })
}

// sharesData is whether two containers have a volume or folder in common that
// at least one of them can write.
func sharesData(a, b []config.VolumeMount) bool {
	for _, x := range a {
		for _, y := range b {
			if x.ReadOnly && y.ReadOnly || x.Type != y.Type || x.Source == "" {
				continue
			}
			if x.Type == "volume" && x.Source == y.Source || x.Type == "bind" && nested(x.Source, y.Source) {
				return true
			}
		}
	}
	return false
}

// nested is whether one path is the other or inside it, both cleaned.
func nested(a, b string) bool {
	_, under := within(a, b)
	_, over := within(b, a)
	return under || over
}

// stricter is the one of the two that lets a deployment do less. A value this
// version does not know allows nothing, as JobWait.
func stricter(a, b JobOnDeploy) JobOnDeploy {
	order := []JobOnDeploy{JobRestart, JobAsk, JobWait}
	rank := func(d JobOnDeploy) int {
		if i := slices.Index(order, cmp.Or(d, JobAsk)); i >= 0 {
			return i
		}
		return len(order) - 1
	}
	return order[max(rank(a), rank(b))]
}
