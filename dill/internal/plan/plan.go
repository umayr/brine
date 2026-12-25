package plan

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/docker/go-units"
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
			if svc == nil || (ch.Kind != KindCreate && ch.Kind != KindRecreate) {
				continue
			}
			change := "create"
			if ch.Kind == KindRecreate {
				change = "replace"
			}
			for _, j := range config.MatchedJobs(svc.Hooks, phase, change) {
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
	LocalImageID(context.Context, string) (string, error)
	ListStack(context.Context, string) ([]string, error)
}

func Compute(ctx context.Context, cfg *config.DillConfig, engine Source, stackName string) (*Plan, error) {
	if config.RejectUnresolvedSecretDelivery(ctx, cfg) != nil {
		return nil, config.ErrSecretUnavailable
	}
	var mounts map[string][]config.ResolvedSecret
	target := ""
	if files, ok := config.SecretFilesFrom(ctx); ok {
		mounts, target = files.Mounts, config.SecretFileTarget
	}
	p, err := compute(ctx, cfg, engine, stackName, nil, mounts, target)
	if err != nil {
		return nil, err
	}
	claims := map[string]string{}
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
			if m.Type != "volume" {
				continue
			}
			n := m.EngineName(stackName)
			if n == "" {
				continue
			}
			if prior, ok := claims[n]; ok && prior != m.Source && len(cfg.Volumes) > 0 {
				return nil, fmt.Errorf("ambiguous volume identity %q", n)
			}
			claims[n] = m.Source
			if m.Declaration == nil {
				continue
			}
			if a, ok := actions[n]; ok {
				list(w, VolumeAction{n, a})
				continue
			}
			v, ok := engine.(interface {
				PlanVolume(context.Context, string, string, config.VolumeDeclaration) (string, error)
			})
			if !ok {
				return nil, fmt.Errorf("cannot verify declared volumes")
			}
			a, err := v.PlanVolume(ctx, n, stackName, *m.Declaration)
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
		if c, ok := engine.(interface {
			CheckNetworkAttachments(string, int) error
		}); ok {
			if err := c.CheckNetworkAttachments(name, len(nets)); err != nil {
				return nil, err
			}
		}
		if c, ok := engine.(interface {
			CheckNetworkAddressing(context.Context, string, []config.ResolvedNetwork) error
		}); ok {
			if err := c.CheckNetworkAddressing(ctx, name, nets); err != nil {
				return nil, err
			}
		}
		if c, ok := engine.(interface {
			CheckDevices(context.Context, string, []config.Device) error
		}); ok {
			if err := c.CheckDevices(ctx, name, cfg.Services[name].Devices); err != nil {
				return nil, err
			}
		}
		for _, r := range nets {
			if r.Implicit || seen[r.EngineName] {
				continue
			}
			seen[r.EngineName] = true
			v, ok := engine.(interface {
				PlanNetwork(context.Context, string, config.ResolvedNetwork) (string, error)
			})
			if !ok {
				return nil, fmt.Errorf("cannot verify declared networks")
			}
			a, err := v.PlanNetwork(ctx, stackName, r)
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
		localImageID, err := engine.LocalImageID(orchestrator.WithPlatform(ctx, svc.Platform), svc.ImageRef())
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
				statusSource, ok := engine.(interface {
					ServiceStatus(context.Context, string) (*orchestrator.ContainerStatus, error)
				})
				if !ok {
					return nil, fmt.Errorf("network owner state cannot be verified")
				}
				st, err := statusSource.ServiceStatus(ctx, parent.ID)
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

// diffConfigs compares desired service config against live container config
// and returns a list of field-level diffs.
func diffConfigs(name string, svc *config.Service, live *orchestrator.LiveConfig, localImageID, stackName string) ([]FieldDiff, error) {
	return diffConfigsChecked(name, svc, live, localImageID, stackName, "", nil)
}
func diffConfigsChecked(name string, svc *config.Service, live *orchestrator.LiveConfig, localImageID, stackName, target string, secrets []config.ResolvedSecret) ([]FieldDiff, error) {
	var diffs []FieldDiff
	if live.CapSets != nil {
		restated := *live
		restated.CapAdd, restated.CapDrop = podmanCapDiff(svc, live.CapSets)
		live = &restated
	}

	// Target files, as opposed to broker delivery.
	fileMode := target == config.SecretFileTarget
	_, hadFiles := live.SystemLabels[orchestrator.SecretFilesLabel]
	wantHash, err := config.SecretServiceConfigHash(stackName, name, svc, target, secrets)
	if err != nil {
		return nil, fmt.Errorf("hashing desired config: %w", err)
	}
	gotHash := live.SystemLabels["dill.config-hash"]
	// A hash over secret file content is never rendered; it is reported as
	// secret_files below unless another difference already explains it.
	filesChanged := false
	if (gotHash != "" || len(svc.Secrets) > 0) && gotHash != wantHash {
		if hadFiles || (fileMode && len(svc.Secrets) > 0) {
			filesChanged = true
		} else if len(svc.Secrets) > 0 {
			diffs = append(diffs, FieldDiff{Field: "secret_references", Before: "previous", After: "changed"})
			for _, r := range secrets {
				diffs = append(diffs, FieldDiff{Field: "secret." + r.Name, Before: "previous", After: r.Revision})
			}
		} else {
			diffs = append(diffs, FieldDiff{Field: "config_hash", Before: gotHash, After: wantHash})
		}
	}

	// Guarded creates use a metadata-checked immutable ID, but the desired
	// hash deliberately retains the original image reference. Accept that
	// representation only with matching desired provenance, an actual pinned
	// live content ID, and known desired content. Reference/config changes
	// must not be hidden merely because two tags resolve to the same image.
	pinnedReference := gotHash != "" && gotHash == wantHash &&
		immutableImageID(live.Image) && immutableImageID(live.ImageID) && immutableImageID(localImageID) &&
		normalizeImageID(live.Image) == normalizeImageID(live.ImageID)
	if svc.PinnedImage != "" {
		// Only the content matters: a container may have been created from
		// the reference or from an ID, and the hash covers the reference.
		if want, got := normalizeImageID(localImageID), normalizeImageID(live.ImageID); want != got {
			diffs = append(diffs, FieldDiff{Field: "image_id", Before: shortImageID(got), After: shortImageID(want)})
		}
	} else if svc.Image != live.Image && !pinnedReference {
		diffs = append(diffs, FieldDiff{Field: "image", Before: live.Image, After: svc.Image})
	} else if want, got := normalizeImageID(localImageID), normalizeImageID(live.ImageID); want != "" && got != "" && want != got {
		// Same tag, different local image: the registry tag moved or the image
		// was rebuilt locally. Recreate so the container picks it up.
		diffs = append(diffs, FieldDiff{Field: "image_id", Before: shortImageID(got), After: shortImageID(want)})
	}

	// What only the container has was taken out of the recipe if the recipe
	// changed. Otherwise an engine or an image added it.
	edited := gotHash != "" && gotHash != wantHash

	// env
	for k, want := range svc.Environment {
		got, exists := live.Env[k]
		if !exists || want != got {
			// Values are never rendered: keys and change kind only.
			before, after := RedactValue(got), RedactValue(want)
			if !exists {
				before = "[unset]"
			}
			diffs = append(diffs, FieldDiff{Field: "env." + k, Before: before, After: after})
		}
	}
	for k, got := range live.Env {
		inherited, exists := live.ImageEnv[k]
		if _, wanted := svc.Environment[k]; !edited || wanted || exists && inherited == got {
			continue
		}
		after := "[unset]"
		if exists {
			after = cmp.Or(RedactValue(inherited), "[empty]")
		}
		diffs = append(diffs, FieldDiff{Field: "env." + k, Before: cmp.Or(RedactValue(got), "[empty]"), After: after})
	}

	// ports
	desiredPorts, err := config.NormalizePorts(svc.Ports)
	if err != nil {
		return nil, fmt.Errorf("normalizing ports: %w", err)
	}
	diffs = append(diffs, diffPorts(desiredPorts, live.Ports)...)

	// volumes
	desiredVols, err := svc.NormalizedVolumes()
	if err != nil {
		return nil, fmt.Errorf("normalizing volumes: %w", err)
	}
	desiredVols = config.ResolveVolumes(desiredVols, stackName)
	if !live.RelabelKnown {
		for i := range desiredVols {
			desiredVols[i].Relabel = ""
		}
	}
	liveVolumes := live.Volumes
	_, marked := live.SystemLabels[orchestrator.SecretEnabledLabel]
	if len(svc.Secrets) > 0 || marked || hadFiles {
		if !live.MountsKnown || (live.UserNSMode != "" && live.UserNSMode != "host") || len(live.UIDMap) > 0 || len(live.GIDMap) > 0 {
			return nil, config.ErrSecretUnavailable
		}
		ordinary, changed := secretMountDrift(secrets, desiredVols, withoutImageParents(live))
		liveVolumes = ordinary
		labelled := live.SystemLabels[orchestrator.SecretEnabledLabel] == "true"
		if fileMode {
			labelled = hadFiles && !marked
		}
		if changed || (len(svc.Secrets) > 0 && !labelled) || (len(svc.Secrets) == 0 && (marked || hadFiles)) {
			diffs = append(diffs, FieldDiff{Field: "secret_mounts", Before: "previous", After: "checked configuration"})
		}
	}
	// What the engine added by itself is not drift. A recipe that asks for a
	// propagation is still compared with what the container has.
	liveVolumes = slices.Clone(liveVolumes)
	for i, v := range liveVolumes {
		if live.AddedPropagation[v.Target] && slices.ContainsFunc(desiredVols, func(d config.VolumeMount) bool {
			return d.Target == v.Target && d.Propagation == ""
		}) {
			liveVolumes[i].Propagation = ""
		}
	}
	// Tmpfs mounts are compared separately from their inspected options. Podman
	// does not list them among the mounts at all.
	volumeDiffs := diffVolumes(withoutTmpfs(desiredVols), withoutTmpfs(liveVolumes))
	volumeDiffs = append(volumeDiffs, diffTmpfs(desiredVols, live)...)
	if edited {
		volumeDiffs = append(volumeDiffs, removedMounts(desiredVols, liveVolumes, live)...)
	}
	if len(svc.Secrets) > 0 || marked || hadFiles {
		// A stale/moved secret bind can occupy an ordinary target. Never render
		// any live mount source inventory from a secret-marked service.
		for i := range volumeDiffs {
			if volumeDiffs[i].Before != "" {
				volumeDiffs[i].Before = "previous mount"
			}
			if volumeDiffs[i].After != "" {
				volumeDiffs[i].After = "configured mount"
			}
		}
	}
	diffs = append(diffs, volumeDiffs...)

	// restart policy
	wantRestart := normalizeRestart(svc.Restart)
	gotRestart := normalizeRestart(live.RestartPolicy)
	if wantRestart != gotRestart || svc.RetryLimit() != live.RestartRetries {
		diffs = append(diffs, FieldDiff{Field: "restart", Before: restartDisplay(live.RestartPolicy, live.RestartRetries), After: restartDisplay(svc.Restart, svc.RetryLimit())})
	}

	// networkMode — treat "", "bridge", "default" as equivalent.
	// Docker sets NetworkMode="bridge" on containers attached to a user-defined
	// network even when the user didn't specify a mode.
	if svc.NetworkOwner != "" {
		if svc.NamespaceID == "" || live.NetworkMode != "container:"+svc.NamespaceID {
			diffs = append(diffs, FieldDiff{Field: "networkOwner", Before: live.NetworkMode, After: svc.NetworkOwner})
		}
	} else if len(svc.Networks) > 0 {
		// The primary network is reported as the mode; attachments are diffed below.
	} else if normalizeNetworkMode(svc.NetworkMode) != normalizeNetworkMode(live.NetworkMode) {
		diffs = append(diffs, FieldDiff{Field: "networkMode", Before: live.NetworkMode, After: svc.NetworkMode})
	}

	diffs = append(diffs, diffNetworks(name, svc, live, stackName, gotHash != wantHash)...)

	// user: the engine gives a container whose recipe names none the image's.
	wantUser := svc.User
	if wantUser == "" && live.User != "" {
		wantUser = live.ImageUser
	}
	if wantUser != live.User {
		diffs = append(diffs, FieldDiff{Field: "user", Before: live.User, After: wantUser})
	}

	// health_test: a check the container inherited from its image is not drift.
	if svc.HealthCheck != nil {
		test, err := config.NormalizeHealthCheckTest(svc.HealthCheck.Test)
		if err == nil {
			wantHealth := strings.Join(test, " ")
			gotHealth := strings.Join(live.HealthTest, " ")
			if wantHealth != gotHealth {
				diffs = append(diffs, FieldDiff{Field: "health_test", Before: gotHealth, After: wantHealth})
			}
		}
	} else if len(live.HealthTest) > 0 && !slices.Equal(live.HealthTest, live.ImageHealthTest) {
		diffs = append(diffs, FieldDiff{Field: "health_test", Before: strings.Join(live.HealthTest, " "), After: ""})
	}

	// command — only diff when desired config specifies one; empty means "use image default"
	if len(svc.Entrypoint) > 0 && !slices.Equal(svc.Entrypoint, live.Entrypoint) {
		diffs = append(diffs, FieldDiff{Field: "entrypoint", Before: fmt.Sprintf("%q", live.Entrypoint), After: fmt.Sprintf("%q", svc.Entrypoint)})
	}
	if len(svc.Command) > 0 {
		wantCmd := strings.Join(svc.Command, " ")
		gotCmd := strings.Join(live.Command, " ")
		if wantCmd != gotCmd {
			diffs = append(diffs, FieldDiff{Field: "command", Before: gotCmd, After: wantCmd})
		}
	}

	// capAdd — order-independent set comparison
	if !stringSetsEqual(svc.CapAdd, live.CapAdd) {
		diffs = append(diffs, FieldDiff{
			Field:  "capAdd",
			Before: strings.Join(sortedStrings(live.CapAdd), ","),
			After:  strings.Join(sortedStrings(svc.CapAdd), ","),
		})
	}

	// init
	if svc.Privileged != live.Privileged {
		diffs = append(diffs, FieldDiff{Field: "privileged", Before: fmt.Sprint(live.Privileged), After: fmt.Sprint(svc.Privileged)})
	}
	wantInit := svc.Init != nil && *svc.Init
	if wantInit != live.Init {
		diffs = append(diffs, FieldDiff{
			Field:  "init",
			Before: formatBool(live.Init),
			After:  formatBool(wantInit),
		})
	}

	// cpuset
	liveCpuset := live.Cpuset
	if canon, err := config.CanonicalCpuset(liveCpuset); err == nil {
		liveCpuset = canon
	}
	if string(svc.Cpuset) != liveCpuset {
		diffs = append(diffs, FieldDiff{Field: "cpuset", Before: live.Cpuset, After: string(svc.Cpuset)})
	}

	resources, err := config.NormalizeResources(svc)
	if err != nil {
		return nil, fmt.Errorf("normalizing resources: %w", err)
	}
	// Unset/zero resources defer to engine defaults (notably Podman's PID
	// limit). Compare only explicitly requested limits, and those an edited
	// recipe no longer asks for.
	for _, field := range []struct {
		name string
		want int64
		got  int64
	}{
		{"memLimit", resources.Memory, live.Resources.Memory},
		{"memReservation", resources.MemoryReservation, live.Resources.MemoryReservation},
		{"cpus", resources.NanoCPUs, live.Resources.NanoCPUs},
		{"cpuShares", resources.CPUShares, live.Resources.CPUShares},
		{"pidsLimit", resources.PidsLimit, live.Resources.PidsLimit},
	} {
		if field.want == 0 {
			// Podman sets a process limit of its own.
			if edited && field.got > 0 && field.name != "pidsLimit" {
				diffs = append(diffs, FieldDiff{Field: field.name, Before: formatResourceValue(field.name, field.got)})
			}
			continue
		}
		// Engines represent unlimited PIDs as either zero or -1.
		if field.name == "pidsLimit" && field.want == -1 && field.got <= 0 {
			continue
		}
		if field.want != field.got {
			diffs = append(diffs, FieldDiff{
				Field:  field.name,
				Before: formatResourceValue(field.name, field.got),
				After:  formatResourceValue(field.name, field.want),
			})
		}
	}

	diffs = append(diffs, diffProcessFields(svc, live)...)
	diffs = append(diffs, diffRuntimeFields(svc, live, gotHash == wantHash)...)

	// user_labels
	for k, want := range svc.Labels {
		got, exists := live.UserLabels[k]
		if !exists {
			diffs = append(diffs, FieldDiff{Field: "label." + k, Before: "", After: want})
		} else if want != got {
			diffs = append(diffs, FieldDiff{Field: "label." + k, Before: got, After: want})
		}
	}
	for k, got := range live.UserLabels {
		inherited, exists := live.ImageLabels[k]
		if _, wanted := svc.Labels[k]; !edited || wanted || exists && inherited == got {
			continue
		}
		diffs = append(diffs, FieldDiff{Field: "label." + k, Before: cmp.Or(got, "[empty]"), After: inherited})
	}

	if filesChanged && len(diffs) == 0 {
		diffs = append(diffs, FieldDiff{Field: "secret_files", Before: "previous", After: "changed"})
	}

	// Sort diffs for deterministic output.
	sort.Slice(diffs, func(i, j int) bool {
		return diffs[i].Field < diffs[j].Field
	})

	return diffs, nil
}

// diffNetworks reports which networks (and aliases) a service gains or loses.
// Services without declared attachments keep the implicit stack network; they
// only get a network diff when their definition changed and the live container
// is attached somewhere else, which explains a removed attachment.
func diffNetworks(name string, svc *config.Service, live *orchestrator.LiveConfig, stack string, hashChanged bool) []FieldDiff {
	if !live.NetworksKnown || svc.NetworkOwner != "" || svc.NetworkMode != "" {
		return nil
	}
	resolved, err := svc.ResolveNetworks(stack, name)
	if err != nil {
		return nil
	}
	want := map[string]string{}
	fixed := map[string]config.ResolvedNetwork{}
	if len(resolved) == 0 {
		if !hashChanged {
			return nil
		}
		want[stack] = formatAttachment(nil)
	}
	for _, r := range resolved {
		want[r.EngineName] = formatAttachment(r.ExplicitAliases(name)) + formatAddresses(r.IPv4Address, r.IPv6Address, r.MACAddress)
		fixed[r.EngineName] = r
	}
	// The service name is an implicit alias everywhere except on declared external networks.
	external := map[string]bool{}
	explicit := map[string][]string{}
	for _, r := range resolved {
		external[r.EngineName] = r.External
		explicit[r.EngineName] = r.ExplicitAliases(name)
	}
	liveMap := map[string]string{}
	for _, a := range live.Attachments {
		var aliases []string
		for _, alias := range a.Aliases {
			if alias == live.ID || (len(live.ID) >= 12 && alias == live.ID[:12]) || alias == live.InspectedName || (alias == name && !external[a.Network]) ||
				// Docker adds a configured hostname as an alias on every network.
				(svc.Hostname != "" && alias == svc.Hostname && !slices.Contains(explicit[a.Network], alias)) {
				continue
			}
			aliases = append(aliases, alias)
		}
		// Only what the recipe fixes is compared. An engine can leave it out, as
		// for a stopped container: then an unchanged recipe is taken as applied.
		r := fixed[a.Network]
		same := func(want, have string) string {
			if want == "" || have == "" && !hashChanged {
				return want
			}
			return have
		}
		liveMap[a.Network] = formatAttachment(aliases) +
			formatAddresses(same(r.IPv4Address, a.IPv4Address), same(r.IPv6Address, a.IPv6Address), same(r.MACAddress, strings.ToLower(a.MACAddress)))
	}
	if len(live.Attachments) == 0 {
		for _, n := range live.Networks {
			liveMap[n] = formatAttachment(nil)
			if len(resolved) == 0 {
				continue
			}
			// Aliases are unknown for adapters that only report names.
			if w, ok := want[n]; ok {
				liveMap[n] = w
			}
		}
	}
	var diffs []FieldDiff
	for n, w := range want {
		if g, ok := liveMap[n]; !ok {
			diffs = append(diffs, FieldDiff{Field: "network." + n, Before: "", After: w})
		} else if g != w {
			diffs = append(diffs, FieldDiff{Field: "network." + n, Before: g, After: w})
		}
	}
	for n, g := range liveMap {
		if _, ok := want[n]; !ok {
			diffs = append(diffs, FieldDiff{Field: "network." + n, Before: g, After: ""})
		}
	}
	return diffs
}

func formatAttachment(aliases []string) string {
	if len(aliases) == 0 {
		return "attached"
	}
	a := slices.Clone(aliases)
	sort.Strings(a)
	return "attached aliases=" + strings.Join(a, ",")
}

// Memory values are reported in bytes; CPUs use the same core units as Pkl.
func formatResourceValue(field string, value int64) string {
	if field == "cpus" {
		return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%d.%09d", value/1_000_000_000, value%1_000_000_000), "0"), ".")
	}
	return strconv.FormatInt(value, 10)
}

// RedactValue is what Dill renders in place of an environment value.
func RedactValue(v string) string {
	if v == "" {
		return ""
	}
	return "[redacted]"
}

// restartDisplay renders a policy and its retry limit the way engines spell it.
func restartDisplay(policy string, retries int) string {
	if retries == 0 {
		return policy
	}
	return fmt.Sprintf("%s:%d", policy, retries)
}

func normalizeRestart(r string) string {
	if r == "" || r == "no" {
		return "no"
	}
	return r
}

// formatAddresses is the fixed addresses of an attachment as a plan shows them.
func formatAddresses(ipv4, ipv6, mac string) string {
	var out strings.Builder
	for _, f := range [][2]string{{"ipv4Address", ipv4}, {"ipv6Address", ipv6}, {"macAddress", mac}} {
		if f[1] != "" {
			out.WriteString(" " + f[0] + "=" + f[1])
		}
	}
	return out.String()
}

// normalizeNetworkMode treats Docker's default bridge mode representations as
// equivalent to an unset network mode in the desired config.
func normalizeNetworkMode(m string) string {
	if m == "" || m == "bridge" || m == "default" {
		return ""
	}
	return m
}

// normalizeImageID strips the algorithm prefix so Docker and Podman IDs compare.
func normalizeImageID(id string) string {
	return strings.TrimPrefix(id, "sha256:")
}

// immutableImageID distinguishes a full engine content ID from a tag, short
// prefix or missing evidence. Both adapters use SHA-256 content identities.
func immutableImageID(id string) bool {
	id = normalizeImageID(id)
	if len(id) != 64 {
		return false
	}
	for _, c := range id {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// shortImageID returns the first 12 hex characters of an image ID for display.
func shortImageID(id string) string {
	id = normalizeImageID(id)
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// diffVolumes returns FieldDiff entries for the desired mounts that differ. For
// those only the container has, see removedMounts.
func diffVolumes(desired, live []config.VolumeMount) []FieldDiff {
	key := func(v config.VolumeMount) string { return v.Target }

	desiredSet := make(map[string]config.VolumeMount, len(desired))
	for _, v := range desired {
		desiredSet[key(v)] = v
	}
	liveSet := make(map[string]config.VolumeMount, len(live))
	for _, v := range live {
		liveSet[key(v)] = v
	}

	var diffs []FieldDiff
	for k, dv := range desiredSet {
		lv, exists := liveSet[k]
		if !exists {
			diffs = append(diffs, FieldDiff{Field: "volume." + k, Before: "", After: volStr(dv)})
		} else if volStr(dv) != volStr(lv) {
			diffs = append(diffs, FieldDiff{Field: "volume." + k, Before: volStr(lv), After: volStr(dv)})
		}
	}
	return diffs
}

// removedMounts returns the mounts of the container that an edited recipe no
// longer asks for. An anonymous volume is not one: the new container keeps it.
func removedMounts(desired, live []config.VolumeMount, c *orchestrator.LiveConfig) []FieldDiff {
	wanted := func(target string) bool {
		return slices.ContainsFunc(desired, func(d config.VolumeMount) bool { return d.Target == target })
	}
	var diffs []FieldDiff
	for _, v := range withoutTmpfs(live) {
		if !wanted(v.Target) && !slices.ContainsFunc(c.AnonymousVolumes, func(a config.VolumeMount) bool { return a.Target == v.Target }) {
			diffs = append(diffs, FieldDiff{Field: "volume." + v.Target, Before: volStr(v)})
		}
	}
	for _, t := range c.Tmpfs {
		if !wanted(t.Target) {
			diffs = append(diffs, FieldDiff{Field: "tmpfs." + t.Target, Before: describeTmpfs(t.Options)})
		}
	}
	return diffs
}

func volStr(v config.VolumeMount) string {
	// Include Type so that changing a named volume to a bind mount (or vice
	// versa) is detected even when source and target strings are the same.
	t := v.Type
	if t == "" {
		t = "volume"
	}
	s := t + ":" + v.Source + ":" + v.Target
	if v.ReadOnly {
		s += ":ro"
	}
	// The engine default (rprivate, which an engine may also report as empty)
	// is not written, so an unset propagation never reads as drift.
	if p := v.EffectivePropagation(); p != "" && p != config.DefaultBindPropagation {
		s += ":" + p
	}
	if v.Relabel != "" {
		s += ":relabel " + v.Relabel
	}
	return s
}

// stringSetsEqual reports whether a and b contain the same strings (order-independent).
func stringSetsEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	set := make(map[string]int, len(a))
	for _, s := range a {
		set[s]++
	}
	for _, s := range b {
		set[s]--
		if set[s] < 0 {
			return false
		}
	}
	return true
}

// sortedStrings returns a sorted copy of ss.
func sortedStrings(ss []string) []string {
	out := make([]string, len(ss))
	copy(out, ss)
	sort.Strings(out)
	return out
}

func formatBool(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// withoutImageParents is the live mounts without the anonymous volumes the image
// declares on a folder that holds secret files, such as VOLUME /run. The files
// are mounted over them, so they neither hide nor expose one.
func withoutImageParents(live *orchestrator.LiveConfig) []config.VolumeMount {
	return slices.DeleteFunc(slices.Clone(live.Volumes), func(m config.VolumeMount) bool {
		return strings.HasPrefix("/run/secrets/", strings.TrimSuffix(m.Target, "/")+"/") &&
			slices.ContainsFunc(live.AnonymousVolumes, func(a config.VolumeMount) bool { return a.Target == m.Target }) &&
			slices.ContainsFunc(live.ImageVolumes, func(v string) bool { return path.Clean(v) == m.Target })
	})
}

// Secret paths never flow into ordinary volume rendering, including drifted,
// writable, missing and extra mounts. Unknown mount metadata fails upstream.
func secretMountDrift(desired []config.ResolvedSecret, configured, live []config.VolumeMount) ([]config.VolumeMount, bool) {
	want := map[string]config.ResolvedSecret{}
	sources := map[string]bool{}
	for _, s := range desired {
		want[s.Target] = s
		sources[s.HostPath] = true
	}
	ordinaryTargets := map[string]bool{}
	for _, m := range configured {
		ordinaryTargets[m.Target] = true
	}
	ordinary := []config.VolumeMount{}
	seen := map[string]bool{}
	changed := false
	for _, m := range live {
		overlaps := false
		for t := range want {
			if m.Target == "/" || t == m.Target || strings.HasPrefix(t, m.Target+"/") || strings.HasPrefix(m.Target, t+"/") {
				overlaps = true
			}
		}
		// A mount the recipe asks for beside the secrets is an ordinary one also
		// under /run/secrets: it is compared, source and all, like any other.
		underSecrets := (strings.HasPrefix(m.Target, "/run/secrets/") || m.Target == "/run/secrets") && !ordinaryTargets[m.Target]
		if underSecrets || sources[m.Source] || overlaps {
			s, ok := want[m.Target]
			if !ok || seen[m.Target] || m.Type != "bind" || m.Source != s.HostPath || !m.ReadOnly {
				changed = true
			}
			seen[m.Target] = true
		} else {
			// Unknown host-file binds are not image-injected anonymous volumes.
			changed = changed || m.Type == "bind" && !ordinaryTargets[m.Target]
			ordinary = append(ordinary, m)
		}
	}
	for t := range want {
		if !seen[t] {
			changed = true
		}
	}
	return ordinary, changed
}

func withoutTmpfs(vols []config.VolumeMount) []config.VolumeMount {
	out := make([]config.VolumeMount, 0, len(vols))
	for _, v := range vols {
		if v.Type != "tmpfs" {
			out = append(out, v)
		}
	}
	return out
}

func describeTmpfs(o config.TmpfsOptions) string { return strings.Join(o.EngineOptions(), ",") }

// diffTmpfs compares each desired tmpfs mount with the inspected one. The
// exec, suid and dev flags are always compared; size and mode only when set,
// because an engine reports its own values otherwise.
func diffTmpfs(desired []config.VolumeMount, live *orchestrator.LiveConfig) []FieldDiff {
	if !live.HostConfigKnown {
		return nil
	}
	liveByTarget := map[string]config.TmpfsOptions{}
	for _, t := range live.Tmpfs {
		liveByTarget[t.Target] = t.Options
	}
	var diffs []FieldDiff
	for _, v := range desired {
		if v.Type != "tmpfs" {
			continue
		}
		want := config.TmpfsOptions{NoExec: true, NoSuid: true, NoDev: true}
		if v.Tmpfs != nil {
			want = *v.Tmpfs
		}
		got, ok := liveByTarget[v.Target]
		field := "tmpfs." + v.Target
		if !ok {
			diffs = append(diffs, FieldDiff{Field: field, Before: "", After: describeTmpfs(want)})
			continue
		}
		differs := want.NoExec != got.NoExec || want.NoSuid != got.NoSuid || want.NoDev != got.NoDev ||
			(want.Size != 0 && want.Size != got.Size) ||
			(want.Mode != nil && (got.Mode == nil || *want.Mode != *got.Mode))
		if differs {
			diffs = append(diffs, FieldDiff{Field: field, Before: describeTmpfs(got), After: describeTmpfs(want)})
		}
	}
	return diffs
}

// diffProcessFields compares readOnlyRootFilesystem, groupAdd, platform,
// workingDir, extraHosts and logging. The first three of those that engines
// report exactly as configured are compared even when unset; the others only
// when set, since an engine or image fills in its own defaults. Removing a
// previously configured value is detected by config_hash.
func diffProcessFields(svc *config.Service, live *orchestrator.LiveConfig) []FieldDiff {
	var diffs []FieldDiff
	if svc.ReadOnlyRootFilesystem != live.ReadOnlyRootFS {
		diffs = append(diffs, FieldDiff{Field: "readOnlyRootFilesystem", Before: fmt.Sprint(live.ReadOnlyRootFS), After: fmt.Sprint(svc.ReadOnlyRootFilesystem)})
	}
	if want := svc.NormalizedGroups(); !stringSetsEqual(want, live.GroupAdd) {
		diffs = append(diffs, FieldDiff{Field: "groupAdd", Before: strings.Join(sortedStrings(live.GroupAdd), ","), After: strings.Join(want, ",")})
	}
	// Docker reports the dropped capabilities as given; Podman's are restated by
	// podmanCapDiff. CapDropKnown is false where neither is possible, leaving
	// config_hash. The security option and PID mode are reported as given.
	if want := svc.NormalizedCapDrop(); live.CapDropKnown && !slices.Equal(want, live.CapDrop) {
		diffs = append(diffs, FieldDiff{Field: "capDrop", Before: strings.Join(live.CapDrop, ","), After: strings.Join(want, ",")})
	}
	if svc.NoNewPrivileges != live.NoNewPrivileges {
		diffs = append(diffs, FieldDiff{Field: "noNewPrivileges", Before: fmt.Sprint(live.NoNewPrivileges), After: fmt.Sprint(svc.NoNewPrivileges)})
	}
	if live.DevicesKnown {
		var want []string
		for _, d := range svc.Devices {
			want = append(want, d.String())
		}
		if !stringSetsEqual(want, live.Devices) {
			diffs = append(diffs, FieldDiff{Field: "devices", Before: strings.Join(sortedStrings(live.Devices), ","), After: strings.Join(sortedStrings(want), ",")})
		}
		gpus := ""
		if svc.GPUs != nil {
			gpus = svc.GPUs.String()
		}
		if gpus != live.GPUs {
			diffs = append(diffs, FieldDiff{Field: "gpus", Before: live.GPUs, After: gpus})
		}
	}
	if (svc.PidMode == "host") != (live.PIDMode == "host") {
		diffs = append(diffs, FieldDiff{Field: "pidMode", Before: pidModeText(live.PIDMode), After: pidModeText(svc.PidMode)})
	}
	// Engines report the container ID prefix when no hostname was set, so the
	// hostname is compared only when declared.
	if want := svc.NormalizedHostname(); want != "" && !strings.EqualFold(want, live.Hostname) {
		diffs = append(diffs, FieldDiff{Field: "hostname", Before: live.Hostname, After: want})
	}
	var wantHosts, gotHosts []string
	for _, h := range svc.NormalizedExtraHosts() {
		wantHosts = append(wantHosts, h.Entry())
	}
	for _, e := range live.ExtraHosts {
		if h, ok := config.ParseExtraHostEntry(e); ok {
			gotHosts = append(gotHosts, h.Entry())
		} else {
			gotHosts = append(gotHosts, e)
		}
	}
	if !slices.Equal(wantHosts, gotHosts) {
		diffs = append(diffs, FieldDiff{Field: "extraHosts", Before: strings.Join(gotHosts, ","), After: strings.Join(wantHosts, ",")})
	}
	if svc.Platform != "" && live.Platform != "" && !platformMatchesLive(svc.Platform, live.Platform) {
		diffs = append(diffs, FieldDiff{Field: "platform", Before: live.Platform, After: svc.Platform})
	}
	if svc.WorkingDir != "" && svc.WorkingDir != live.WorkingDir {
		diffs = append(diffs, FieldDiff{Field: "workingDir", Before: live.WorkingDir, After: svc.WorkingDir})
	}
	if svc.Logging != nil {
		if before, after, differs := diffLogging(*svc.Logging, live); differs {
			diffs = append(diffs, FieldDiff{Field: "logging", Before: before, After: after})
		}
	}
	return diffs
}

// pidModeText renders a PID mode, naming the engine default.
func pidModeText(mode string) string {
	if mode == "host" {
		return "host"
	}
	return "private"
}

// platformMatchesLive compares the desired platform with an inspected one. A
// live platform without a variant (Podman reports none) matches any variant.
func platformMatchesLive(want, got string) bool {
	wo, wa, wv := config.SplitPlatform(want)
	parts := strings.Split(got, "/")
	if len(parts) < 2 || parts[0] != wo || parts[1] != wa {
		return false
	}
	return len(parts) < 3 || wv == "" || parts[2] == wv
}

func describeLogging(l config.Logging) string {
	l = l.Normalized()
	out := l.Driver
	if l.MaxSize != nil {
		out += " max-size=" + strconv.FormatInt(*l.MaxSize, 10)
	}
	if l.MaxFile != nil {
		out += " max-file=" + strconv.Itoa(*l.MaxFile)
	}
	if l.Compress != nil {
		out += " compress=" + strconv.FormatBool(*l.Compress)
	}
	return out
}

// diffLogging compares the driver and the options the desired logging sets.
// Docker reports max-size as the string it was given, Podman as a rounded
// human-readable size of the byte count.
func diffLogging(want config.Logging, live *orchestrator.LiveConfig) (before, after string, differs bool) {
	want = want.Normalized()
	after = describeLogging(want)
	if live.LogDriver == "" {
		return "unknown", after, true
	}
	got := config.Logging{Driver: live.LogDriver}
	// Podman's json-file is its k8s-file driver under another name.
	if got.Driver == "k8s-file" {
		got.Driver = "json-file"
	}
	differs = got.Driver != want.Driver
	if want.MaxSize != nil {
		if live.LogSizeText != "" {
			differs = differs || live.LogSizeText != units.HumanSize(float64(*want.MaxSize))
		} else if size, err := units.FromHumanSize(live.LogOptions["max-size"]); err == nil && size > 0 {
			got.MaxSize = &size
			differs = differs || size != *want.MaxSize
		} else {
			differs = true
		}
	}
	if want.MaxFile != nil {
		n, err := strconv.Atoi(live.LogOptions["max-file"])
		if err == nil {
			got.MaxFile = &n
		}
		differs = differs || err != nil || n != *want.MaxFile
	}
	if want.Compress != nil {
		compress := live.LogOptions["compress"] == "true"
		got.Compress = &compress
		differs = differs || !compress
	}
	if live.LogSizeText != "" {
		return got.Driver + " max-size=" + live.LogSizeText, after, differs
	}
	return describeLogging(got), after, differs
}
