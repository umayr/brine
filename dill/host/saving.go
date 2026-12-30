package host

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/plan"
)

// saving is a Save as things are now: what it would save, and how.
type saving struct {
	plan     Plan
	engineID string
	// present are the services to save: those of the request with a container,
	// in the order they are saved.
	present []string
	// containers are those of present, as they were seen.
	containers []savedContainer
	// stop are the runs that Apply stops before it saves.
	stop []PlanRun
}

type savedContainer struct {
	Name, Service, ID, ImageID string
	Stops                      bool // stopped for its save and started again
}

// Why a service with a block has nothing to save.
const noContainer = "it has no container, so there is nothing to save"

// checkSave refuses fields that save does not have.
func checkSave(r Request) error {
	refuse := func(why string) error { return &Error{Reason: ReasonInvalidRequest, Detail: why} }
	switch {
	case r.Action != Save:
		return &Error{Reason: ReasonInternal}
	case r.Stack == "":
		return refuse("Stack is required")
	case r.Recipe == nil:
		return refuse("save needs a recipe")
	case r.JobName != "" || r.RetryJob || r.NoDeps || r.Prune || r.ForceRecreate || r.Pull != PullAsConfigured ||
		r.AllowPrivileged || r.ForceImageRemoval || r.DeleteVolumes || r.AllowBrokerRemoval || r.Rollback || r.Recover != "":
		return refuse("a field does not apply to save")
	case len(r.TakeOver)+len(r.Images)+len(r.JobImages)+len(r.SkipSnapshots)+len(r.Restore)+len(r.AcceptData) > 0 ||
		r.Draft || r.Defaults != (HostDefaults{}) || r.MinFreeDisk != 0 || r.Recipe.ShipBinds:
		return refuse("a field does not apply to save")
	case r.Timeout != 0:
		return refuse("Timeout does not apply to save: each snapshot block has its own")
	}
	return nil
}

func (h *Host) evaluateSave(ctx context.Context, request Request) (*evaluated, error) {
	if err := checkSave(request); err != nil {
		return nil, err
	}
	ev, err := h.evaluateRecipe(ctx, request)
	if err != nil {
		return nil, err
	}
	if len(ev.cfg.SnapshotServices()) == 0 {
		return nil, &Error{Reason: ReasonInvalidRequest, Detail: "no service of the recipe has a snapshot block, so there is nothing to save"}
	}
	for _, name := range request.Services {
		if ev.cfg.Services[name].Snapshot == nil {
			return nil, &Error{Reason: ReasonInvalidRequest, Detail: "Services names a service without a snapshot: " + name}
		}
	}
	return ev, nil
}

// savedServices are the services a save is about, in the order it saves them.
func savedServices(cfg *config.DillConfig, request Request) []string {
	return slices.DeleteFunc(cfg.SnapshotServices(), func(name string) bool {
		return len(request.Services) > 0 && !slices.Contains(request.Services, name)
	})
}

// prepareSave plans a save and changes nothing.
func (h *Host) prepareSave(ctx context.Context, request Request) (*saving, error) {
	ev, err := h.evaluateSave(ctx, request)
	if err != nil {
		return nil, err
	}
	if err := h.secretFiles(ctx, ev); err != nil {
		return nil, err
	}
	engine, err := h.connect(ctx)
	if err != nil {
		return nil, err
	}
	defer engine.Close()
	engineID, err := h.identify(ctx, engine)
	if err != nil {
		return nil, err
	}
	return h.observeSave(ctx, ev, engine, engineID)
}

// observeSave reads what a save would act on. Apply reads it again under the
// locks, and the two must have the same digest.
func (h *Host) observeSave(ctx context.Context, ev *evaluated, engine orchestrator.Engine, engineID string) (*saving, error) {
	request, cfg, stack := ev.request, ev.cfg, ev.stack
	fail := func(err error) (*saving, error) { return nil, planError(ctx, err, ev.values) }
	if err := h.mayTouch(ctx, ev, engine, engineID); err != nil {
		return fail(err)
	}
	// What an Up reads for the saves it makes, of services that stay as they are.
	names := savedServices(cfg, request)
	kept := &plan.Plan{}
	for _, name := range names {
		kept.Changes = append(kept.Changes, plan.Change{Service: name, Kind: plan.KindNoop})
	}
	found := observed{}
	if err := h.observeSnapshots(ctx, engine, engineID, ev, kept, &found); err != nil {
		return fail(err)
	}
	out := &saving{engineID: engineID}
	steps, changes := []SnapshotStep{}, []Change{}
	for _, name := range names {
		step, container, err := lookAtSaved(ctx, engine, cfg, stack, name, found.shared[name])
		if err != nil {
			return fail(err)
		}
		steps = append(steps, step)
		if container == nil {
			continue
		}
		out.present = append(out.present, name)
		out.containers = append(out.containers, *container)
		verb := VerbNone
		if container.Stops {
			verb = VerbRestart
		}
		changes = append(changes, Change{Resource: Resource{Kind: Container, Name: container.Name, Service: name}, Verb: verb})
	}
	if err := startableAfterSave(ctx, ev, engine, out.containers); err != nil {
		return nil, err
	}
	checks, err := networkChecks(ctx, engine, cfg, stack, out.containers)
	if err != nil {
		return fail(err)
	}
	out.plan = Plan{Stack: stack, Action: Save, Changes: changes, Hooks: []Hook{}, Snapshots: steps,
		DataUnknown: dataUnknown(found.left), Removals: planRemovals(cfg, request, steps, found, time.Now()),
		Checks: append(snapshotChecks(cfg, request, steps, kept, found), checks...)}
	// Unreadable records leave every command shown.
	recorded, _ := h.readSnapshots(engineID, stack)
	commands, more := h.planCommands(cfg, recorded.Commands, func(string) bool { return false }, true)
	out.plan.Commands = slices.DeleteFunc(commands, func(c PlanCommand) bool { return !slices.Contains(names, c.Service) })
	out.plan.CommandsLeftOut = more
	if err := h.planRuns(ctx, engine, engineID, stack, &out.plan, cfg, ""); err != nil {
		return fail(err)
	}
	return out, h.signSave(ev, out)
}

// mayTouch refuses a stack whose containers a save may not stop or start, as
// an Up does.
func (h *Host) mayTouch(ctx context.Context, ev *evaluated, engine orchestrator.Engine, engineID string) error {
	if err := h.notMoving(ctx, engine, engineID, ev.stack); err != nil {
		return err
	}
	if ev.cfg.Files.Any() {
		if err := engine.SecretFilesSupported(ctx); err != nil {
			return err
		}
	}
	if ev.declaresFiles {
		return orchestrator.RejectBrokerStack(ctx, engine, ev.stack)
	}
	return nil
}

// lookAtSaved reads the container of one service: the step of its save, and the
// container, which is nil when there is none.
func lookAtSaved(ctx context.Context, engine orchestrator.Engine, cfg *config.DillConfig, stack, name string,
	shared []string) (SnapshotStep, *savedContainer, error) {
	service := cfg.Services[name]
	container := service.EffectiveContainerName(stack, name)
	live, err := engine.InspectConfig(ctx, container)
	if errors.Is(err, orchestrator.ErrNotFound) {
		return SnapshotStep{Service: name, Action: SnapshotNotNeeded, Detail: noContainer}, nil, nil
	}
	if err != nil {
		return SnapshotStep{}, nil, err
	}
	if err := orchestrator.CheckOwnership(container, stack, name, live); err != nil {
		return SnapshotStep{}, nil, err
	}
	status, err := engine.ServiceStatus(ctx, live.ID)
	if err != nil {
		return SnapshotStep{}, nil, err
	}
	if status == nil {
		return SnapshotStep{}, nil, errors.New("no status of " + container)
	}
	step := SnapshotStep{Service: name, Action: SnapshotSave, Kind: SnapshotScheduled, WhileRunning: service.Snapshot.WhileRunning()}
	seen := &savedContainer{Name: container, Service: name, ID: live.ID, ImageID: live.ImageID}
	if !step.WhileRunning {
		step.SharedWith = shared
		seen.Stops = core.SavedAsRunning(service.Snapshot, status.State, live.RestartPolicy)
	}
	return step, seen, nil
}

// startableAfterSave refuses to stop what Dill would not start again: what
// start and restart refuse.
func startableAfterSave(ctx context.Context, ev *evaluated, engine orchestrator.Engine, containers []savedContainer) error {
	stopped := map[string]*config.Service{}
	for _, c := range containers {
		if c.Stops {
			stopped[c.Service] = ev.cfg.Services[c.Service]
		}
	}
	if len(stopped) == 0 {
		return nil
	}
	_, err := orchestrator.DirectStartIDs(ctx, engine, ev.stack, stopped, ev.cfg.Files, false)
	switch {
	case errors.Is(err, orchestrator.ErrPrivilegeDenied):
		return &Error{Reason: ReasonPrivilegeRequired, Detail: "save does not stop and start privileged services: give the snapshot block saveWhile = \"running\", or leave the service out of Services"}
	case errors.As(err, new(*orchestrator.ReadError)):
		return planError(ctx, err, ev.values)
	case err != nil:
		return &Error{Reason: ReasonBrokerManaged}
	}
	return nil
}

// networkChecks fails a save that stops a service whose network another running
// one uses: that one would be left without a network.
func networkChecks(ctx context.Context, engine orchestrator.Engine, cfg *config.DillConfig, stack string, containers []savedContainer) ([]Check, error) {
	var out []Check
	for _, c := range containers {
		if !c.Stops {
			continue
		}
		for _, other := range slices.Sorted(maps.Keys(cfg.Services)) {
			if cfg.Services[other].NetworkOwner != c.Service {
				continue
			}
			status, err := engine.ServiceStatus(ctx, cfg.Services[other].EffectiveContainerName(stack, other))
			if errors.Is(err, orchestrator.ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if status == nil || status.State != "running" && status.State != "restarting" {
				continue
			}
			out = append(out, Check{ID: CheckSnapshot, Status: CheckFail, Resource: Resource{Kind: Snapshot, Name: c.Service, Service: c.Service},
				Detail: "service " + other + " uses the network of service " + c.Service + " and would lose it when that is stopped for its save",
				Remedy: "stop " + other + " first, or save " + c.Service + " while it runs"})
		}
	}
	return out, nil
}

// signSave sets the digest: everything a reviewer's answer depends on.
func (h *Host) signSave(ev *evaluated, s *saving) error {
	review := marshal(struct {
		Request    Request
		Stack      string
		Engine     string
		Config     json.RawMessage
		Files      any
		Jobs       map[string][]config.ResolvedSecret `json:",omitempty"`
		Containers []savedContainer
		Snapshots  []SnapshotStep
		Removals   map[string][]string `json:",omitempty"`
	}{ev.request, ev.stack, s.engineID, marshal(ev.cfg), ev.cfg.Files.Mounts, ev.cfg.Files.JobMounts,
		s.containers, s.plan.Snapshots, removalDigest(s.plan.Removals)})
	if review == nil {
		return &Error{Reason: ReasonInternal}
	}
	s.plan.Digest = h.state.Sign(review)
	return nil
}
