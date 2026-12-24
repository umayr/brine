package orchestrator

// What a teardown may remove besides containers and images: the stack's own
// networks and, when asked, the volumes that hold its data. Anything that is
// not certainly the stack's own, or that something else uses, is kept.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/url"
	"slices"
	"sort"
	"strings"
	"syscall"

	"github.com/umayr/brine/dill/internal/config"
)

// Stored is a volume or network as the engine has it now.
type Stored struct {
	ID, Name, Driver, Created string
	Options, Labels           map[string]string
	// Users are the containers that mount or join it, stopped ones included.
	Users []StoredUser
	// Longer are, on Podman, the volumes whose names start with a volume's.
	Longer []string
}

// StoredUser is a container that uses a Stored.
type StoredUser struct{ ID, Name string }

// OwnedEngine inspects and removes volumes and networks. Both adapters
// implement it.
type OwnedEngine interface {
	// VolumeState and NetworkState return nil, nil for one that is not there.
	VolumeState(ctx context.Context, name string) (*Stored, error)
	NetworkState(ctx context.Context, name string) (*Stored, error)
	// DeleteVolume and DeleteNetwork never force. DeleteVolume says why it
	// left a volume, and returns an error when what happened is not known.
	DeleteVolume(ctx context.Context, name string) (kept string, err error)
	DeleteNetwork(ctx context.Context, id string) error
}

// Owned is a volume or network of a teardown, as it was reviewed.
type Owned struct {
	Kind string // "volume" or "network"
	Name string
	// Keep says why it stays. It is empty for one that is removed.
	Keep string
	// Note warns of what goes with one that is removed.
	Note                string
	ID, Driver, Created string
	Options, Labels     map[string]string
}

// OwnedScope says what a teardown of a stack may remove.
type OwnedScope struct {
	Stack string
	// Recipe is what the stack is deployed from.
	Recipe *config.DillConfig
	// Leaving are the IDs of the containers the teardown removes first.
	Leaving map[string]bool
	// Data asks for the volumes too.
	Data bool
	// Snapshots says the stack has stored snapshots on record.
	Snapshots bool
}

// recipeUse is how the recipe uses names: those it names at all, those external,
// those a service mounts, those only snapshot commands mount, and those they
// share with their service.
type recipeUse struct{ named, external, mounted, snapshot, shared, networks map[string]bool }

// recipeNames are the engine names the recipe gives volumes and networks.
func recipeNames(cfg *config.DillConfig, stack string) (recipeUse, []string, error) {
	all := map[string]bool{}
	d := recipeUse{all, map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}}
	for key, v := range cfg.Volumes {
		name := config.VolumeMount{Type: "volume", Source: key, Name: v.Name}.EngineName(stack)
		all[name] = true
		if v.Ownership == config.VolumeExternal {
			d.external[name] = true
		}
	}
	for _, n := range cfg.Networks {
		if n.IsExternal() {
			name := n.EngineName
			if name == "" {
				name = n.Name
			}
			d.networks[name] = true
		}
	}
	mounts := func(s *config.Service) (names []string, err error) {
		volumes, err := s.NormalizedVolumes()
		if err != nil {
			return nil, err
		}
		for _, m := range volumes {
			name := m.EngineName(stack)
			if m.Type != "volume" || name == "" {
				continue
			}
			all[name] = true
			if m.External {
				d.external[name] = true
			}
			names = append(names, name)
		}
		return names, nil
	}
	for _, s := range cfg.Services {
		own, err := mounts(s)
		if err != nil {
			return d, nil, err
		}
		for _, name := range own {
			d.mounted[name] = true
		}
		if s.Snapshot != nil {
			used, err := mounts(s.Snapshot.Workload())
			if err != nil {
				return d, nil, err
			}
			// What only the snapshot's commands mount is where they store.
			for _, name := range used {
				if !slices.Contains(own, name) {
					d.snapshot[name] = true
				} else {
					d.shared[name] = true
				}
			}
		}
	}
	for _, j := range cfg.Jobs {
		if _, err := mounts(j.Workload()); err != nil {
			return d, nil, err
		}
	}
	return d, slices.Sorted(maps.Keys(all)), nil
}

// keepReason says why v stays, or "" when it may be removed. Users in leaving
// are not counted: the teardown removes them first.
func (s OwnedScope) keepReason(kind string, v *Stored, d recipeUse) string {
	switch {
	case kind == "volume" && (strings.HasPrefix(v.Name, "dill-state-") || v.Labels[StateMarkerLabel] != ""):
		return "Dill's own state volume"
	case kind == "volume" && v.Labels[SnapshotRunLabel] != "":
		return "marker of an unfinished restore"
	case kind == "volume" && d.external[v.Name], kind == "network" && d.networks[v.Name]:
		return "external in the recipe"
	case v.Labels["dill.managed"] != "true" || v.Labels["dill.stack"] == "":
		return "Dill did not make it"
	case v.Labels["dill.stack"] != s.Stack:
		return "it belongs to stack " + v.Labels["dill.stack"]
	case kind == "volume" && v.Driver != "local":
		return "its driver is " + v.Driver + ", not local"
	case kind == "volume" && len(v.Options) > 0:
		return "it has driver options, so its data may be elsewhere"
	case kind == "volume" && d.snapshot[v.Name]:
		return "the recipe's snapshot commands store in it"
	case kind == "volume" && s.Snapshots && !d.mounted[v.Name]:
		return "no service mounts it, and it may hold stored snapshots"
	case kind == "volume" && !d.named[v.Name]:
		return "not in the recipe; remove it by hand if you do not need it"
	case len(v.Longer) > 0:
		return longerReason(v.Longer)
	}
	var users []string
	for _, u := range v.Users {
		if !s.Leaving[u.ID] {
			users = append(users, u.Name)
		}
	}
	if len(users) > 0 {
		sort.Strings(users)
		return "in use by " + strings.Join(users, ", ")
	}
	return ""
}

func inspectOwned(ctx context.Context, engine OwnedEngine, kind, name string) (*Stored, error) {
	if kind == "network" {
		return engine.NetworkState(ctx, name)
	}
	return engine.VolumeState(ctx, name)
}

// ReviewOwned lists the stack's own network, those it declares and, with Data,
// every volume it has or names that is there, each to be removed or kept.
func ReviewOwned(ctx context.Context, engine Engine, scope OwnedScope) ([]Owned, error) {
	owned, ok := Unwrap(engine).(OwnedEngine)
	if !ok {
		return nil, nil
	}
	if scope.Data {
		if err := CheckNotMoving(ctx, engine, scope.Stack); err != nil {
			return nil, err
		}
	}
	d, volumes, err := recipeNames(scope.Recipe, scope.Stack)
	if err != nil {
		return nil, err
	}
	networks, err := StackNetworks(ctx, engine, scope.Stack)
	if err != nil {
		return nil, err
	}
	out := []Owned{}
	add := func(kind string, names []string) error {
		for _, name := range names {
			v, err := inspectOwned(ctx, owned, kind, name)
			if err != nil {
				return fmt.Errorf("inspect %s %s: %w", kind, name, err)
			}
			if v == nil {
				continue
			}
			o := Owned{Kind: kind, Name: name, Keep: scope.keepReason(kind, v, d),
				ID: v.ID, Driver: v.Driver, Created: v.Created, Options: v.Options, Labels: v.Labels}
			if kind == "volume" && o.Keep == "" && d.shared[name] {
				o.Note = "may hold this stack's stored snapshots"
			}
			out = append(out, o)
		}
		return nil
	}
	// The stack's own network is reviewed even if its labels do not list it.
	networks = slices.DeleteFunc(networks, func(name string) bool { return name == scope.Stack })
	if err := add("network", append([]string{scope.Stack}, networks...)); err != nil {
		return nil, err
	}
	if !scope.Data {
		return out, nil
	}
	labelled, err := engine.ListStackVolumes(ctx, scope.Stack)
	if err != nil {
		return nil, err
	}
	all := append(labelled, volumes...)
	slices.Sort(all)
	if err := add("volume", slices.Compact(all)); err != nil {
		return nil, err
	}
	return out, nil
}

// Remove removes a reviewed item if it is still what was reviewed and nothing
// uses it. kept says why it was left. An error means that what the engine did
// is not known. One that is gone already is removed.
func (o Owned) Remove(ctx context.Context, engine Engine, scope OwnedScope) (kept string, err error) {
	owned, ok := Unwrap(engine).(OwnedEngine)
	if !ok || o.Keep != "" {
		return "not reviewed for removal", nil
	}
	d, _, err := recipeNames(scope.Recipe, scope.Stack)
	if err != nil {
		return "the recipe could not be read", nil
	}
	now, err := inspectOwned(ctx, owned, o.Kind, o.Name)
	switch {
	case err != nil:
		return "it could not be inspected: " + err.Error(), nil
	case now == nil:
		return "", nil
	case now.ID != o.ID || now.Driver != o.Driver || now.Created != o.Created || !maps.Equal(now.Options, o.Options) || !maps.Equal(now.Labels, o.Labels):
		return "changed since the review", nil
	}
	// The containers that were to leave are gone, so every user counts.
	scope.Leaving = nil
	if why := scope.keepReason(o.Kind, now, d); why != "" {
		return why, nil
	}
	// A volume's data may be half gone after any failure but a refusal, so
	// what is listed afterwards says nothing of it.
	if o.Kind == "volume" {
		return owned.DeleteVolume(ctx, o.Name)
	}
	if err = owned.DeleteNetwork(ctx, o.ID); err == nil {
		return "", nil
	}
	after, afterErr := inspectOwned(ctx, owned, o.Kind, o.Name)
	switch {
	case afterErr == nil && after == nil:
		return "", nil
	case afterErr == nil && Answered(err):
		return "the engine refused: " + err.Error(), nil
	}
	return "", err
}

// Transport reports an error of the connection to the engine rather than an
// answer from it.
func Transport(err error) bool {
	if err == nil {
		return false
	}
	var urlErr *url.Error
	var netErr net.Error
	switch {
	case errors.As(err, &urlErr), errors.As(err, &netErr),
		errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF),
		errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE),
		errors.Is(err, syscall.ECONNREFUSED), errors.Is(err, syscall.ENOENT):
		return true
	}
	text := err.Error()
	return strings.Contains(text, "Cannot connect to the Docker daemon") || strings.Contains(text, "connection refused") ||
		strings.Contains(text, "unexpected EOF") || strings.Contains(text, "connection reset")
}

// Answered reports an error the engine replied with. A change that ended in a
// transport error or in its own deadline had no answer: whether it happened is
// not known.
func Answered(err error) bool {
	return err != nil && !Transport(err) && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled)
}
