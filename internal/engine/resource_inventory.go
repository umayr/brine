package engine

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/volume"
)

// ResourceInventoryReader is an optional, local-engine inventory capability.
type ResourceInventoryReader interface {
	ReadResourceInventory(context.Context) ResourceInventory
}

// ResourceInventory distinguishes unavailable lists (nil) from known empty lists.
type ResourceInventory struct {
	Networks            []NetworkResource `json:"networks"`
	Volumes             []VolumeResource  `json:"volumes"`
	AttachmentsComplete bool              `json:"attachments_complete"`
}

type NetworkResource struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Driver     string   `json:"driver"`
	Scope      string   `json:"scope"`
	Subnets    []string `json:"subnets"`
	Containers []string `json:"containers"`
	// UnusedCandidate is advisory, not permission to delete; nil is not known.
	UnusedCandidate *bool `json:"unused_candidate"`
	// MadeByBrine says that CreateNetwork made it.
	MadeByBrine bool `json:"-"`
	// Stacks are the dill.stack labels of the attached containers.
	Stacks []string `json:"-"`
	// Fixed says why it is never removed; empty otherwise.
	Fixed string `json:"-"`
}

type VolumeResource struct {
	Name       string   `json:"name"`
	Driver     string   `json:"driver"`
	Scope      string   `json:"scope"`
	Containers []string `json:"containers"`
	// UnusedCandidate is advisory, not permission to delete; nil is not known.
	UnusedCandidate *bool `json:"unused_candidate"`
	// Stack is the stack Dill made the volume for, by its labels.
	Stack string `json:"-"`
	// ComposeProject is the Compose project that labelled the volume.
	ComposeProject string `json:"-"`
	// MoveID is the move that made the volume, if one did.
	MoveID string `json:"-"`
}

func (r NetworkResource) UsageSignal() string { return usageSignal(r.UnusedCandidate) }
func (r VolumeResource) UsageSignal() string  { return usageSignal(r.UnusedCandidate) }

func usageSignal(candidate *bool) string {
	if candidate == nil {
		return "unavailable"
	}
	if *candidate {
		return "unused-candidate"
	}
	return "not-flagged"
}

const inventoryLimit = 2000

func (g *LifecycleGuard) ReadResourceInventory(ctx context.Context) ResourceInventory {
	if g == nil {
		return ResourceInventory{}
	}
	if r, ok := g.Engine.(ResourceInventoryReader); ok {
		return r.ReadResourceInventory(ctx)
	}
	return ResourceInventory{}
}

func (e *DockerEngine) ReadResourceInventory(ctx context.Context) ResourceInventory {
	if e == nil || !IsSharedRead(ctx) {
		return e.readResourceInventory(ctx)
	}
	out, _ := Share(&e.reads, ctx, "resources", func(ctx context.Context) (ResourceInventory, error) {
		inv := e.readResourceInventory(ctx)
		// A list that did not come is a failed read, which is not kept.
		if inv.Networks == nil || inv.Volumes == nil {
			return inv, errors.New("inventory incomplete")
		}
		return inv, nil
	})
	return out
}

func (e *DockerEngine) readResourceInventory(ctx context.Context) ResourceInventory {
	var out ResourceInventory
	if e == nil || e.cli == nil {
		return out
	}
	networks, ne := e.cli.NetworkList(ctx, network.ListOptions{})
	volumes, ve := e.cli.VolumeList(ctx, volume.ListOptions{})
	containers, ce := e.cli.ContainerList(ctx, container.ListOptions{All: true})
	netNames, volNames := map[string][]string{}, map[string][]string{}
	// By ID, and by name too: a container that never ran has no network ID, and
	// Podman gives the name as one.
	netStacks, named, namedStacks := map[string][]string{}, map[string][]string{}, map[string][]string{}
	out.AttachmentsComplete = ce == nil && len(containers) <= inventoryLimit
	if out.AttachmentsComplete {
		for _, c := range containers {
			if c.NetworkSettings == nil || c.NetworkSettings.Networks == nil || c.Mounts == nil || len(c.Names) == 0 {
				out.AttachmentsComplete = false
			}
			names := make([]string, 0, len(c.Names))
			for _, name := range c.Names {
				name = strings.TrimPrefix(name, "/")
				if name != "" {
					names = append(names, name)
				} else {
					out.AttachmentsComplete = false
				}
			}
			if c.NetworkSettings != nil {
				for name, n := range c.NetworkSettings.Networks {
					var id string
					if n != nil {
						id = n.NetworkID
					}
					if id == "" && name == "" {
						out.AttachmentsComplete = false
						continue
					}
					netNames[id] = append(netNames[id], names...)
					named[name] = append(named[name], names...)
					if stack := c.Labels["dill.stack"]; stack != "" {
						netStacks[id] = append(netStacks[id], stack)
						namedStacks[name] = append(namedStacks[name], stack)
					}
				}
			}
			for _, m := range c.Mounts {
				if string(m.Type) == "volume" {
					if m.Name == "" {
						out.AttachmentsComplete = false
						continue
					}
					volNames[m.Name] = append(volNames[m.Name], names...)
				}
			}
		}
	}
	dangling := filters.NewArgs(filters.Arg("dangling", "true"))
	if ne == nil && len(networks) <= inventoryLimit {
		candidates, err := e.cli.NetworkList(ctx, network.ListOptions{Filters: dangling})
		known := err == nil && len(candidates) <= inventoryLimit
		ids := map[string]bool{}
		if known {
			for _, n := range candidates {
				if n.ID == "" {
					known = false
					break
				}
				ids[n.ID] = true
			}
		}
		out.Networks = make([]NetworkResource, 0, len(networks))
		for _, n := range networks {
			if n.ID == "" || n.Name == "" {
				out.Networks = nil
				break
			}
			r := NetworkResource{ID: n.ID, Name: n.Name, Driver: n.Driver, Scope: n.Scope,
				Containers:  uniqueSorted(slices.Concat(netNames[n.ID], named[n.Name])),
				Stacks:      uniqueSorted(slices.Concat(netStacks[n.ID], namedStacks[n.Name])),
				MadeByBrine: n.Labels[MadeByBrineLabel] == "true", Fixed: fixedNetwork(n.Name, n.Labels["dill.stack"])}
			if len(r.Stacks) == 0 {
				r.Stacks = nil
			}
			for _, ip := range n.IPAM.Config {
				if ip.Subnet != "" {
					r.Subnets = append(r.Subnets, ip.Subnet)
				}
			}
			r.Subnets = uniqueSorted(r.Subnets)
			r.UnusedCandidate = unusedCandidate(r.Containers, known, ids[n.ID], out.AttachmentsComplete)
			out.Networks = append(out.Networks, r)
		}
		sort.Slice(out.Networks, func(i, j int) bool {
			a, b := out.Networks[i], out.Networks[j]
			if a.Name != b.Name {
				return a.Name < b.Name
			}
			return a.ID < b.ID
		})
	}
	if ve == nil && len(volumes.Warnings) == 0 && len(volumes.Volumes) <= inventoryLimit {
		candidates, err := e.cli.VolumeList(ctx, volume.ListOptions{Filters: dangling})
		known := err == nil && len(candidates.Warnings) == 0 && len(candidates.Volumes) <= inventoryLimit
		names := map[string]bool{}
		if known {
			for _, v := range candidates.Volumes {
				if v == nil || v.Name == "" {
					known = false
					break
				}
				names[v.Name] = true
			}
		}
		out.Volumes = make([]VolumeResource, 0, len(volumes.Volumes))
		for _, v := range volumes.Volumes {
			if v == nil || v.Name == "" {
				out.Volumes = nil
				break
			}
			r := VolumeResource{Name: v.Name, Driver: v.Driver, Scope: v.Scope, Containers: uniqueSorted(volNames[v.Name]), ComposeProject: v.Labels["com.docker.compose.project"]}
			// The mark of a move names it too, but holds nothing.
			if v.Labels["dill.move-mark"] == "" {
				r.MoveID = v.Labels["dill.move"]
			}
			if v.Labels["dill.managed"] == "true" {
				r.Stack = v.Labels["dill.stack"]
			}
			r.UnusedCandidate = unusedCandidate(r.Containers, known, names[v.Name], out.AttachmentsComplete)
			if marks(v.Name, v.Labels) {
				r.UnusedCandidate = new(false)
			}
			out.Volumes = append(out.Volumes, r)
		}
		sort.Slice(out.Volumes, func(i, j int) bool { return out.Volumes[i].Name < out.Volumes[j].Name })
	}
	return out
}

// marks is whether a volume is one Dill keeps as a note for itself: of the
// state folder deploys on this engine go through, of a move, or of a restore
// that did not end. No container mounts it, and without it Dill goes ahead
// where it must not, so it is never called unused.
func marks(name string, labels map[string]string) bool {
	return strings.HasPrefix(name, "dill-state-") || labels["dill.state-marker"] != "" ||
		labels["dill.move-mark"] != "" || labels["dill.snapshot-run"] != ""
}

// unusedCandidate is false for what a container is known to use, whatever the
// engine says: Docker calls a network dangling when only stopped containers are
// on it. With no known user, "unused" needs the engine's list and every
// container; otherwise it is nil, not known.
func unusedCandidate(containers []string, known, dangling, allRead bool) *bool {
	switch {
	case len(containers) > 0:
		return new(false)
	case known && (allRead || !dangling):
		return &dangling
	}
	return nil
}

func uniqueSorted(values []string) []string {
	sort.Strings(values)
	result := make([]string, 0, len(values))
	for _, v := range values {
		if len(result) == 0 || result[len(result)-1] != v {
			result = append(result, v)
		}
	}
	return result
}
