package plan

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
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
	for _, phase := range []string{"beforeUp", "afterUp"} {
		ids := map[string]int{}
		for _, ch := range p.Changes {
			svc := cfg.Services[ch.Service]
			if svc == nil {
				continue
			}
			for _, j := range config.MatchedJobs(svc.Hooks, phase, ch.Kind.HookChange()) {
				i, ok := ids[j]
				if !ok {
					i = len(p.Hooks)
					ids[j] = i
					p.Hooks = append(p.Hooks, HookStep{Phase: phase, Job: j, Manual: cfg.Jobs[j] != nil && cfg.Jobs[j].Manual()})
				}
				p.Hooks[i].Services = append(p.Hooks[i].Services, ch.Service)
			}
		}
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

type VolumeAction struct {
	Name   string `json:"name"`
	Action string `json:"action"`
}

// NetworkAction reports what Dill will do with a declared network.
type NetworkAction struct {
	Name   string `json:"name"`
	Action string `json:"action"` // "create managed", "create managed internal", "reuse managed" or "reuse external"
}

type Plan struct {
	jobVolumes map[string][]VolumeAction // by job

	Volumes  []VolumeAction  `json:"volumes,omitempty"`
	Networks []NetworkAction `json:"networks,omitempty"`
	Hooks    []HookStep      `json:"hooks,omitempty"`
	// Snapshots are the services whose data is saved before they are replaced.
	Snapshots []string `json:"snapshots,omitempty"`
	Changes   []Change `json:"changes"`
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

func Compute(ctx context.Context, cfg *config.DillConfig, engine Source, stackName string) (*Plan, error) {
	if config.RejectUnresolvedSecretDelivery(cfg) != nil {
		return nil, config.ErrSecretUnavailable
	}
	var mounts map[string][]config.ResolvedSecret
	target := ""
	if cfg.Files != nil {
		mounts, target = cfg.Files.Mounts, config.SecretFileTarget
	}
	p, err := compute(ctx, cfg, engine, stackName, nil, mounts, target)
	if err != nil {
		return nil, err
	}
	actions := map[string]string{}
	p.jobVolumes = map[string][]VolumeAction{}
	// Services come first, so a volume is listed once for them.
	listed := map[string]bool{}
	list := func(w config.StorageWorkload, a VolumeAction) {
		switch {
		case w.Job:
			p.jobVolumes[w.Name] = append(p.jobVolumes[w.Name], a)
		case !listed[a.Name]:
			listed[a.Name] = true
			p.Volumes = append(p.Volumes, a)
		}
	}
	// Every job's volumes are checked with the services'. PopulateHooks lists
	// those of the jobs that the plan runs.
	for _, w := range cfg.StorageWorkloads() {
		mounts, err := w.Workload.NormalizedVolumes()
		if err != nil {
			return nil, err
		}
		for _, m := range mounts {
			if m.Type != "volume" || m.Declaration == nil {
				continue
			}
			n := m.EngineName(stackName)
			if a, ok := actions[n]; ok {
				list(w, VolumeAction{n, a})
				continue
			}
			a, err := engine.PlanVolume(ctx, n, stackName, *m.Declaration)
			if err != nil {
				return nil, err
			}
			actions[n] = a
			list(w, VolumeAction{n, a})
		}
	}
	sort.Slice(p.Volumes, func(i, j int) bool { return p.Volumes[i].Name < p.Volumes[j].Name })
	if p.Networks, err = planNetworks(ctx, cfg, engine, stackName); err != nil {
		return nil, err
	}
	return p, nil
}

// planNetworks verifies every attached network before any mutation: external
// networks must exist, and an existing managed network must carry this stack's
// ownership labels, as must the one named after the stack when it is new.
func planNetworks(ctx context.Context, cfg *config.DillConfig, engine Source, stackName string) ([]NetworkAction, error) {
	seen := map[string]bool{}
	var out []NetworkAction
	if slices.ContainsFunc(cfg.StorageWorkloads(), func(w config.StorageWorkload) bool {
		return w.Workload != nil && w.Workload.OnStackNetwork()
	}) {
		if err := orchestrator.CheckStackNetwork(ctx, engine, stackName); err != nil {
			return nil, err
		}
	}
	names := make([]string, 0, len(cfg.Services))
	for name := range cfg.Services {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		nets, err := cfg.Services[name].ResolveNetworks(stackName, name)
		if err != nil {
			return nil, err
		}
		if err := engine.CheckNetworkAttachments(name, len(nets)); err != nil {
			return nil, err
		}
		if err := engine.CheckNetworkAddressing(ctx, name, nets); err != nil {
			return nil, err
		}
		if err := engine.CheckDevices(ctx, name, cfg.Services[name].Devices); err != nil {
			return nil, err
		}
		for _, r := range nets {
			if r.Implicit || seen[r.EngineName] {
				continue
			}
			seen[r.EngineName] = true
			a, err := engine.PlanNetwork(ctx, stackName, r)
			if err != nil {
				return nil, fmt.Errorf("service %q: %w", name, err)
			}
			out = append(out, NetworkAction{Name: r.EngineName, Action: a})
		}
	}
	return out, nil
}

func compute(ctx context.Context, cfg *config.DillConfig, engine Source, stackName string, selected map[string]bool, mounts map[string][]config.ResolvedSecret, target string) (*Plan, error) {
	return computeMode(ctx, cfg, engine, stackName, selected, mounts, target, false)
}
func computeMode(ctx context.Context, cfg *config.DillConfig, engine Source, stackName string, selected map[string]bool, mounts map[string][]config.ResolvedSecret, target string, broker bool) (*Plan, error) {
	var changes []Change
	stoppedOwners := map[string]bool{}
	desiredContainers := make(map[string]bool, len(cfg.Services))
	for name, svc := range cfg.Services {
		cn := svc.EffectiveContainerName(stackName, name)
		// Even an unselected service is never an orphan.
		desiredContainers[cn] = true
		if selected != nil && !selected[name] {
			continue
		}
		live, err := engine.InspectConfig(ctx, cn)
		if err != nil {
			if isNotFound(err) {
				changes = append(changes, Change{Service: name, Kind: KindCreate, Diffs: []FieldDiff{}})
				continue
			}
			return nil, fmt.Errorf("inspect %s: %w", name, err)
		}

		if err := orchestrator.CheckOwnership(cn, stackName, name, live); err != nil {
			return nil, err
		}

		if _, marked := live.SystemLabels[orchestrator.SecretEnabledLabel]; marked && len(svc.Secrets) == 0 && !broker {
			return nil, config.ErrSecretUnavailable
		}
		localImageID, err := engine.LocalImageID(ctx, svc.ImageRef(), svc.Platform)
		if err != nil {
			return nil, fmt.Errorf("resolving local image for %s: %w", name, err)
		}

		if owner := svc.NetworkOwner; owner != "" {
			if selected != nil || broker {
				return nil, fmt.Errorf("network sharing requires ordinary deployment")
			}
			other := cfg.Services[owner]
			if other == nil {
				return nil, fmt.Errorf("absent network owner")
			}
			ownerName := other.EffectiveContainerName(stackName, owner)
			parent, err := engine.InspectConfig(ctx, ownerName)
			cp := *svc
			if err != nil {
				if !isNotFound(err) {
					return nil, err
				}
			} else {
				if err := orchestrator.CheckOwnership(ownerName, stackName, owner, parent); err != nil {
					return nil, err
				}
				if parent.ID == "" {
					return nil, fmt.Errorf("network owner ID unknown")
				}
				st, err := engine.ServiceStatus(ctx, parent.ID)
				if err != nil {
					return nil, err
				}
				if st == nil {
					return nil, fmt.Errorf("network owner state unknown")
				}
				// An owner between two restarts counts as running: replacing
				// its consumers would not stop it crashing.
				switch {
				case st.State == "running", orchestrator.RestartPending(st.State, parent.RestartPolicy):
				case st.State == "exited", st.State == "stopped", st.State == "configured", st.State == "created":
					stoppedOwners[owner] = true
				default:
					return nil, fmt.Errorf("network owner %q is not available for reconciliation", owner)
				}
				cp.NamespaceID = parent.ID
			}
			svc = &cp
		}
		diffs, err := diffConfigsChecked(name, svc, live, localImageID, stackName, target, mounts[name])
		if err != nil {
			return nil, fmt.Errorf("diff %s: %w", name, err)
		}
		digest, err := config.DownHookDigest(cfg, name)
		if err != nil {
			return nil, err
		}
		if digest != live.SystemLabels[config.DownHookLabel] {
			diffs = append(diffs, FieldDiff{Field: "downHooks", Before: "previous definition", After: "changed definition"})
		}
		// An unreadable volume refuses a replacement, not an unchanged service.
		carried, err := orchestrator.CarriedVolumes(svc, live)
		if err != nil && len(diffs) > 0 {
			return nil, fmt.Errorf("service %q: %w", name, err)
		}
		var kept []KeptVolume
		for _, v := range carried {
			kept = append(kept, KeptVolume{Name: v.Source, Target: v.Target})
		}
		if len(diffs) == 0 {
			changes = append(changes, Change{Service: name, Kind: KindNoop, Kept: kept})
		} else {
			changes = append(changes, Change{Service: name, Kind: KindRecreate, Diffs: diffs, Kept: kept})
		}
	}

	for i, c := range changes {
		if stoppedOwners[c.Service] && c.Kind == KindNoop {
			changes[i].Kind = KindRecreate
			changes[i].Diffs = append(changes[i].Diffs, FieldDiff{Field: "networkOwnerState", Before: "stopped", After: "replace before reattaching consumers"})
		}
	}

	orphans, err := orphanChanges(ctx, engine, stackName, desiredContainers)
	if err != nil {
		return nil, err
	}
	changes = append(changes, orphans...)

	// Sort for deterministic output.
	sort.Slice(changes, func(i, j int) bool {
		return changes[i].Service < changes[j].Service
	})

	p := &Plan{Changes: changes}
	p.PopulateHooks(cfg)
	return p, nil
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
