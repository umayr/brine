package agenthost

import (
	"context"
	"path/filepath"
	"slices"
	"strings"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
)

// Brine's own agent hands the engine paths inside Brine's data folder, for
// relative bind mounts and delivered files. In a container that works only when
// the folder is mounted at the same path as on the engine's host.

const (
	unseenFolder = "the engine does not see Brine's data folder: Brine runs in a container, and this folder is not at the same path on the engine's host"
	unseenRemedy = `mount a host folder at the same path inside and outside and point --data-dir at it, as "Docker" in the README shows`
)

// unseen reports that the engine does not have dir at this path: Brine's own
// container says where the folder comes from. It is false whenever that cannot
// be told.
func (s *Service) unseen(ctx context.Context, dir string) bool {
	source, destination, told := s.ownMount(ctx, dir)
	switch {
	case !told:
		return false
	case destination == "":
		return true // the folder is in the container's own layer
	case source == "":
		return false
	}
	rel, _ := relative(destination, dir)
	// Docker Desktop reports the Mac's folders under /host_mnt.
	return filepath.Join(strings.TrimPrefix(source, "/host_mnt"), rel) != filepath.Clean(dir)
}

// InOwnLayer reports that dir is on no mount of Brine's own container, so what
// is in it is lost with the container. It is false whenever that cannot be told.
func (s *Service) InOwnLayer(ctx context.Context, dir string) bool {
	_, destination, told := s.ownMount(ctx, dir)
	return told && destination == ""
}

// ownMount is the mount of Brine's own container that dir is on, with no
// destination if it is on none. told is false where Brine does not run in a
// container or the engine does not say.
func (s *Service) ownMount(ctx context.Context, dir string) (source, destination string, told bool) {
	if !s.OwnDataFolder || s.Self == "" || s.Engine == nil || dir == "" {
		return "", "", false
	}
	ctx, cancel := context.WithTimeout(ctx, describeTimeout)
	defer cancel()
	own, err := s.Engine.InspectContainer(ctx, s.Self)
	if err != nil || own == nil || own.Mounts == nil {
		return "", "", false
	}
	for _, m := range own.Mounts {
		if _, inside := relative(m.Destination, dir); inside && len(m.Destination) > len(destination) {
			source, destination = m.Source, m.Destination
		}
	}
	return source, destination, true
}

func relative(base, path string) (string, bool) {
	rel, err := filepath.Rel(base, path)
	return rel, err == nil && filepath.IsLocal(rel)
}

// refuseUnseen fails the checks of a plan that would mount or deliver files
// from a folder the engine does not see, so that nothing is changed.
func (s *Service) refuseUnseen(ctx context.Context, bindRoot string, plan *host.Plan) bool {
	if bindRoot == "" {
		return false
	}
	mounted := func(c host.Check) bool {
		if c.ID != host.CheckBindSource {
			return false
		}
		_, inside := relative(bindRoot, c.Resource.Name)
		return inside
	}
	delivers := slices.ContainsFunc(plan.Changes, func(c host.Change) bool {
		return (c.Resource.Kind == host.File || c.Resource.Kind == host.Folder) &&
			c.Verb != host.VerbNone && c.Verb != host.VerbKeep
	})
	if !delivers && !slices.ContainsFunc(plan.Checks, mounted) || !s.unseen(ctx, bindRoot) {
		return false
	}
	// What Dill found of these paths was about Brine's container.
	plan.Checks = append(slices.DeleteFunc(plan.Checks, mounted), host.Check{
		ID: host.CheckBindSource, Status: host.CheckFail,
		Resource: host.Resource{Kind: host.Bind, Name: bindRoot}, Detail: unseenFolder, Remedy: unseenRemedy,
	})
	return true
}

// unseenRefusal refuses an Apply that [Service.refuseUnseen] would fail. It
// plans only where the engine does not see the folder.
func (s *Service) unseenRefusal(ctx context.Context, d *Deploying, request host.Request) *agentapi.Refusal {
	if request.Recipe == nil || !s.unseen(ctx, request.Recipe.BindRoot) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, deployReadTimeout)
	defer cancel()
	plan, err := d.Deployer.Plan(ctx, request)
	// A plan that fails is left to Apply, which refuses it in Dill's words.
	if err != nil || !s.refuseUnseen(ctx, request.Recipe.BindRoot, &plan) {
		return nil
	}
	return &agentapi.Refusal{Reason: string(host.ReasonCheckFailed), Detail: unseenFolder + "; " + unseenRemedy, Checks: checkMessages(plan.Checks)}
}
