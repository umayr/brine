package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"sort"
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
type StackStatus = orchestrator.StackStatus
type LogOptions = orchestrator.LogOptions
type PullSink = dag.PullSink

var ErrSecretDeployUnsupported = errors.New("file-secret deployment is unsupported by core")

// DeployOptions supplies explicit operation settings and caller-owned callbacks.
// Open returns an engine owned by Deploy, which closes it. Callbacks must be safe
// for concurrent invocation; a nil PullSink discards pull progress.
type DeployOptions struct {
	AllowPrivileged                        bool
	Stack                                  string
	Services                               []string
	NoDeps, NoPrune, ForceRecreate, DryRun bool
	// Restart names services to restart for the reason given, when they exist and
	// would otherwise be left as they are. A caller that changed a file a service
	// binds uses it. A service that is created or replaced is not restarted too.
	// With Rollback they are replaced instead, so that they can be put back.
	Restart    map[string]string
	PullPolicy string
	Timeout    time.Duration
	Open       func(context.Context, *Config) (DeployEngine, error)
	Progress   func(string, string)
	PullSink   func(string) PullSink
	Planned    func(*Plan)

	// The rest serve a caller that journals a deployment. Left at their zero
	// values, Deploy behaves as dill up does.

	// Gate sees the plan as it stands before any pull. An error ends the
	// deployment with nothing pulled or changed. A dry run does not call it.
	Gate func(context.Context, *Plan) error
	// BeforeChange is called once, after every pull and check, immediately
	// before the first change to the engine's stack, probes included. An error
	// ends the deployment unchanged. With it set, images are pulled and checked
	// before leftover probes are removed.
	BeforeChange func(context.Context) error
	// Wrap replaces the engine the deployment acts through, after privilege has
	// been authorized on the one Open returned, which Deploy still closes.
	Wrap func(DeployEngine) DeployEngine
	// Rollback keeps each container the deployment replaces until everything is
	// ready, and puts them back if it is not, or if the caller's context ends.
	// Without it, the containers a failed or cancelled deployment created stay
	// as they are; only one whose start the engine refused is removed, unless it
	// carries volumes. It restores containers, not data.
	// Deploy refuses it, unchanged, where that is not enough: with removals, a
	// shared network namespace, or jobs. See [RolledBackError] and
	// [RollbackError].
	Rollback bool
	// Undo is called when a deployment with Rollback has failed, before a
	// previous container is started again. A caller that changed files for the
	// new containers puts the previous ones back in it. An error leaves the
	// previous containers set aside, as a [RollbackError].
	Undo func(context.Context) error

	// Snapshots records the saves of services that declare a snapshot. Without
	// it, an update that needs one is refused with [ErrSnapshotRequired].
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
	// Step is called at each point of a restore, for tests.
	Step func(string)
	// RecoverPanics returns a panic in a goroutine Deploy starts as a
	// [PanicError].
	RecoverPanics bool
}

// PanicError is a panic recovered from a deployment goroutine. Its text does
// not include the panic value.
type PanicError = dag.PanicError

// TeardownError is a failed removal, before a rollback, of containers a failed
// deployment created.
type TeardownError = dag.TeardownError

type discardSink struct{}

func (discardSink) Write(p []byte) (int, error) { return io.Discard.Write(p) }
func (discardSink) Begin()                      {}
func (discardSink) Done()                       {}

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
	if config.RejectUnresolvedSecretDelivery(ctx, cfg) != nil {
		return ErrSecretDeployUnsupported
	}
	if o.Stack == "" || o.Open == nil {
		return errors.New("stack and engine opener are required")
	}
	if o.PullPolicy != "" && o.PullPolicy != "always" && o.PullPolicy != "missing" && o.PullPolicy != "never" {
		return fmt.Errorf("unknown pull policy %q", o.PullPolicy)
	}
	if len(o.Restore) > 0 && (o.Rollback || o.NoDeps) {
		return errors.New("a restore cannot be rolled back and takes what depends on the service with it")
	}
	if err := config.ValidateRuntime(cfg); err != nil {
		return err
	}
	if err := config.ValidateContainerNames(cfg.Services, o.Stack); err != nil {
		return err
	}
	// Copy every service so overrides and pull downgrades never mutate caller state.
	copyCfg := *cfg
	copyCfg.Services = make(map[string]*config.Service, len(cfg.Services))
	for n, s := range cfg.Services {
		cp := *s
		digest, err := config.DownHookDigest(cfg, n)
		if err != nil {
			return err
		}
		cp.DownHookDigest = digest
		copyCfg.Services[n] = &cp
	}
	if err := config.HoldStorage(&copyCfg); err != nil {
		return err
	}
	selected := make(map[string]*config.Service)
	var add func(string) error
	add = func(n string) error {
		s, ok := copyCfg.Services[n]
		if !ok {
			return fmt.Errorf("unknown service %q", n)
		}
		if _, ok := selected[n]; ok {
			return nil
		}
		selected[n] = s
		for _, dep := range hookPrerequisites(cfg, s.Hooks) {
			if err := add(dep); err != nil {
				return err
			}
		}
		if !o.NoDeps {
			for _, dep := range s.DependsOn {
				if cfg.Services[dep] == nil && s.Policies[dep].Optional {
					continue
				}
				if err := add(dep); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if len(o.Services) == 0 {
		for n, s := range copyCfg.Services {
			selected[n] = s
		}
	} else {
		for _, n := range o.Services {
			if err := add(n); err != nil {
				return err
			}
		}
	}
	if o.NoDeps && len(o.Services) > 0 {
		for n, s := range selected {
			if len(s.Policies) > 0 {
				return fmt.Errorf("service %q: --no-deps cannot override dependency policies", n)
			}
			cp := *s
			cp.DependsOn = nil
			selected[n] = &cp
		}
	}
	if o.PullPolicy != "" {
		for _, s := range selected {
			s.PullPolicy = o.PullPolicy
		}
	}
	if err := orchestrator.ValidateCapabilities(cfg.Engine, selected); err != nil {
		return fmt.Errorf("capability preflight: %w", err)
	}
	for n, s := range selected {
		cp := *s
		cp.DependsOn = append(append([]string(nil), s.DependsOn...), hookPrerequisites(cfg, s.Hooks)...)
		selected[n] = &cp
	}
	graph, err := dag.Build(selected)
	if err != nil {
		return fmt.Errorf("building dependency graph: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	engine, err := o.Open(ctx, &copyCfg)
	if err != nil {
		return fmt.Errorf("initialising engine: %w", err)
	}
	if engine == nil || (reflect.ValueOf(engine).Kind() == reflect.Ptr && reflect.ValueOf(engine).IsNil()) {
		return errors.New("initialising engine: nil engine")
	}
	defer engine.Close()
	for _, svc := range selected {
		if svc.RequiresPrivilege() {
			if !o.AllowPrivileged {
				return fmt.Errorf("%s requires privileged authorization: %w", svc.PrivilegeReason(), orchestrator.ErrPrivilegeDenied)
			}
			var err error
			ctx, err = orchestrator.AuthorizePrivileged(ctx, engine)
			if err != nil {
				return err
			}
			break
		}
	}
	raw := engine
	if o.Wrap != nil {
		engine = o.Wrap(engine)
	}
	sink := dag.MakePullSink(func(n string) dag.PullSink {
		if o.PullSink != nil {
			if s := o.PullSink(n); s != nil {
				return s
			}
		}
		return discardSink{}
	})
	// reading bounds a step before the first change: an engine that never
	// answers would otherwise hold the caller, and its locks, until cancelled.
	// An image pulled in it has its own limit (dag.Pull).
	reading := func(f func(context.Context) error) error {
		if o.Timeout <= 0 {
			return f(ctx)
		}
		c, stop := dag.NewClock(ctx, o.Timeout)
		defer stop()
		return f(c)
	}
	if err := reading(func(ctx context.Context) error { return orchestrator.CheckNotMoving(ctx, engine, o.Stack) }); err != nil {
		return err
	}
	compute := func() (computed *plan.Plan, err error) {
		err = reading(func(ctx context.Context) error {
			computed, err = plan.Compute(ctx, &copyCfg, engine, o.Stack)
			return err
		})
		return computed, err
	}
	p, err := compute()
	if err != nil {
		return fmt.Errorf("computing plan: %w", err)
	}
	intent := &orchestrator.RemovalIntent{Stack: o.Stack}
	if len(o.Services) == 0 && !o.NoPrune {
		targets := []orchestrator.RemovalTarget{}
		for _, ch := range p.Changes {
			if ch.Kind == plan.KindRemove {
				targets = append(targets, orchestrator.RemovalTarget{Name: ch.Service})
			}
		}
		if err := reading(func(ctx context.Context) (err error) {
			intent, err = orchestrator.CaptureRemovalIntent(ctx, engine, o.Stack, targets)
			return err
		}); err != nil {
			return err
		}
	}
	// finalize applies the request to a computed plan, leaving it untouched.
	finalize := func(source *plan.Plan) (*plan.Plan, error) {
		computed := new(plan.Plan)
		*computed = *source
		computed.Changes = slices.Clone(source.Changes)
		for i := range computed.Changes {
			computed.Changes[i].Diffs = slices.Clone(computed.Changes[i].Diffs)
		}
		chosen := map[string]bool{}
		for n := range selected {
			chosen[n] = true
		}
		for i, ch := range computed.Changes {
			_, restore := o.Restore[ch.Service]
			if chosen[ch.Service] && o.ForceRecreate && ch.Kind == plan.KindNoop ||
				restore && (ch.Kind == plan.KindNoop || ch.Kind == plan.KindRestart) {
				computed.Changes[i].Kind = plan.KindRecreate
			}
			if reason, ok := o.Restart[ch.Service]; ok && chosen[ch.Service] && computed.Changes[i].Kind == plan.KindNoop {
				computed.Changes[i].Kind = plan.KindRestart
				if o.Rollback {
					// A restart cannot be put back. A replaced container can, and
					// reads again what the caller puts back for it.
					computed.Changes[i].Kind = plan.KindRecreate
				}
				computed.Changes[i].Diffs = append(computed.Changes[i].Diffs, plan.FieldDiff{Field: "reason", After: reason})
			}
		}
		if err := plan.PropagateReplacements(computed, cfg.Services, chosen); err != nil {
			return nil, err
		}
		shallow := *computed
		filtered := &shallow
		filtered.Changes = make([]plan.Change, 0, len(computed.Changes))
		for _, ch := range computed.Changes {
			if ch.Kind == plan.KindRemove {
				if len(o.Services) == 0 && !o.NoPrune {
					filtered.Changes = append(filtered.Changes, ch)
				}
				continue
			}
			if _, ok := selected[ch.Service]; ok {
				filtered.Changes = append(filtered.Changes, ch)
			}
		}
		filtered.PopulateHooks(cfg)
		return filtered, nil
	}
	if o.Gate != nil && !o.DryRun {
		preview, err := finalize(p)
		if err != nil {
			return err
		}
		if err := o.Gate(ctx, preview); err != nil {
			return err
		}
	}
	if !o.DryRun {
		hasAlways := false
		for _, s := range selected {
			if s.PullPolicy == "always" {
				hasAlways = true
				break
			}
		}
		if hasAlways {
			if err := reading(func(ctx context.Context) error {
				group, gctx := errgroup.WithContext(ctx)
				for n, s := range selected {
					if s.PullPolicy != "always" {
						continue
					}
					n, s := n, s
					group.Go(func() (err error) {
						if o.RecoverPanics {
							defer dag.Recover(&err)
						}
						out := sink(n)
						out.Begin()
						defer out.Done()
						if err := dag.Pull(orchestrator.WithPlatform(gctx, s.Platform), engine, s.Image, out); err != nil {
							return fmt.Errorf("service %q: pulling %s: %w", n, s.Image, err)
						}
						return nil
					})
				}
				return group.Wait()
			}); err != nil {
				return err
			}
			for _, s := range selected {
				if s.PullPolicy == "always" {
					s.PullPolicy = "missing"
				}
			}
			p, err = compute()
			if err != nil {
				return fmt.Errorf("computing plan after pull: %w", err)
			}
		}
	}
	filtered, err := finalize(p)
	if err != nil {
		return err
	}
	if o.Planned != nil {
		o.Planned(filtered)
	}
	if o.Rollback {
		if err := checkRollback(cfg, filtered, engine); err != nil {
			return err
		}
	}
	if o.DryRun {
		return nil
	}
	if err := reading(func(ctx context.Context) error {
		return plan.CheckPreparedImages(ctx, filtered, selected, engine)
	}); err != nil {
		return err
	}
	actions := make(map[string]dag.Action, len(selected))
	for _, ch := range filtered.Changes {
		switch ch.Kind {
		case plan.KindRestart:
			actions[ch.Service] = dag.ActionRestart
		case plan.KindCreate:
			actions[ch.Service] = dag.ActionCreate
		case plan.KindRecreate:
			actions[ch.Service] = dag.ActionRecreate
		case plan.KindNoop:
			actions[ch.Service] = dag.ActionNoop
		}
	}
	// Refuse a job that cannot run while the stack is still untouched.
	var hookJobs []string
	for _, ch := range filtered.Changes {
		if a, ok := actions[ch.Service]; ok && (a == dag.ActionCreate || a == dag.ActionRecreate) {
			for _, phase := range []string{"beforeUp", "afterUp"} {
				hookJobs = append(hookJobs, config.MatchedJobs(selected[ch.Service].Hooks, phase, hookChange(a))...)
			}
		}
	}
	hooked := &jobRun{cfg: cfg, engine: engine, stack: o.Stack}
	// Images first, with the other pulls; the probes with the services' probes,
	// once what a job binds has been put there.
	if err := reading(func(ctx context.Context) error {
		if err := hooked.preflight(ctx, hookJobs); err != nil {
			return err
		}
		return hooked.pullMounting(ctx, hookJobs)
	}); err != nil {
		return err
	}
	saves := &snapshotRun{engine: raw, stack: o.Stack, recorder: o.Snapshots, request: o.RequestID,
		restores: o.Restore, notes: o.Restores, step: o.Step}
	restored := slices.Sorted(maps.Keys(o.Restore))
	candidates := slices.DeleteFunc(snapshotCandidates(selected, actions, o.SkipSnapshots), func(n string) bool {
		_, ok := o.Restore[n]
		return ok
	})
	containers := append(slices.Clone(candidates), restored...)
	if saves.recorder != nil {
		if err := reading(func(ctx context.Context) error {
			return saves.pull(ctx, selected, containers)
		}); err != nil {
			return err
		}
	}
	graph.AlsoProbe(func(ctx context.Context) error {
		if err := hooked.probeMounting(ctx, hookJobs); err != nil {
			return err
		}
		if saves.recorder == nil {
			return nil
		}
		return saves.probe(ctx, selected, containers)
	})
	if o.BeforeChange != nil {
		graph.BeforeChange(func(ctx context.Context) error {
			saving := containers
			if saves.recorder == nil {
				saving = nil
			}
			if err := checkStorage(ctx, engine, o.Stack, selected, actions, hooked, hookJobs, saving); err != nil {
				return err
			}
			return o.BeforeChange(ctx)
		})
	}
	graph.Rollback(o.Rollback)
	graph.BeforePutBack(o.Undo)
	graph.RecoverPanics(o.RecoverPanics)
	if err := graph.Preflight(ctx, engine, o.Stack, o.Timeout, actions, sink); err != nil {
		return err
	}
	if err := reading(func(ctx context.Context) error {
		if err := saves.find(ctx, selected, actions, candidates); err != nil {
			return err
		}
		return saves.findRestores(ctx, cfg, selected, restored)
	}); err != nil {
		return err
	}
	// A service that saves below stops what was left behind; no other is
	// started beside it, whether or not it still has a snapshot block.
	var idle []string
	for _, name := range slices.Sorted(maps.Keys(actions)) {
		if saves.needs[name] == nil && saves.restoring[name] == nil {
			idle = append(idle, name)
		}
	}
	var detach *orchestrator.RemovalIntent
	var owners map[string]string
	if err := reading(func(ctx context.Context) (err error) {
		if err := orchestrator.CheckSnapshotIdle(ctx, raw, o.Stack, idle...); err != nil {
			return err
		}
		detach, owners, err = prepareNamespaceReplacement(ctx, engine, o.Stack, &copyCfg, filtered)
		return err
	}); err != nil {
		return err
	}
	observe := map[string]bool{}
	for name := range saves.needs {
		observe[name] = true
	}
	graph.ObserveFirst(observe)
	graph.PinNamespaceOwners(owners)
	var errs []error
	for _, r := range intent.Resources {
		if o.Progress != nil {
			o.Progress(strings.TrimPrefix(r.Name, o.Stack+"_"), "removing orphan")
		}
		if err := removeWhole(ctx, engine, intent, r); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	// Before any of them goes: one that cannot be saved keeps its container.
	for _, r := range detach.Resources {
		if saves.needs[r.Service] == nil {
			continue
		}
		if err := reading(func(ctx context.Context) error { return saves.save(ctx, r.Service) }); err != nil {
			return errors.Join(err, saves.restart(ctx))
		}
		delete(saves.needs, r.Service)
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(err, saves.restart(ctx))
	}
	detaching, detached := dag.Outlast(ctx, 0)
	defer detached()
	for _, r := range detach.Resources {
		if err := removeWhole(detaching, engine, detach, r); err != nil {
			return fmt.Errorf("namespace detach incomplete; inspect retained services: %w", err)
		}
		actions[r.Service] = dag.ActionCreate
		graph.Begun(r.Service)
	}
	before := jobRun{cfg: cfg, engine: engine, stack: o.Stack}
	var post []string
	afterUp := map[string][]string{} // the same jobs, by service
	var ordered []string
	for n := range actions {
		ordered = append(ordered, n)
	}
	sort.Strings(ordered)
	for _, n := range ordered {
		a := actions[n]
		if a == dag.ActionNoop || a == dag.ActionRestart {
			continue
		}
		afterUp[n] = config.MatchedJobs(selected[n].Hooks, "afterUp", hookChange(a))
		post = append(post, afterUp[n]...)
	}
	var runCtx *dag.Clock
	// The graph's own limit is past anything the clock allows: the time it
	// stands still for each job's image pull and each restore.
	limit := o.Timeout + time.Duration(len(cfg.Jobs))*dag.PullLimit(ctx, o.Timeout)
	for _, need := range saves.restoring {
		limit += restoreBound(need.spec)
	}
	graph.BeforeAction(func(c context.Context, n string, a dag.Action) error {
		if a == dag.ActionNoop || a == dag.ActionRestart {
			return nil
		}
		if saves.restoring[n] != nil && saves.restoring[n].containerID != "" {
			a = dag.ActionRecreate // as the plan and the jobs have it
		}
		// Before the jobs, which may change the data.
		if need := saves.restoring[n]; need != nil {
			if err := c.Err(); err != nil {
				return err
			}
			// A restore that has begun is not interrupted by the
			// deployment's time limit or another service's failure; only the
			// caller's context and its own limit end it.
			resume := runCtx.Pause()
			bounded, done := context.WithTimeout(ctx, restoreBound(need.spec))
			err := saves.save(bounded, n)
			done()
			resume()
			if err != nil {
				return err
			}
			graph.Begun(n)
			c = runCtx
		} else if err := saves.save(c, n); err != nil {
			return err
		}
		return before.run(c, config.MatchedJobs(selected[n].Hooks, "beforeUp", hookChange(a)))
	})
	// A restore removes the container itself, before it touches the data.
	for name := range saves.restoring {
		actions[name] = dag.ActionCreate
	}
	var skipped []string // the afterUp jobs of what was created
	var skippedMu sync.Mutex
	graph.AfterStart(func(c context.Context, n string) error {
		skippedMu.Lock()
		skipped = append(skipped, afterUp[n]...)
		skippedMu.Unlock()
		return saves.created(c, n)
	})
	runCtx, stop := dag.NewClock(ctx, o.Timeout)
	defer stop()
	err = graph.Run(runCtx, engine, o.Stack, limit, actions, o.Progress, sink)
	if err != nil && len(skipped) > 0 {
		slices.Sort(skipped)
		err = fmt.Errorf("%w; afterUp jobs not run: %s (the next up does not run them for a container it keeps; use dill job)", err, strings.Join(slices.Compact(skipped), ", "))
	}
	if restartErr := saves.restart(ctx); restartErr != nil {
		err = errors.Join(err, restartErr)
	}
	if err != nil {
		return err
	}
	after := jobRun{cfg: cfg, engine: engine, stack: o.Stack}
	if err := after.run(runCtx, post); err != nil {
		return fmt.Errorf("applied; verification failed (a no-op up does not rerun checks; inspect the target and use dill job for reviewed verification): %w", err)
	}
	return nil
}

// removeWhole removes a container of intent, and once it began does not leave
// it half done when ctx ends.
func removeWhole(ctx context.Context, engine DeployEngine, intent *orchestrator.RemovalIntent, r orchestrator.OwnedResource) error {
	live, err := engine.InspectConfig(ctx, r.ID)
	if err != nil && !errors.Is(err, orchestrator.ErrNotFound) {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	whole, done := dag.Outlast(ctx, dag.StopGrace(nil, live))
	defer done()
	return intent.Remove(whole, engine, r)
}

// OpenDeployEngine opens an explicitly selected endpoint. Caller owns the result.
func OpenDeployEngine(ctx context.Context, engine, endpoint string) (DeployEngine, error) {
	if endpoint == "" {
		return nil, errors.New("deploy engine endpoint is required")
	}
	switch engine {
	case "docker":
		return orchestrator.NewDockerEngineAt(endpoint)
	case "podman":
		return orchestrator.NewPodmanEngine(ctx, endpoint)
	default:
		return nil, fmt.Errorf("unknown engine %q", engine)
	}
}
