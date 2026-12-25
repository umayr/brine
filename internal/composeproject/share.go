package composeproject

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
)

// Service is one of the project's.
type Service struct {
	Name    string
	Running bool
}

// Neighbour is a container outside the project, by what it may share with it.
type Neighbour struct {
	Name              string
	Networks, Volumes []string
}

// Shared is one thing the described services have in common with the rest of
// the project or with other containers. A shared network is written as external,
// with its name, as every volume is.
type Shared struct {
	// Kind is network, volume, depends_on, or a key of tied.
	Kind string
	// Name is the network's or volume's on the engine, else empty.
	Name, Text string
	// ByCompose is a network or volume Compose made for this project.
	ByCompose bool
	// Blocks is what cannot be split.
	Blocks bool
}

// tied is how one container can use another so that they cannot be split.
var tied = map[string]string{
	"network_mode": "uses the network of", "volumes_from": "mounts the volumes of", "links": "is linked to",
	"pid": "shares the processes of", "ipc": "shares the memory of",
}

func running(c Container) bool { return c.Inspect.State != nil && c.Inspect.State.Running }

// links are the containers Compose linked it to, by name.
func links(info container.InspectResponse) (out []string) {
	all := slices.Clone(info.HostConfig.Links)
	if info.NetworkSettings != nil {
		for _, endpoint := range info.NetworkSettings.Networks {
			all = append(all, endpoint.Links...)
		}
	}
	for _, link := range all {
		target, _, _ := strings.Cut(link, ":")
		out = append(out, strings.TrimPrefix(target, "/"))
	}
	return out
}

// uses are the containers it is tied to, by name or ID, under the keys of tied.
func uses(info container.InspectResponse) map[string][]string {
	out := map[string][]string{"links": links(info)}
	host := info.HostConfig
	for kind, mode := range map[string]string{"network_mode": string(host.NetworkMode), "pid": string(host.PidMode), "ipc": string(host.IpcMode)} {
		if target, ok := strings.CutPrefix(mode, "container:"); ok {
			out[kind] = []string{target}
		}
	}
	for _, from := range host.VolumesFrom {
		target, _, _ := strings.Cut(from, ":")
		out["volumes_from"] = append(out["volumes_from"], target)
	}
	return out
}

// share finds what the chosen services share, and which networks therefore stay
// as they are.
func (d *describer) share(byService map[string][]Container) {
	type users struct{ in, left, outside []string }
	networks, volumes := map[string]*users{}, map[string]*users{}
	of := func(all map[string]*users, name string) *users {
		if all[name] == nil {
			all[name] = &users{}
		}
		return all[name]
	}
	owner := maps.Clone(d.containerByID) // by name too
	for service, containers := range byService {
		for _, c := range containers {
			owner[strings.TrimPrefix(c.Inspect.Name, "/")] = service
		}
	}
	names := slices.Sorted(maps.Keys(byService))
	for _, service := range names {
		add := func(u *users) {
			if d.chosen[service] {
				u.in = append(u.in, service)
			} else {
				u.left = append(u.left, service)
			}
		}
		for _, c := range byService[service] {
			if c.Inspect.NetworkSettings != nil {
				for name := range c.Inspect.NetworkSettings.Networks {
					add(of(networks, name))
				}
			}
			for _, m := range c.Inspect.Mounts {
				if m.Type == mount.TypeVolume {
					add(of(volumes, m.Name))
				}
			}
		}
	}
	for _, other := range d.in.Others {
		for all, used := range map[*map[string]*users][]string{&networks: other.Networks, &volumes: other.Volumes} {
			for _, name := range used {
				if u := (*all)[name]; u != nil {
					u.outside = append(u.outside, "container "+other.Name)
				}
			}
		}
	}
	list := func(kind string, all map[string]*users, byCompose func(string) bool) {
		for _, name := range slices.Sorted(maps.Keys(all)) {
			u, own := all[name], byCompose(name)
			// Another project's network is external anyway.
			if len(u.in) == 0 || len(u.left) == 0 && (len(u.outside) == 0 || kind == "network" && !own) {
				continue
			}
			if kind == "network" {
				if _, read := d.in.Networks[name]; !read || name == "bridge" || name == "podman" {
					continue
				}
				d.shared[name] = true
			}
			others := append(slices.Compact(u.left), u.outside...)
			d.out.Shared = append(d.out.Shared, Shared{Kind: kind, Name: name, ByCompose: own,
				Text: fmt.Sprintf("Used by %s, and outside this stack by %s.", strings.Join(slices.Compact(u.in), ", "), strings.Join(others, ", "))})
		}
	}
	list("network", networks, func(name string) bool { return d.in.Networks[name].Labels[ProjectLabel] == d.in.Project })
	list("volume", volumes, func(name string) bool { return d.in.Volumes[name] == d.in.Project })

	for _, service := range names {
		seen := map[string]bool{}
		for _, c := range byService[service] {
			for _, entry := range dependsOn(c.Inspect.Config.Labels[dependsLabel]) {
				on := entry[0]
				if d.chosen[service] == d.chosen[on] || !d.serviceExists[on] || seen["depends_on "+on] {
					continue
				}
				seen["depends_on "+on] = true
				text := fmt.Sprintf("%s depends on %s, which is left behind. The recipe leaves that out.", service, on)
				if d.chosen[on] {
					text = fmt.Sprintf("%s is left behind and depends on %s: docker compose up would start the old %s again.", service, on, on)
				}
				d.out.Shared = append(d.out.Shared, Shared{Kind: "depends_on", Text: text})
			}
			for kind, targets := range uses(c.Inspect) {
				for _, target := range targets {
					to := owner[target]
					if to == "" || d.chosen[service] == d.chosen[to] || seen[kind+" "+to] {
						continue
					}
					seen[kind+" "+to] = true
					d.out.Shared = append(d.out.Shared, Shared{Kind: kind, Blocks: true,
						Text: fmt.Sprintf("%s %s %s. Choose both or neither.", service, tied[kind], to)})
				}
			}
		}
	}
	// What blocks comes first; the rest keeps its order.
	slices.SortStableFunc(d.out.Shared, func(a, b Shared) int {
		switch {
		case a.Blocks && b.Blocks:
			return strings.Compare(a.Text, b.Text)
		case a.Blocks:
			return -1
		case b.Blocks:
			return 1
		}
		return 0
	})
}

// version hashes what was described and which containers it was read from: a
// container's environment never changes, so its ID stands for it.
func (o Description) version(in Input) string {
	var ids []string
	for _, c := range in.Containers {
		if len(in.Services) == 0 || slices.Contains(in.Services, c.Inspect.Config.Labels[serviceLabel]) {
			ids = append(ids, c.Inspect.ID)
		}
	}
	slices.Sort(ids)
	said := slices.Sorted(slices.Values(append(slices.Clone(o.Notes), o.Blockers...)))
	data, _ := json.Marshal([]any{ids, o.Compose, o.Shared, said}) // plain strings and booleans always encode
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:16])
}
