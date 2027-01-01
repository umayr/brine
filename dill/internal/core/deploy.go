package core

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/dag"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/plan"
	"golang.org/x/sync/errgroup"
)

// DeployEngine is the engine capability used by ordinary deployment.
// Its methods must honor each operation's context, including cleanup contexts.
type DeployEngine = orchestrator.Engine
type PullSink = dag.PullSink

var ErrSecretDeployUnsupported = errors.New("file-secret deployment is unsupported by core")

// DeployOptions is what a deployment is asked. Only Stack and Open are needed:
// the zero value of the rest behaves as dill up does.
type DeployOptions struct {
	Stack string
	// Timeout is for reaching readiness, and for each step before the first
	// change. Pulls and restores have limits of their own.
	Timeout time.Duration
	// Open returns an engine owned by Deploy, which closes it.
	Open func(context.Context, *Config) (DeployEngine, error)
	// Wrap replaces the engine the deployment acts through, after privilege has
	// been authorized on the one Open returned, which Deploy still closes.
	Wrap            func(DeployEngine) DeployEngine
	AllowPrivileged bool
	DryRun          bool // ends once Planned was called
	// RecoverPanics returns a panic in a goroutine Deploy starts as a
	// [dag.PanicError].
	RecoverPanics bool

	Selection
	Replacement
	SavedData
	Observer

	// Ask has the canStop jobs asked before a running container is replaced or
	// restarted, before the pulls and again before the first change. A no ends
	// the deployment unchanged, as a [*NotNowError]. A caller that asks for
	// itself leaves it false.
	Ask bool
	// StopAnyway names services whose failed beforeStop job stops nothing.
	StopAnyway []string
	// Hidden is what is left out of what such a job says.
	Hidden Hiding
}

// Selection is which services a deployment is about.
type Selection struct {
	Services []string // with what they need; none is the whole stack
	NoDeps   bool     // without what they need
	NoPrune  bool     // keeps the containers of services the recipe no longer has
}

// Replacement is how the containers of the services are replaced.
type Replacement struct {
	PullPolicy    string // in place of the recipe's
	ForceRecreate bool
	// Restart names services to restart for the reason given, when they exist and
	// would otherwise be left as they are. A caller that changed a file a service
	// binds uses it. A service that is created or replaced is not restarted too.
	// With Rollback they are replaced instead, so that they can be put back.
	Restart map[string]string
	// Rollback keeps each container the deployment replaces until everything is
	// ready, and puts them back if it is not, or if the caller's context ends.
	// Without it, the containers a failed or cancelled deployment created stay
	// as they are; only one whose start the engine refused is removed, unless it
	// carries volumes. It restores containers, not data.
	// Deploy refuses it, unchanged, where that is not enough: with removals, a
	// shared network namespace, or jobs. See [RolledBackError] and
	// [RollbackError].
	Rollback bool
	// TakeOver are containers Dill did not make whose services this deployment
	// creates in their place, in the order they started. They are stopped and
	// renamed once everything is checked, kept when it succeeds and put back
	// when it does not. It implies Rollback.
	TakeOver []Taken
	// Made are the containers that creates, as recorded before it began.
	Made []Made
}

// SavedData is what a deployment does with the data of services that declare a
// snapshot.
type SavedData struct {
	// Snapshots records the saves. Without it, an update that needs one is
	// refused with [ErrSnapshotRequired].
	Snapshots SnapshotRecorder
	// SkipSnapshots names services that are replaced without their save.
	SkipSnapshots []string
	// RequestID, when set, is noted on what a save leaves behind.
	RequestID string
	// Restore puts snapshots back: each service is stopped with what depends on
	// it, restored once and created again. It needs Restores and Snapshots, and
	// is refused with Rollback or NoDeps.
	//
	// For a service marked by an earlier restore, the caller must first prove
	// that restore's command has stopped. Deploy cannot: the mark names the
	// first run only. It stops a leftover snapshot container, and nothing else.
	Restore  map[string]Restore
	Restores RestoreRecorder
}

// Observer is what the caller is told on the way, and asked. Any of it can be
// nil. The functions must be safe for concurrent use.
type Observer struct {
	Progress func(service, status string)
	PullSink func(service string) PullSink // nil discards what pulls say
	// Gate sees the plan as it stands before any pull. An error ends the
	// deployment with nothing pulled or changed. A dry run does not call it.
	Gate func(context.Context, *Plan) error
	// Planned sees the plan that is carried out.
	Planned func(*Plan)
	// BeforeChange is called once, after every pull and check, immediately
	// before the first change to the engine's stack, probes included. An error
	// ends the deployment unchanged. With it set, images are pulled and checked
	// before leftover probes are removed.
	BeforeChange func(context.Context) error
	// Checked is told how each check job that was to run ended.
	Checked func(job string, result CheckResult, err error)
	// Undo is called when a deployment with Rollback has failed, before a
	// previous container is started again. A caller that changed files for the
	// new containers puts the previous ones back in it. An error leaves the
	// previous containers set aside, as a [RollbackError].
	Undo func(context.Context) error
	// Step is called at each point of a restore, for tests.
	Step func(string)
	// Hook is told of each beforeStop and afterStart job, as [Around.Begin].
	Hook func(HookRun) (func(HookEnd), error)
}

// TeardownError is a failed removal, before a rollback, of containers a failed
// deployment created.
type TeardownError = dag.TeardownError

// Deploy performs ordinary, unqualified deployment, including ownership checks,
// orphan preflight, pulls and replan, and dependency-ordered execution. cfg must
// be normalized as documented on Config. The caller owns cfg and must not mutate
// it concurrently. Deploy copies service structs before changing pull policies.
// A returned error may follow successful mutations; no transactional rollback is
// promised. The caller must authorize the endpoint and coordinate operations.
// This API has no Brine known-secret records, downgrade guards, authorization or
// coordination; callers must enforce those policies independently. It must not
// be used for checked/qualified operations or wired into a service as a bypass.
func Deploy(ctx context.Context, cfg *Config, o DeployOptions) error {
	if ctx == nil || cfg == nil {
		return errors.New("context and config are required")
	}
	o.Rollback = o.Rollback || len(o.TakeOver) > 0
	d := &deployment{DeployOptions: o, cfg: cfg}
	if err := d.validate(); err != nil {
		return err
	}
	if err := d.selectServices(); err != nil {
		return err
	}
	if err := d.open(ctx); err != nil {
		return err
	}
	defer d.opened.Close()
	phases := []func(context.Context) error{d.authorize, d.review, d.pull, d.decide}
	if d.DryRun {
		phases = append(phases, func(ctx context.Context) error { // refuses what up would
			return d.reading(ctx, d.prepareNamespaceReplacement)
		})
	} else {
		phases = append(phases,
			d.preflight, d.observe, // the last that can refuse with the stack untouched
			d.takeAway, d.apply, d.forgetJobs)
	}
	for _, phase := range phases {
		if err := phase(ctx); err != nil {
			return err
		}
	}
	return nil
}

// deployment is one call of Deploy. Its methods are the phases, in the order
// Deploy has them.
type deployment struct {
	DeployOptions
	cfg      *Config                    // the caller's, which stays as it is
	own      *Config                    // a copy, which does not
	selected map[string]*config.Service // copies too
	graph    *dag.Graph

	opened DeployEngine // as Open returned it
	engine DeployEngine // the one it acts through
	run    dag.Options

	computed *plan.Plan        // of the whole stack
	plan     *plan.Plan        // what this deployment does of it
	changes  map[string]string // service to its hooks' change: create or replace
	jobs     *jobRun
	saves    *snapshotRun
	asker    *Asker // nil asks nothing
	orphans  *orchestrator.RemovalIntent
	// consumers are removed before the owner of their network is replaced or
	// pruned; detachEarly says that one of those owners is an orphan.
	consumers   *orchestrator.RemovalIntent
	detachEarly bool
	orphanOrder *dag.RemovalOrder // of the orphans that use one another's network
	clock       *dag.Clock        // of apply

	mu      sync.Mutex
	created []string // services
	started []string // those with an afterStart hook that the graph started
}

func (d *deployment) validate() error {
	if config.RejectUnresolvedSecretDelivery(d.cfg) != nil {
		return ErrSecretDeployUnsupported
	}
	if d.Stack == "" || d.Open == nil {
		return errors.New("stack and engine opener are required")
	}
	if !slices.Contains([]string{"", "always", "missing", "never"}, d.PullPolicy) {
		return fmt.Errorf("unknown pull policy %q", d.PullPolicy)
	}
	if len(d.Restore) > 0 && (d.Rollback || d.NoDeps) {
		return errors.New("a restore cannot be rolled back and takes what depends on the service with it")
	}
	if err := config.ValidateRuntime(d.cfg); err != nil {
		return err
	}
	return config.ValidateNames(d.cfg, d.Stack)
}

// selectServices settles which services this is about, and copies them all, so
// that overrides and pull downgrades never reach the caller.
func (d *deployment) selectServices() error {
	own := *d.cfg
	own.Services = make(map[string]*config.Service, len(d.cfg.Services))
	for name, s := range d.cfg.Services {
		cp := *s
		digest, err := config.DownHookDigest(d.cfg, name)
		if err != nil {
			return err
		}
		cp.DownHookDigest = digest
		own.Services[name] = &cp
	}
	if err := config.HoldStorage(&own); err != nil {
		return err
	}
	d.own, d.selected = &own, map[string]*config.Service{}
	if len(d.Services) == 0 {
		maps.Copy(d.selected, own.Services)
	}
	for _, name := range d.Services {
		if err := d.add(name); err != nil {
			return err
		}
	}
	if d.NoDeps && len(d.Services) > 0 {
		for name, s := range d.selected {
			if len(s.Policies) > 0 {
				return fmt.Errorf("service %q: --no-deps cannot override dependency policies", name)
			}
			cp := *s
			cp.DependsOn = nil
			d.selected[name] = &cp
		}
	}
	if d.PullPolicy != "" {
		for _, s := range d.selected {
			s.PullPolicy = d.PullPolicy
		}
	}
	if err := orchestrator.ValidateCapabilities(d.cfg.Engine, d.selected); err != nil {
		return fmt.Errorf("capability preflight: %w", err)
	}
	if err := hookedCapabilities(d.cfg, d.selected); err != nil {
		return fmt.Errorf("capability preflight: %w", err)
	}
	for name, s := range d.selected {
		cp := *s
		cp.DependsOn = slices.Concat(s.DependsOn, hookPrerequisites(d.cfg, s.Hooks, "beforeUp"))
		d.selected[name] = &cp
	}
	var err error
	if d.graph, err = dag.Build(d.selected); err != nil {
		return fmt.Errorf("building dependency graph: %w", err)
	}
	return nil
}

// add selects a service with what its hooks and, unless NoDeps, it needs.
func (d *deployment) add(name string) error {
	s, ok := d.own.Services[name]
	if !ok {
		return fmt.Errorf("unknown service %q", name)
	}
	if d.selected[name] != nil {
		return nil
	}
	d.selected[name] = s
	// What a check needs is deployed too, though the service does not wait for it.
	needs := append(hookPrerequisites(d.cfg, s.Hooks, "beforeUp"), hookPrerequisites(d.cfg, s.Hooks, "check")...)
	if !d.NoDeps {
		for _, dep := range s.DependsOn {
			if d.cfg.Services[dep] != nil || !s.Policies[dep].Optional {
				needs = append(needs, dep)
			}
		}
	}
	for _, dep := range needs {
		if err := d.add(dep); err != nil {
			return err
		}
	}
	return nil
}

func (d *deployment) open(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	engine, err := d.Open(ctx, d.own)
	if err != nil {
		return fmt.Errorf("initialising engine: %w", err)
	}
	if engine == nil || (reflect.ValueOf(engine).Kind() == reflect.Pointer && reflect.ValueOf(engine).IsNil()) {
		return errors.New("initialising engine: nil engine")
	}
	d.opened, d.engine = engine, engine
	if d.Ask && !d.DryRun && len(d.cfg.Asked()) > 0 {
		d.asker = &Asker{Engine: engine, Stack: d.Stack, Config: d.cfg}
	}
	return nil
}

// authorize settles what containers are started with, and the engine that the
// rest acts through.
func (d *deployment) authorize(ctx context.Context) error {
	start := orchestrator.StartOptions{Files: d.cfg.Files}
	for _, svc := range d.selected {
		if !svc.RequiresPrivilege() {
			continue
		}
		if !d.AllowPrivileged {
			return fmt.Errorf("%s requires privileged authorization: %w", svc.PrivilegeReason(), orchestrator.ErrPrivilegeDenied)
		}
		var err error
		if start.Privilege, err = orchestrator.AuthorizePrivileged(ctx, d.opened); err != nil {
			return err
		}
		break
	}
	if d.Wrap != nil {
		d.engine = d.Wrap(d.opened)
	}
	d.run = dag.Options{Engine: d.engine, Stack: d.Stack, Timeout: d.Timeout, Start: start, Progress: d.Progress, PullSink: d.PullSink,
		RecoverPanics: d.RecoverPanics, Rollback: d.Rollback, Undo: d.Undo, TakeOver: d.TakeOver, Made: d.Made}
	return nil
}

// reading bounds a step before the first change: an engine that never answers
// would otherwise hold the caller, and its locks, until cancelled. An image
// pulled in it has its own limit (dag.Pull).
func (d *deployment) reading(ctx context.Context, f func(context.Context) error) error {
	if d.Timeout <= 0 {
		return f(ctx)
	}
	c, stop := dag.NewClock(ctx, d.Timeout)
	defer stop()
	return f(c)
}

func (d *deployment) compute(ctx context.Context) error {
	return d.reading(ctx, func(ctx context.Context) (err error) {
		engine := d.engine
		if len(d.TakeOver) > 0 {
			ids := map[string]bool{}
			for _, t := range d.TakeOver {
				ids[t.ID] = true
			}
			engine = orchestrator.Hiding{Engine: d.engine, IDs: ids}
		}
		d.computed, err = plan.Compute(ctx, d.own, engine, d.Stack)
		return err
	})
}

// review computes the plan as it stands before any pull, and has the caller see
// it. The orphans are those of this plan.
func (d *deployment) review(ctx context.Context) error {
	if err := d.reading(ctx, func(ctx context.Context) error { return orchestrator.CheckNotMoving(ctx, d.engine, d.Stack) }); err != nil {
		return err
	}
	if err := d.compute(ctx); err != nil {
		return fmt.Errorf("computing plan: %w", err)
	}
	d.orphans = &orchestrator.RemovalIntent{Stack: d.Stack}
	if d.prunes() {
		targets := []orchestrator.RemovalTarget{}
		for _, ch := range d.computed.Changes {
			if ch.Kind == plan.KindRemove {
				targets = append(targets, orchestrator.RemovalTarget{Name: ch.Service})
			}
		}
		if err := d.reading(ctx, func(ctx context.Context) (err error) {
			d.orphans, err = orchestrator.CaptureRemovalIntent(ctx, d.engine, d.Stack, targets)
			return err
		}); err != nil {
			return err
		}
	}
	if d.Gate == nil && d.asker == nil || d.DryRun {
		return nil
	}
	preview, err := d.planned(ctx)
	if err != nil {
		return err
	}
	if d.Gate != nil {
		if err := d.Gate(ctx, preview); err != nil {
			return err
		}
	}
	return d.ask(ctx, preview)
}

// ask asks about the containers that the plan replaces or restarts.
func (d *deployment) ask(ctx context.Context, p *plan.Plan) error {
	if d.asker == nil {
		return nil
	}
	return d.asker.Ask(ctx, d.takenDown(p))
}

// takenDown are the containers that the plan replaces, restarts or removes: who
// is asked, and whose beforeStop runs. One that is removed is a service's by its
// labels, as under a containerName that the recipe no longer gives.
func (d *deployment) takenDown(p *plan.Plan) []string {
	var containers []string
	for _, ch := range p.Changes {
		switch ch.Kind {
		case plan.KindRecreate, plan.KindRestart:
			containers = append(containers, d.cfg.Services[ch.Service].EffectiveContainerName(d.Stack, ch.Service))
		case plan.KindRemove:
			containers = append(containers, ch.Service) // the container's name
		}
	}
	return containers
}

func (d *deployment) around() *Around {
	return &Around{Engine: d.engine, Stack: d.Stack, Config: d.cfg, Anyway: d.StopAnyway, Hidden: d.Hidden, Limit: d.Timeout, Begin: d.Hook}
}

func (d *deployment) prunes() bool { return len(d.Services) == 0 && !d.NoPrune }

// requested is the computed plan with what this deployment asks applied to it.
func (d *deployment) requested() (*plan.Plan, error) {
	out := *d.computed
	out.Changes = slices.Clone(d.computed.Changes)
	chosen := map[string]bool{}
	for name := range d.selected {
		chosen[name] = true
	}
	for i := range out.Changes {
		ch := &out.Changes[i]
		ch.Diffs = slices.Clone(ch.Diffs)
		_, restore := d.Restore[ch.Service]
		if chosen[ch.Service] && d.ForceRecreate && ch.Kind == plan.KindNoop ||
			restore && (ch.Kind == plan.KindNoop || ch.Kind == plan.KindRestart) {
			ch.Kind = plan.KindRecreate
		}
		if reason, ok := d.Restart[ch.Service]; ok && chosen[ch.Service] && ch.Kind == plan.KindNoop {
			ch.Kind = plan.KindRestart
			if d.Rollback {
				// A restart cannot be put back. A replaced container can, and
				// reads again what the caller puts back for it.
				ch.Kind = plan.KindRecreate
			}
			ch.Diffs = append(ch.Diffs, plan.FieldDiff{Field: "reason", After: reason})
		}
	}
	if err := plan.PropagateReplacements(&out, d.cfg.Services, chosen); err != nil {
		return nil, err
	}
	restartSharers(&out, d.cfg.Services)
	all := out.Changes
	out.Changes = []plan.Change{} // never nil: a reviewer's digest covers how it is written
	for _, ch := range all {
		if ch.Kind == plan.KindRemove && d.prunes() || ch.Kind != plan.KindRemove && chosen[ch.Service] {
			out.Changes = append(out.Changes, ch)
		}
	}
	out.PopulateHooks(d.cfg)
	return &out, nil
}

// pull pulls what is always pulled, and computes the plan again.
func (d *deployment) pull(ctx context.Context) error {
	always := map[string]*config.Service{}
	for name, s := range d.selected {
		if s.PullPolicy == "always" {
			always[name] = s
		}
	}
	if d.DryRun || len(always) == 0 {
		return nil
	}
	if err := d.reading(ctx, func(ctx context.Context) error {
		group, ctx := errgroup.WithContext(ctx)
		for name, s := range always {
			group.Go(func() (err error) {
				if d.RecoverPanics {
					defer dag.Recover(name, &err)
				}
				if err := d.run.Pull(ctx, name, s); err != nil {
					return fmt.Errorf("service %q: pulling %s: %w", name, s.Image, err)
				}
				return nil
			})
		}
		return group.Wait()
	}); err != nil {
		return err
	}
	for _, s := range always {
		s.PullPolicy = "missing"
	}
	if err := d.compute(ctx); err != nil {
		return fmt.Errorf("computing plan after pull: %w", err)
	}
	return nil
}

// planned is what is requested, with the afterStart hooks of what it only
// starts. A reviewer is shown the same under the locks and before them.
func (d *deployment) planned(ctx context.Context) (*plan.Plan, error) {
	p, err := d.requested()
	if err != nil {
		return nil, err
	}
	return p, d.reading(ctx, func(ctx context.Context) error { return AddStarts(ctx, d.engine, d.Stack, d.cfg, p) })
}

// decide settles what is done.
func (d *deployment) decide(ctx context.Context) (err error) {
	if d.plan, err = d.planned(ctx); err != nil {
		return err
	}
	if d.Planned != nil {
		d.Planned(d.plan)
	}
	if d.Rollback {
		if err := checkRollback(d.cfg, d.plan); err != nil {
			return err
		}
	}
	d.run.Actions, d.changes = map[string]dag.Action{}, map[string]string{}
	for _, ch := range d.plan.Changes {
		if change := ch.Kind.HookChange(); change != "" {
			d.changes[ch.Service] = change
		}
		switch ch.Kind {
		case plan.KindRestart:
			d.run.Actions[ch.Service] = dag.ActionRestart
		case plan.KindCreate:
			d.run.Actions[ch.Service] = dag.ActionCreate
		case plan.KindRecreate:
			d.run.Actions[ch.Service] = dag.ActionRecreate
		case plan.KindNoop:
			d.run.Actions[ch.Service] = dag.ActionNoop
		}
	}
	// Jobs and saves run only for what is created or replaced.
	d.run.StackNetwork = len(d.changes) > 0 && d.cfg.UsesStackNetwork()
	return nil
}

// hookJobs are the jobs that the hooks of a phase run for a service, none if it
// is neither created nor replaced.
func (d *deployment) hookJobs(service, phase string) []string {
	return config.MatchedJobs(d.selected[service].Hooks, phase, d.changes[service])
}

// preflight refuses what cannot work while the stack is still untouched: it
// pulls every image that is needed, and has the engine try each container.
func (d *deployment) preflight(ctx context.Context) error {
	if err := d.reading(ctx, func(ctx context.Context) error {
		return plan.CheckPreparedImages(ctx, d.plan, d.selected, d.engine)
	}); err != nil {
		return err
	}
	var jobs []string
	for _, ch := range d.plan.Changes {
		if d.changes[ch.Service] != "" {
			jobs = slices.Concat(jobs, d.hookJobs(ch.Service, "beforeUp"), d.hookJobs(ch.Service, "check"), d.hookJobs(ch.Service, "afterUp"))
		}
	}
	var around []string // the jobs of beforeStop and afterStart
	for _, hook := range d.plan.Hooks {
		if hook.Phase == "beforeStop" || hook.Phase == "afterStart" {
			around = append(around, hook.Job)
		}
	}
	jobs = append(jobs, around...)
	d.jobs = &jobRun{cfg: d.cfg, engine: d.engine, stack: d.Stack}
	// Images first, with the other pulls; the probes with the services' probes,
	// once what a job binds has been put there.
	if err := d.reading(ctx, func(ctx context.Context) error {
		if err := d.jobs.preflight(ctx, jobs); err != nil {
			return err
		}
		if err := d.jobs.pullMounting(ctx, jobs); err != nil {
			return err
		}
		// These run between or after the changes: their images are here first.
		return d.jobs.pullJobs(ctx, slices.Concat(d.checks(), around))
	}); err != nil {
		return err
	}
	d.saves = &snapshotRun{engine: d.opened, stack: d.Stack, files: d.cfg.Files, recorder: d.Snapshots, request: d.RequestID, hooked: withAfterStart(d.cfg),
		restores: d.Restore, notes: d.Restores, step: d.Step}
	var snapshots []string // the services whose snapshot container may run
	if d.saves.recorder != nil {
		snapshots = append(d.saving(), d.restoring()...)
	}
	if err := d.reading(ctx, func(ctx context.Context) error { return d.saves.pull(ctx, d.selected, snapshots) }); err != nil {
		return err
	}
	d.run.AlsoProbe = func(ctx context.Context) error {
		if err := d.jobs.makeAddressedNetworks(ctx, jobs); err != nil {
			return err
		}
		if err := d.jobs.probeMounting(ctx, jobs); err != nil {
			return err
		}
		return d.saves.probe(ctx, d.selected, snapshots)
	}
	if d.BeforeChange != nil || d.asker != nil || d.cfg.HasHook("beforeStop") {
		d.run.BeforeChange = func(ctx context.Context) error {
			if d.BeforeChange != nil {
				if err := d.checkStorage(ctx, jobs, snapshots); err != nil {
					return err
				}
				// It asks, and runs beforeStop, for itself.
				return d.BeforeChange(ctx)
			}
			if err := d.ask(ctx, d.plan); err != nil {
				return err
			}
			return d.around().BeforeStop(ctx, d.takenDown(d.plan))
		}
	}
	return d.graph.Preflight(ctx, d.run)
}

// restoring are the services whose snapshot is put back, and saving the others
// whose replacement may need a save.
func (d *deployment) restoring() []string { return slices.Sorted(maps.Keys(d.Restore)) }
func (d *deployment) saving() []string {
	return slices.DeleteFunc(snapshotCandidates(d.selected, d.run.Actions, d.SkipSnapshots), func(name string) bool {
		_, restored := d.Restore[name]
		return restored
	})
}

// observe reads, with the images there, what the changes will act on.
func (d *deployment) observe(ctx context.Context) error {
	if err := d.reading(ctx, func(ctx context.Context) error {
		if err := d.saves.find(ctx, d.selected, d.run.Actions, d.saving()); err != nil {
			return err
		}
		return d.saves.findRestores(ctx, d.cfg, d.selected, d.restoring())
	}); err != nil {
		return err
	}
	// A service that saves below stops what was left behind; no other is
	// started beside it, whether or not it still has a snapshot block.
	var idle []string
	d.run.ObserveFirst = map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(d.run.Actions)) {
		d.run.ObserveFirst[name] = d.saves.needs[name] != nil
		if d.saves.needs[name] == nil && d.saves.restoring[name] == nil {
			idle = append(idle, name)
		}
	}
	return d.reading(ctx, func(ctx context.Context) (err error) {
		if err := orchestrator.CheckSnapshotIdle(ctx, d.opened, d.Stack, idle...); err != nil {
			return err
		}
		return d.prepareNamespaceReplacement(ctx)
	})
}

// removeOrphans removes what the recipe no longer has. One that stays ends the
// deployment, after the others.
func (d *deployment) removeOrphans(ctx context.Context) error {
	var errs []error
	for _, r := range d.orphans.Resources {
		// One whose consumer stayed stays too.
		if err := d.orphanOrder.Check(r.Service); err != nil {
			errs = append(errs, err)
			continue
		}
		if d.Progress != nil {
			d.Progress(strings.TrimPrefix(r.Name, d.Stack+"_"), "removing orphan")
		}
		err := dag.RemoveWhole(ctx, d.engine, d.orphans, r)
		if err != nil {
			d.orphanOrder.KeepPrerequisites(r.Service)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// detachConsumers saves and removes the services whose network's owner is
// replaced. apply sees through what is gone; what was stopped for its save and
// stays is started again.
func (d *deployment) detachConsumers(ctx context.Context) (err error) {
	defer func() {
		if err != nil {
			err = errors.Join(err, d.saves.restart(ctx))
		}
	}()
	// Their saves join it before the graph runs.
	if len(d.consumers.Resources) > 0 && d.run.StackNetwork {
		if err := d.reading(ctx, func(ctx context.Context) error { return d.engine.EnsureNetwork(ctx, d.Stack) }); err != nil {
			return fmt.Errorf("creating stack network: %w", err)
		}
	}
	// Before any of them goes: one that cannot be saved keeps its container.
	for _, r := range d.consumers.Resources {
		if err := d.reading(ctx, func(ctx context.Context) error { return d.saves.save(ctx, r.Service) }); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	detaching, done := dag.Outlast(ctx, 0)
	defer done()
	for _, r := range d.consumers.Resources {
		if err := dag.RemoveWhole(detaching, d.engine, d.consumers, r); err != nil {
			return fmt.Errorf("namespace detach incomplete; inspect retained services: %w", err)
		}
		d.run.Actions[r.Service] = dag.ActionCreate
		d.graph.Begun(r.Service)
	}
	return nil
}

// checks are the check jobs of what is created or replaced, in the order of the
// services' names and then of each service's list.
func (d *deployment) checks() []string {
	var jobs []string
	for _, name := range slices.Sorted(maps.Keys(d.changes)) {
		jobs = append(jobs, d.hookJobs(name, "check")...)
	}
	return jobs
}

// check runs the checks. The graph calls it once every service is ready, while
// the previous containers are still there to be put back.
func (d *deployment) check(ctx context.Context) error {
	run := jobRun{cfg: d.cfg, engine: d.engine, stack: d.Stack, checking: true, checked: d.Checked}
	return run.run(ctx, d.checks())
}

// apply changes the stack, and then runs the afterStart jobs of what that
// started, also when it failed: then their failure is only told.
func (d *deployment) apply(ctx context.Context) error {
	d.run.Started = func(name string) {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.started = append(d.started, name)
	}
	err := d.change(ctx)
	// What did not come up again after a save is told as a hook that did not run.
	hooks := errors.Join(d.saves.cameUpUnhealthy(), d.around().AfterStart(ctx, slices.Concat(d.started, d.saves.resumed)))
	switch {
	case hooks == nil:
		return err
	case err == nil:
		return fmt.Errorf("applied; %w", hooks)
	}
	return fmt.Errorf("%w; %v", err, hooks)
}

// change runs the graph, which runs the checks and undoes what it did if a
// Rollback was asked, and then the afterUp jobs. What was stopped for a save and not replaced is
// started again.
func (d *deployment) change(ctx context.Context) error {
	clock, stop := dag.NewClock(ctx, d.Timeout)
	defer stop()
	d.clock = clock
	// The graph's own limit is past anything the clock allows: the time it
	// stands still for each job's image pull and each restore.
	d.run.Timeout += time.Duration(len(d.cfg.Jobs)) * dag.PullLimit(d.Timeout)
	for name, need := range d.saves.restoring {
		d.run.Timeout += restoreBound(need.spec)
		// The restore removes the container itself, before it touches the data.
		d.run.Actions[name] = dag.ActionCreate
	}
	d.run.BeforeAction, d.run.AfterStart = d.beforeAction, d.afterStart
	if len(d.checks()) > 0 {
		d.run.Check = d.check
	}
	err := d.graph.Run(clock, d.run)
	if err != nil {
		err = d.namingSkippedJobs(err)
	}
	if err := errors.Join(err, d.saves.restart(ctx)); err != nil {
		return err
	}
	var jobs []string
	for _, name := range slices.Sorted(maps.Keys(d.changes)) {
		jobs = append(jobs, d.hookJobs(name, "afterUp")...)
	}
	// Not d.jobs: one that ran before runs again.
	after := jobRun{cfg: d.cfg, engine: d.engine, stack: d.Stack}
	if err := after.run(clock, jobs); err != nil {
		return fmt.Errorf("applied; verification failed (a no-op up does not rerun checks; inspect the target and use dill job for reviewed verification): %w", err)
	}
	return nil
}

// beforeAction saves or restores a service's data and then runs its beforeUp
// jobs, which may change the data.
func (d *deployment) beforeAction(ctx context.Context, name string, _ dag.Action) error {
	if d.changes[name] == "" {
		return nil
	}
	if need := d.saves.restoring[name]; need != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := d.restore(need); err != nil {
			return err
		}
		d.graph.Begun(name)
		ctx = d.clock
	} else if err := d.saves.save(ctx, name); err != nil {
		return err
	}
	return d.jobs.run(ctx, d.hookJobs(name, "beforeUp"))
}

// restore is not interrupted, once begun, by the deployment's time limit or
// another service's failure; only the caller's context and its own limit end it.
func (d *deployment) restore(need *restoreNeed) error {
	defer d.clock.Pause()()
	ctx, done := context.WithTimeout(d.clock.Context, restoreBound(need.spec))
	defer done()
	return d.saves.save(ctx, need.service)
}

func (d *deployment) afterStart(ctx context.Context, name string) error {
	d.mu.Lock()
	d.created = append(d.created, name)
	d.mu.Unlock()
	return d.saves.created(ctx, name)
}

// namingSkippedJobs adds to a failure the afterUp jobs of what was created.
func (d *deployment) namingSkippedJobs(err error) error {
	var skipped []string
	for _, name := range d.created {
		skipped = append(skipped, d.hookJobs(name, "afterUp")...)
	}
	if len(skipped) == 0 {
		return err
	}
	slices.Sort(skipped)
	return fmt.Errorf("%w; afterUp jobs not run: %s (the next up does not run them for a container it keeps; use dill job)", err, strings.Join(slices.Compact(skipped), ", "))
}
