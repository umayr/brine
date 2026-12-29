// Package cutover builds a read-only report of what stands between an
// existing (for example Compose-managed) deployment and `dill up`.
//
// The report never mutates the engine: Source exposes inspection only.
package cutover

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// Item statuses.
const (
	StatusOK     = "ok"
	StatusAction = "action"
	StatusInfo   = "info"
)

// Item kinds.
const (
	KindContainer              = "container"
	KindComposeContainer       = "compose-container"
	KindForeignContainer       = "foreign-container"
	KindVolume                 = "volume"
	KindMissingExternalVolume  = "missing-external-volume"
	KindVolumeConflict         = "volume-conflict"
	KindUnreferencedComposeVol = "unreferenced-compose-volume"
	KindNetwork                = "network"
	KindMissingExternalNetwork = "missing-external-network"
	KindNetworkConflict        = "network-conflict"
	KindPortInUse              = "port-in-use"
	KindBindCheck              = "bind-check"
)

const (
	composeProjectLabel = "com.docker.compose.project"
	composeServiceLabel = "com.docker.compose.service"
)

// Item is one finding of the report.
type Item struct {
	Kind     string `json:"kind"`
	Resource string `json:"resource"`
	Status   string `json:"status"`
	Detail   string `json:"detail"`
	Action   string `json:"action"`
}

// Report is the complete cutover report.
type Report struct {
	Ready bool   `json:"ready"`
	Stack string `json:"stack"`
	Items []Item `json:"items"`
}

// Actions counts the items that require explicit operator action.
func (r *Report) Actions() int {
	n := 0
	for _, it := range r.Items {
		if it.Status == StatusAction {
			n++
		}
	}
	return n
}

// Source is the read-only engine capability the report needs.
type Source interface {
	InspectConfig(context.Context, string) (*orchestrator.LiveConfig, error)
	InspectVolume(context.Context, string) (*orchestrator.VolumeInfo, error)
	InspectNetwork(context.Context, string) (*orchestrator.NetworkInfo, error)
	ListPublishedPorts(context.Context) ([]orchestrator.PublishedPort, error)
	ListComposeContainers(context.Context, string) ([]orchestrator.ProjectContainer, error)
}

// Options tune the report.
type Options struct {
	// ComposeProject is the Compose project the stack was deployed under. When
	// set, the project's remaining containers and the Compose volumes
	// <project>_<key> that the configuration would not reference are reported.
	ComposeProject string
}

type builder struct {
	items []Item
}

func (b *builder) add(kind, resource, status, detail, action string) {
	b.items = append(b.items, Item{Kind: kind, Resource: resource, Status: status, Detail: detail, Action: action})
}

// Build inspects the engine and reports, per resource, whether cutover to
// stack can proceed. cfg must already be validated and volume-bound.
func Build(ctx context.Context, cfg *config.DillConfig, stack string, src Source, opts Options) (*Report, error) {
	b := &builder{}
	names := make([]string, 0, len(cfg.Services))
	for n := range cfg.Services {
		names = append(names, n)
	}
	sort.Strings(names)

	if err := b.containers(ctx, cfg, stack, names, src); err != nil {
		return nil, err
	}
	if err := b.project(ctx, src, opts); err != nil {
		return nil, err
	}
	if err := b.volumes(ctx, cfg, stack, src, opts); err != nil {
		return nil, err
	}
	if err := b.networks(ctx, cfg, stack, names, src); err != nil {
		return nil, err
	}
	if err := b.ports(ctx, cfg, stack, names, src); err != nil {
		return nil, err
	}
	if err := b.binds(cfg); err != nil {
		return nil, err
	}
	r := &Report{Stack: stack, Items: b.items}
	r.Ready = r.Actions() == 0
	return r, nil
}

func (b *builder) containers(ctx context.Context, cfg *config.DillConfig, stack string, names []string, src Source) error {
	for _, name := range names {
		cn := cfg.Services[name].EffectiveContainerName(stack, name)
		live, err := src.InspectConfig(ctx, cn)
		if errors.Is(err, orchestrator.ErrNotFound) {
			b.add(KindContainer, cn, StatusOK, fmt.Sprintf("service %s: no container with this name exists; dill up will create it", name), "")
			continue
		}
		if err != nil {
			return fmt.Errorf("inspecting container %s: %w", cn, err)
		}
		if orchestrator.CheckOwnership(cn, stack, name, live) == nil {
			b.add(KindContainer, cn, StatusOK, fmt.Sprintf("service %s: already managed by Dill stack %s", name, stack), "")
			continue
		}
		if project := live.UserLabels[composeProjectLabel]; project != "" {
			svc := live.UserLabels[composeServiceLabel]
			b.add(KindComposeContainer, cn, StatusAction,
				fmt.Sprintf("service %s: a Compose container occupies the name (project %s, service %s)", name, project, svc),
				fmt.Sprintf("deploy with --take-over, which stops the Compose container %s (project %s, service %s) and keeps it to go back to", cn, project, svc))
			continue
		}
		b.add(KindForeignContainer, cn, StatusAction,
			fmt.Sprintf("service %s: a container that is neither managed by this stack nor labelled by Compose occupies the name", name),
			fmt.Sprintf("foreign container occupies the name %s; verify its owner, then remove it or choose another containerName", cn))
	}
	return nil
}

// project reports the Compose project's containers that do not hold a name
// Dill wants. Compose's default names never collide with Dill's, so without
// this a running service with no published port, such as a database writing to
// a pinned volume, would go unnoticed.
func (b *builder) project(ctx context.Context, src Source, opts Options) error {
	if opts.ComposeProject == "" {
		return nil
	}
	live, err := src.ListComposeContainers(ctx, opts.ComposeProject)
	if err != nil {
		return fmt.Errorf("listing Compose project containers: %w", err)
	}
	reported := map[string]bool{}
	for _, it := range b.items {
		if it.Kind == KindComposeContainer {
			reported[it.Resource] = true
		}
	}
	for _, c := range live {
		if reported[c.Name] {
			continue
		}
		who := fmt.Sprintf("project %s, service %s", opts.ComposeProject, c.Service)
		if c.Active {
			b.add(KindComposeContainer, c.Name, StatusAction,
				fmt.Sprintf("a Compose container is still running (%s)", who),
				fmt.Sprintf("deploy with --take-over or stop the Compose container %s (%s) during the cutover window; it may be using the same data", c.Name, who))
			continue
		}
		b.add(KindComposeContainer, c.Name, StatusInfo,
			fmt.Sprintf("a stopped Compose container remains (%s)", who),
			fmt.Sprintf("remove %s once the Dill stack is proven, so that it cannot be started again beside it", c.Name))
	}
	return nil
}

func volumeEngineName(stack, key string, d config.VolumeDeclaration) string {
	return config.VolumeMount{Type: "volume", Source: key, External: d.Ownership == config.VolumeExternal, Name: d.Name}.EngineName(stack)
}

// workloadLabel names a service or job in a report.
func workloadLabel(w config.StorageWorkload) string {
	if w.Job {
		return "job " + w.Name
	}
	return "service " + w.Name
}

func (b *builder) volumes(ctx context.Context, cfg *config.DillConfig, stack string, src Source, opts Options) error {
	seen := map[string]bool{}
	for _, w := range cfg.StorageWorkloads() {
		svc := w.Workload
		if svc.DeclaredVolumes == nil {
			svc.DeclaredVolumes = cfg.Volumes
		}
		mounts, err := svc.NormalizedVolumes()
		if err != nil {
			return fmt.Errorf("%s: %w", workloadLabel(w), err)
		}
		for _, m := range mounts {
			if m.Type != "volume" {
				continue
			}
			n := m.EngineName(stack)
			if n == "" || seen[n] {
				continue
			}
			seen[n] = true
			info, err := src.InspectVolume(ctx, n)
			if err != nil {
				return fmt.Errorf("inspecting volume %s: %w", n, err)
			}
			b.volume(stack, n, m, info)
		}
	}
	if opts.ComposeProject == "" {
		return nil
	}
	keys := make([]string, 0, len(cfg.Volumes))
	for k := range cfg.Volumes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		engine := volumeEngineName(stack, k, cfg.Volumes[k])
		compose := opts.ComposeProject + "_" + k
		if engine == compose {
			continue
		}
		info, err := src.InspectVolume(ctx, compose)
		if err != nil {
			return fmt.Errorf("inspecting volume %s: %w", compose, err)
		}
		if info == nil {
			continue
		}
		b.add(KindUnreferencedComposeVol, compose, StatusAction,
			fmt.Sprintf("declared volume %q resolves to %s, not the existing Compose volume", k, engine),
			fmt.Sprintf("existing Compose volume %s would not be used; a new empty volume %s would be created. Pin it: ownership = \"external\"; engineName = %q (or run dill-import --pin-volumes)", compose, engine, compose))
	}
	return nil
}

func (b *builder) volume(stack, n string, m config.VolumeMount, info *orchestrator.VolumeInfo) {
	if m.External {
		if info == nil {
			b.add(KindMissingExternalVolume, n, StatusAction,
				fmt.Sprintf("external volume %s (declared as %q) does not exist", n, m.Source),
				fmt.Sprintf("create or restore volume %s on the target engine; Dill never creates external volumes", n))
			return
		}
		b.add(KindVolume, n, StatusOK, "external volume exists; referenced exactly and retained (Dill never modifies or removes it)", "")
		return
	}
	if info == nil {
		b.add(KindVolume, n, StatusInfo, "managed volume does not exist; dill up will create it empty", "")
		return
	}
	owned := info.Labels["dill.managed"] == "true" && info.Labels["dill.stack"] == stack
	if m.Declaration != nil {
		if err := orchestrator.CheckManagedVolume(n, stack, *m.Declaration, *info); err != nil {
			why := "its settings or ownership labels differ from the declaration"
			if !owned {
				why = "it is not labelled as owned by this stack"
			}
			b.add(KindVolumeConflict, n, StatusAction,
				fmt.Sprintf("volume exists but dill up would refuse it: %s", why),
				fmt.Sprintf("if it holds data to keep, pin it: ownership = \"external\"; engineName = %q; otherwise remove or rename it after verifying its data", n))
			return
		}
		b.add(KindVolume, n, StatusOK, "managed volume exists with this stack's labels and settings; reused", "")
		return
	}
	if owned {
		b.add(KindVolume, n, StatusOK, "managed volume exists with this stack's labels; reused", "")
		return
	}
	b.add(KindVolume, n, StatusOK, "volume exists without this stack's ownership labels; plain declaration reuses it as-is (data kept; Dill does not relabel it)", "")
}

func (b *builder) networks(ctx context.Context, cfg *config.DillConfig, stack string, names []string, src Source) error {
	seen := map[string]bool{}
	check := func(r config.ResolvedNetwork) error {
		if seen[r.EngineName] {
			return nil
		}
		seen[r.EngineName] = true
		info, err := src.InspectNetwork(ctx, r.EngineName)
		if err != nil {
			return fmt.Errorf("inspecting network %s: %w", r.EngineName, err)
		}
		switch {
		case r.External && info == nil:
			b.add(KindMissingExternalNetwork, r.EngineName, StatusAction,
				fmt.Sprintf("external network %s (declared as %q) does not exist", r.EngineName, r.Declared),
				fmt.Sprintf("create network %s on the target engine; Dill never creates external networks", r.EngineName))
		case r.External:
			b.add(KindNetwork, r.EngineName, StatusOK, "external network exists; attached, never modified", "")
		case info == nil:
			b.add(KindNetwork, r.EngineName, StatusInfo, "managed network does not exist; dill up will create it", "")
		default:
			if info.Labels["dill.managed"] != "true" || info.Labels["dill.stack"] != stack ||
				(!r.Implicit && info.Labels["dill.network"] != r.Declared) {
				b.add(KindNetworkConflict, r.EngineName, StatusAction,
					"a network that Dill does not own already has this name; dill up would refuse it",
					fmt.Sprintf("remove or rename network %s after verifying nothing else uses it, or declare it external", r.EngineName))
				return nil
			}
			b.add(KindNetwork, r.EngineName, StatusOK, "managed network exists with this stack's labels; reused", "")
		}
		return nil
	}
	if cfg.UsesStackNetwork() {
		if err := check(config.ResolvedNetwork{Declared: config.DefaultNetwork, EngineName: stack, Implicit: true}); err != nil {
			return err
		}
	}
	var joined []config.ResolvedNetwork
	for _, name := range names {
		nets, err := cfg.Services[name].ResolveNetworks(stack, name)
		if err != nil {
			return err
		}
		joined = append(joined, nets...)
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Jobs)) {
		nets, err := cfg.Jobs[name].ResolveNetworks(stack)
		if err != nil {
			return err
		}
		joined = append(joined, nets...)
	}
	for _, r := range joined {
		if err := check(r); err != nil {
			return err
		}
	}
	return nil
}

func wildcardIP(ip string) bool { return ip == "" || ip == "0.0.0.0" || ip == "::" }

func overlap(a, b string) bool { return a == b || wildcardIP(a) || wildcardIP(b) }

func (b *builder) ports(ctx context.Context, cfg *config.DillConfig, stack string, names []string, src Source) error {
	type want struct {
		ip, proto string
		port      int
	}
	var wants []want
	for _, name := range names {
		bindings, err := config.NormalizePorts(cfg.Services[name].Ports)
		if err != nil {
			return fmt.Errorf("service %s: %w", name, err)
		}
		for _, p := range bindings {
			if p.Published == "" || p.Published == "0" {
				continue
			}
			n, err := strconv.Atoi(p.Published)
			if err != nil || n == 0 {
				continue
			}
			proto := p.Protocol
			if proto == "" {
				proto = "tcp"
			}
			wants = append(wants, want{p.HostIP, proto, n})
		}
	}
	if len(wants) == 0 {
		return nil
	}
	live, err := src.ListPublishedPorts(ctx)
	if err != nil {
		return fmt.Errorf("listing published ports: %w", err)
	}
	reported := map[string]bool{}
	for _, w := range wants {
		for _, l := range live {
			if l.Port != w.port || l.Protocol != w.proto || !overlap(l.HostIP, w.ip) {
				continue
			}
			if l.Labels["dill.managed"] == "true" && l.Labels["dill.stack"] == stack {
				continue
			}
			resource := fmt.Sprintf("%d/%s", w.port, w.proto)
			if w.ip != "" {
				resource = w.ip + ":" + resource
			}
			key := resource + "|" + l.Container
			if reported[key] {
				continue
			}
			reported[key] = true
			holder := fmt.Sprintf("container %s", l.Container)
			if project := l.Labels[composeProjectLabel]; project != "" {
				holder += fmt.Sprintf(" (Compose project %s, service %s)", project, l.Labels[composeServiceLabel])
			}
			b.add(KindPortInUse, resource, StatusAction,
				fmt.Sprintf("host port %d/%s is bound by %s", w.port, w.proto, holder),
				fmt.Sprintf("stop %s during the cutover window, or change the published port", holder))
		}
	}
	return nil
}

func (b *builder) binds(cfg *config.DillConfig) error {
	type key struct{ service, source string }
	seen := map[key]bool{}
	for _, w := range cfg.StorageWorkloads() {
		svc := w.Workload
		if svc.DeclaredVolumes == nil {
			svc.DeclaredVolumes = cfg.Volumes
		}
		mounts, err := svc.NormalizedVolumes()
		if err != nil {
			return fmt.Errorf("%s: %w", workloadLabel(w), err)
		}
		for _, m := range mounts {
			if m.Type != "bind" || seen[key{workloadLabel(w), m.Source}] {
				continue
			}
			seen[key{workloadLabel(w), m.Source}] = true
			b.add(KindBindCheck, m.Source, StatusInfo,
				fmt.Sprintf("%s mounts host path %s at %s; not checked (no host access)", workloadLabel(w), m.Source, m.Target),
				"verify the path exists on the host and holds the expected data and permissions")
		}
	}
	return nil
}
