// Package plan compares a recipe with the engine's containers, volumes and
// networks, and says what up would do. It must not change anything, nor put a
// secret or an environment value in its answer. Start at Compute; diff.go has
// what makes a container differ, one field at a time.
package plan

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"sort"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

type ChangeKind int

const (
	KindCreate   ChangeKind = iota // container doesn't exist yet
	KindRecreate                   // container exists but config differs
	KindRemove                     // container exists but not in desired config
	KindNoop                       // container exists and config matches
	KindRestart                    // restart same owned container after dependency replacement
)

func (k ChangeKind) MarshalJSON() ([]byte, error) {
	switch k {
	case KindCreate:
		return []byte(`"create"`), nil
	case KindRecreate:
		return []byte(`"recreate"`), nil
	case KindRestart:
		return []byte(`"restart"`), nil
	case KindRemove:
		return []byte(`"remove"`), nil
	default:
		return []byte(`"noop"`), nil
	}
}

type FieldDiff struct {
	Field  string `json:"field"`
	Before string `json:"before"`
	After  string `json:"after"`
}

type Change struct {
	Service string      `json:"service"`
	Kind    ChangeKind  `json:"kind"`
	Diffs   []FieldDiff `json:"diffs"`
	// Kept are the anonymous volumes a replacement of this service's container
	// mounts. It says nothing unless the service is recreated.
	Kept []KeptVolume `json:"keptVolumes,omitempty"`
}

// KeptVolume is an anonymous volume that outlives the container holding it.
type KeptVolume struct {
	Name   string `json:"name"`
	Target string `json:"target"`
}

type HookStep struct {
	Phase    string   `json:"phase"`
	Job      string   `json:"job"`
	Services []string `json:"services"`
	// Manual marks a job the deployment requires but never runs.
	Manual bool `json:"manual,omitempty"`
}

// HookChange is the change that a service's up hooks are matched with, "" if
// none run.
func (k ChangeKind) HookChange() string {
	switch k {
	case KindCreate:
		return "create"
	case KindRecreate:
		return "replace"
	}
	return ""
}

func (p *Plan) PopulateHooks(cfg *config.DillConfig) {
	p.Hooks, p.Snapshots = nil, nil
	// A service that is replaced on another image saves its data first. A tag
	// that is still to be pulled cannot say yet.
	for _, ch := range p.Changes {
		if svc := cfg.Services[ch.Service]; ch.Kind == KindRecreate && svc != nil && svc.Snapshot != nil &&
			slices.ContainsFunc(ch.Diffs, func(d FieldDiff) bool { return d.Field == "image" || d.Field == "image_id" }) {
			p.Snapshots = append(p.Snapshots, ch.Service)
		}
	}
	for _, phase := range []string{"beforeStop", "beforeUp", "check", "afterUp", "afterStart"} {
		for _, ch := range p.Changes {
			svc := cfg.Services[ch.Service]
			if svc == nil {
				continue
			}
			jobs := config.MatchedJobs(svc.Hooks, phase, ch.Kind.HookChange())
			switch stops := ch.Kind == KindRecreate || ch.Kind == KindRestart; {
			case phase == "beforeStop" && !stops, phase == "afterStart" && !stops && ch.Kind != KindCreate:
				continue
			case phase == "check":
				jobs = cfg.WithAfterJobs(jobs) // all checks, and all run
			}
			p.AddHook(cfg, phase, ch.Service, jobs...)
		}
	}
	// A network that only a job joins is listed when the plan runs the job.
	listed := map[string]bool{}
	var run func(string)
	run = func(name string) {
		j := cfg.Jobs[name]
		// A manual job is only checked, so it makes no network.
		if j == nil || j.Manual() || listed[name] {
			return
		}
		listed[name] = true
		for _, dep := range j.AfterJobs {
			run(dep)
		}
		for _, a := range p.jobNetworks[name] {
			if !slices.ContainsFunc(p.Networks, func(n NetworkAction) bool { return n.Name == a.Name }) {
				p.Networks = append(slices.Clip(p.Networks), a)
			}
		}
	}
	for _, step := range p.Hooks {
		run(step.Job)
	}
	// A volume that only a job mounts is listed when the plan runs the job.
	for _, step := range p.Hooks {
		if step.Manual {
			continue
		}
		for _, a := range p.jobVolumes[step.Job] {
			if !slices.ContainsFunc(p.Volumes, func(v VolumeAction) bool { return v.Name == a.Name }) {
				p.Volumes = append(slices.Clip(p.Volumes), a)
			}
		}
	}
	sort.Slice(p.Volumes, func(i, j int) bool { return p.Volumes[i].Name < p.Volumes[j].Name })
}

// AddHook lists the jobs of a service's hook, each job once in a phase.
func (p *Plan) AddHook(cfg *config.DillConfig, phase, service string, jobs ...string) {
	for _, j := range jobs {
		i := slices.IndexFunc(p.Hooks, func(h HookStep) bool { return h.Phase == phase && h.Job == j })
		if i < 0 {
			i = len(p.Hooks)
			p.Hooks = append(p.Hooks, HookStep{Phase: phase, Job: j, Manual: cfg.Jobs[j] != nil && cfg.Jobs[j].Manual()})
		}
		if !slices.Contains(p.Hooks[i].Services, service) {
			p.Hooks[i].Services = append(p.Hooks[i].Services, service)
		}
	}
}

// OnlyStopping keeps in the beforeStop hooks the services that run, which are
// those the hooks are run for.
func (p *Plan) OnlyStopping(running []string) {
	var out []HookStep
	for _, h := range p.Hooks {
		if h.Phase == "beforeStop" {
			h.Services = slices.DeleteFunc(slices.Clone(h.Services), func(s string) bool { return !slices.Contains(running, s) })
		}
		if len(h.Services) > 0 {
			out = append(out, h)
		}
	}
	p.Hooks = out
}

type VolumeAction struct {
	Name   string `json:"name"`
	Action string `json:"action"`
}

// NetworkAction reports what Dill will do with a declared network.
type NetworkAction struct {
	Name   string `json:"name"`
	Action string `json:"action"` // "create managed", "create managed internal", "reuse managed" or "reuse external"
}

// Ask is a service and the canStop jobs that are asked for it, in order.
type Ask struct {
	Service string   `json:"service"`
	Jobs    []string `json:"jobs"`
}

type Plan struct {
	jobVolumes  map[string][]VolumeAction  // by job
	jobNetworks map[string][]NetworkAction // by job

	// Engine is the one that was taken for a recipe that names none.
	Engine   string          `json:"engine,omitempty"`
	Volumes  []VolumeAction  `json:"volumes,omitempty"`
	Networks []NetworkAction `json:"networks,omitempty"`
	Hooks    []HookStep      `json:"hooks,omitempty"`
	// Snapshots are the services whose data is saved before they are replaced.
	Snapshots []string `json:"snapshots,omitempty"`
	// Asks are the services that are asked before their containers are
	// stopped. Compute leaves it empty: it takes what runs, not only what
	// differs.
	Asks    []Ask    `json:"asks,omitempty"`
	Changes []Change `json:"changes"`
}

// Source is the read-only engine capability required for planning.
type Source interface {
	InspectConfig(context.Context, string) (*orchestrator.LiveConfig, error)
	LocalImageID(context.Context, string, string) (string, error)
	ListStack(context.Context, string) ([]string, error)
	ServiceStatus(context.Context, string) (*orchestrator.ContainerStatus, error)
	InspectNetwork(context.Context, string) (*orchestrator.NetworkInfo, error)
	PlanVolume(context.Context, string, string, config.VolumeDeclaration) (string, error)
	PlanNetwork(context.Context, string, config.ResolvedNetwork) (string, error)
	CheckNetworkAttachments(string, int) error
	CheckNetworkAddressing(context.Context, string, []config.ResolvedNetwork) error
	CheckDevices(context.Context, string, []config.Device) error
}

// Compute compares the stack with what the engine has. It changes nothing.
func Compute(ctx context.Context, cfg *config.DillConfig, engine Source, stackName string) (*Plan, error) {
	if config.RejectUnresolvedSecretDelivery(cfg) != nil {
		return nil, config.ErrSecretUnavailable
	}
	engine = &oneReading{Source: engine}
	changes, err := planServices(ctx, cfg, engine, stackName)
	if err != nil {
		return nil, err
	}
	p := &Plan{Changes: changes}
	p.PopulateHooks(cfg)
	if err := p.planVolumes(ctx, cfg, engine, stackName); err != nil {
		return nil, err
	}
	if err := p.planNetworks(ctx, cfg, engine, stackName); err != nil {
		return nil, err
	}
	return p, nil
}

// planVolumes checks every job's volumes with the services'. PopulateHooks
// lists those of the jobs that the plan runs.
func (p *Plan) planVolumes(ctx context.Context, cfg *config.DillConfig, engine Source, stackName string) error {
	actions := map[string]string{}
	p.jobVolumes = map[string][]VolumeAction{}
	// Services come first, so a volume is listed once for them.
	listed := map[string]bool{}
	for _, w := range cfg.StorageWorkloads() {
		mounts, err := w.Workload.NormalizedVolumes()
		if err != nil {
			return err
		}
		for _, m := range mounts {
			if m.Type != "volume" || m.Declaration == nil {
				continue
			}
			n := m.EngineName(stackName)
			if _, ok := actions[n]; !ok {
				if actions[n], err = engine.PlanVolume(ctx, n, stackName, *m.Declaration); err != nil {
					return err
				}
			}
			a := VolumeAction{n, actions[n]}
			switch {
			case w.Job:
				p.jobVolumes[w.Name] = append(p.jobVolumes[w.Name], a)
			case !listed[n]:
				listed[n] = true
				p.Volumes = append(p.Volumes, a)
			}
		}
	}
	sort.Slice(p.Volumes, func(i, j int) bool { return p.Volumes[i].Name < p.Volumes[j].Name })
	return nil
}

// planNetworks verifies every attached network before any mutation: external
// networks must exist, and an existing managed network must carry this stack's
// ownership labels, as must the one named after the stack when it is new. Every
// job's networks are checked with the services'. PopulateHooks lists those of
// the jobs that the plan runs.
func (p *Plan) planNetworks(ctx context.Context, cfg *config.DillConfig, engine Source, stackName string) error {
	p.Networks, p.jobNetworks = nil, map[string][]NetworkAction{}
	if cfg.UsesStackNetwork() {
		if err := orchestrator.CheckStackNetwork(ctx, engine, stackName); err != nil {
			return err
		}
	}
	actions := map[string]string{}
	// attached checks what one service or job joins and has of the host.
	attached := func(who, name string, nets []config.ResolvedNetwork, devices []config.Device, list func(NetworkAction)) error {
		if err := engine.CheckNetworkAttachments(name, len(nets)); err != nil {
			return err
		}
		if err := engine.CheckNetworkAddressing(ctx, name, nets); err != nil {
			return err
		}
		if err := engine.CheckDevices(ctx, name, devices); err != nil {
			return err
		}
		for _, r := range nets {
			if r.Implicit {
				continue
			}
			if _, ok := actions[r.EngineName]; !ok {
				a, err := engine.PlanNetwork(ctx, stackName, r)
				if err != nil {
					return fmt.Errorf("%s %q: %w", who, name, err)
				}
				actions[r.EngineName] = a
			}
			list(NetworkAction{Name: r.EngineName, Action: actions[r.EngineName]})
		}
		return nil
	}
	listed := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(cfg.Services)) {
		nets, err := cfg.Services[name].ResolveNetworks(stackName, name)
		if err != nil {
			return err
		}
		if err := attached("service", name, nets, cfg.Services[name].Devices, func(a NetworkAction) {
			if !listed[a.Name] {
				listed[a.Name] = true
				p.Networks = append(p.Networks, a)
			}
		}); err != nil {
			return err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Jobs)) {
		nets, err := cfg.Jobs[name].ResolveNetworks(stackName)
		if err != nil {
			return err
		}
		if err := attached("job", name, nets, cfg.Jobs[name].Devices, func(a NetworkAction) {
			p.jobNetworks[name] = append(p.jobNetworks[name], a)
		}); err != nil {
			return orchestrator.ForJob(err, name)
		}
	}
	return nil
}

// planServices is what has to happen to each service, and to each container of
// the stack that no service asks for, by name.
func planServices(ctx context.Context, cfg *config.DillConfig, engine Source, stackName string) ([]Change, error) {
	var changes []Change
	stoppedOwners := map[string]bool{}
	desiredContainers := make(map[string]bool, len(cfg.Services))
	for name, svc := range cfg.Services {
		desiredContainers[svc.EffectiveContainerName(stackName, name)] = true
		change, ownerStopped, err := planService(ctx, cfg, engine, stackName, name)
		if err != nil {
			return nil, err
		}
		changes = append(changes, change)
		if ownerStopped {
			stoppedOwners[svc.NetworkOwner] = true
		}
	}
	for i, c := range changes {
		if stoppedOwners[c.Service] && c.Kind == KindNoop {
			changes[i].Kind = KindRecreate
			changes[i].Diffs = append(changes[i].Diffs, FieldDiff{Field: "network", Before: "shared with a stopped service", After: "replace that service first"})
		}
	}
	orphans, err := orphanChanges(ctx, engine, stackName, desiredContainers)
	if err != nil {
		return nil, err
	}
	changes = append(changes, orphans...)
	sort.Slice(changes, func(i, j int) bool { return changes[i].Service < changes[j].Service })
	return changes, nil
}

// planService compares one service with its container. ownerStopped says that
// the service whose network it shares has a container that does not run.
func planService(ctx context.Context, cfg *config.DillConfig, engine Source, stackName, name string) (change Change, ownerStopped bool, err error) {
	svc := cfg.Services[name]
	cn := svc.EffectiveContainerName(stackName, name)
	live, err := engine.InspectConfig(ctx, cn)
	if isNotFound(err) {
		diffs := append([]FieldDiff{}, variableDiffs(nil, secretVariables(svc))...)
		return Change{Service: name, Kind: KindCreate, Diffs: diffs}, false, nil
	}
	if err != nil {
		return Change{}, false, fmt.Errorf("inspect %s: %w", name, err)
	}
	if err := orchestrator.CheckOwnership(cn, stackName, name, live); err != nil {
		return Change{}, false, err
	}
	if _, marked := live.SystemLabels[orchestrator.SecretEnabledLabel]; marked && len(svc.Secrets) == 0 {
		return Change{}, false, config.ErrSecretUnavailable
	}
	localImageID, err := engine.LocalImageID(ctx, svc.ImageRef(), svc.Platform)
	if err != nil {
		return Change{}, false, fmt.Errorf("resolving local image for %s: %w", name, err)
	}
	if svc.NetworkOwner != "" {
		var id string
		if id, ownerStopped, err = networkOwner(ctx, cfg, engine, stackName, svc.NetworkOwner); err != nil {
			return Change{}, false, err
		}
		attached := *svc
		attached.NamespaceID = cmp.Or(id, svc.NamespaceID)
		svc = &attached
	}
	target, secrets := "", []config.ResolvedSecret(nil)
	if cfg.Files != nil {
		target, secrets = config.SecretFileTarget, cfg.Files.Mounts[name]
	}
	diffs, err := diffConfigsChecked(name, svc, live, localImageID, stackName, target, secrets)
	if err != nil {
		return Change{}, false, fmt.Errorf("diff %s: %w", name, err)
	}
	digest, err := config.DownHookDigest(cfg, name)
	if err != nil {
		return Change{}, false, err
	}
	if digest != live.SystemLabels[config.DownHookLabel] {
		diffs = append(diffs, FieldDiff{Field: "downHooks", Before: "previous definition", After: "changed definition"})
	}
	// An unreadable volume refuses a replacement, not an unchanged service.
	carried, err := orchestrator.CarriedVolumes(svc, live)
	if err != nil && len(diffs) > 0 {
		return Change{}, false, fmt.Errorf("service %q: %w", name, err)
	}
	change = Change{Service: name, Kind: KindNoop, Diffs: diffs}
	if len(diffs) > 0 {
		change.Kind = KindRecreate
	}
	for _, v := range carried {
		change.Kept = append(change.Kept, KeptVolume{Name: v.Source, Target: v.Target})
	}
	return change, ownerStopped, nil
}

// networkOwner is the ID of the owner's container, empty if there is none yet,
// and whether it is stopped.
func networkOwner(ctx context.Context, cfg *config.DillConfig, engine Source, stackName, owner string) (id string, stopped bool, err error) {
	svc := cfg.Services[owner]
	if svc == nil {
		return "", false, fmt.Errorf("absent network owner")
	}
	cn := svc.EffectiveContainerName(stackName, owner)
	live, err := engine.InspectConfig(ctx, cn)
	if isNotFound(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if err := orchestrator.CheckOwnership(cn, stackName, owner, live); err != nil {
		return "", false, err
	}
	if live.ID == "" {
		return "", false, fmt.Errorf("network owner ID unknown")
	}
	st, err := engine.ServiceStatus(ctx, live.ID)
	if err != nil {
		return "", false, err
	}
	if st == nil {
		return "", false, fmt.Errorf("network owner state unknown")
	}
	// An owner between two restarts counts as running: replacing its consumers
	// would not stop it crashing.
	switch {
	case st.State == "running", orchestrator.RestartPending(st.State, live.RestartPolicy):
		return live.ID, false, nil
	case st.State == "exited", st.State == "stopped", st.State == "configured", st.State == "created":
		return live.ID, true, nil
	}
	return "", false, fmt.Errorf("network owner %q is not available for reconciliation", owner)
}

func orphanChanges(ctx context.Context, engine Source, stackName string, desiredContainers map[string]bool) ([]Change, error) {
	liveNames, err := engine.ListStack(ctx, stackName)
	if err != nil {
		return nil, fmt.Errorf("list stack: %w", err)
	}
	var changes []Change
	for _, cn := range liveNames {
		if desiredContainers[cn] {
			continue
		}
		if original, _, ok := orchestrator.ParsePreviousName(cn); ok {
			// Planning past it would create a service anew while its previous
			// container, and the data only that one holds, is set aside.
			return nil, fmt.Errorf("%w: container %s is the previous one of %s; if no update is running, settle it with dill recover", orchestrator.ErrInterruptedUpdate, cn, original)
		}
		live, err := engine.InspectConfig(ctx, cn)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return nil, context.Canceled
			}
			if errors.Is(err, context.DeadlineExceeded) {
				return nil, context.DeadlineExceeded
			}
			if errors.Is(err, orchestrator.ErrNotFound) {
				return nil, fmt.Errorf("stack container inspection: %w", orchestrator.ErrNotFound)
			}
			if errors.Is(err, fs.ErrPermission) {
				return nil, fmt.Errorf("stack container inspection: %w", fs.ErrPermission)
			}
			return nil, errors.New("stack container inspection unavailable")
		}
		if live == nil {
			return nil, errors.New("stack container inspection unavailable")
		}
		if _, marked := live.SystemLabels[orchestrator.SecretEnabledLabel]; marked {
			return nil, config.ErrSecretUnavailable
		}
		// ListStack and InspectConfig are separate observations. Never propose
		// removal if the name now refers to a foreign container.
		if orchestrator.CheckOwnership(cn, stackName, live.SystemLabels["dill.service"], live) != nil {
			return nil, fmt.Errorf("stack container inspection: %w", orchestrator.ErrOwnershipConflict)
		}
		changes = append(changes, Change{Service: cn, Kind: KindRemove, Diffs: []FieldDiff{}})
	}

	return changes, nil
}

func isNotFound(err error) bool {
	return errors.Is(err, orchestrator.ErrNotFound)
}
