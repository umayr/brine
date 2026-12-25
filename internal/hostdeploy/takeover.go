package hostdeploy

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
)

// ErrNoTakeOver refuses a request that names volumes to take over where the
// host asks for no take-over: what the caller saw is not what is there now.
var ErrNoTakeOver = errors.New("the host has no existing volumes to take over now")

type takeOverKey struct{}

// WithTakeOverVolumes marks the requests made under ctx as confirming a
// take-over of exactly these volumes, which the caller read in a refusal. Only
// the API's owner routes set it, from a field of the request: nothing
// automatic has names to send. No names confirm nothing.
func WithTakeOverVolumes(ctx context.Context, volumes []string) context.Context {
	if len(volumes) == 0 {
		return ctx
	}
	return context.WithValue(ctx, takeOverKey{}, slices.Sorted(slices.Values(volumes)))
}

// TakeOverVolumes are the volumes ctx confirms, sorted, and nil for none.
func TakeOverVolumes(ctx context.Context) []string {
	volumes, _ := ctx.Value(takeOverKey{}).([]string)
	return volumes
}

// ConfirmTakeOver is NeedsTakeOver, passed where ctx names exactly the volumes
// the record would take over. Volumes that could not be read are never
// confirmed, and neither is a take-over of containers alone, which names none.
func (r *Record) ConfirmTakeOver(ctx context.Context) error {
	named := TakeOverVolumes(ctx)
	switch {
	case named == nil:
		return r.NeedsTakeOver()
	case !r.TakeOver:
		return ErrNoTakeOver
	case r.VolumesUnknown || !slices.Equal(named, r.TakeOverVolumes):
		return r.NeedsTakeOver()
	}
	return nil
}

// takeOver decides whether the host has this stack from outside Brine, or data
// left from an earlier stack of its name. A stack is taken over only after an
// explicit review, and never when its containers carry Dill's secret broker or
// secret-enabled labels.
//
// A local stack is Brine's own, as it was for the dill program, which never
// asked who deployed it: its containers are never a take-over, but are checked
// for those labels on every deploy. Only volumes left from an earlier stack of
// its name, or under it, are asked about, while the stack has no containers and this machine's
// agent has neither deployed it nor seen its containers. A volume Dill labelled
// for it that a sent deploy or job did not find there is its own too.
func (s *Service) takeOver(ctx context.Context, c agentapi.HostServiceClient, in PlanInput, born time.Time, plan *agentapi.DeployPlan) (onHost, error) {
	var found onHost
	local := in.Host == LocalHost
	if !local {
		deployed, err := s.Store.DeployedOrMayHave(in.Stack, in.Host, born)
		if err != nil {
			return found, err
		}
		if deployed {
			return found, nil
		}
	}
	var arrived map[string]bool
	move := s.moved(in.Stack, in.Host)
	if move != "" {
		arrived = movedVolumes(ctx, c, move)
	}
	for _, ch := range plan.GetChanges() {
		// A move refuses a host that has the stack's folder, so its files came too.
		if kind := ch.GetResource().GetKind(); move != "" && (kind == "file" || kind == "folder" || kind == "volume" && arrived[ch.GetResource().GetName()]) {
			continue
		}
		switch ch.GetVerb() {
		case "create", "pull", "run":
		default:
			// What the recipe names as external is not the stack's own.
			found.resources = found.resources || !ch.GetExternal()
		}
	}
	list, err := c.ListContainers(ctx, &agentapi.ListContainersRequest{})
	if err != nil {
		return onHost{}, err
	}
	aside := map[string]bool{}
	for _, ct := range list.GetContainers() {
		if ct.GetStack() != in.Stack {
			continue
		}
		found.containers = local
		// One an update set aside is that update's, which a recover settles, and
		// not something an earlier stack left.
		if engine.SetAside(engine.ContainerInfo{Name: ct.GetName(), Stack: ct.GetStack()}) {
			aside[ct.GetName()] = true
		} else {
			found.resources, found.others = true, true
		}
		for k := range ct.GetLabels() {
			if k == "dill.secret-enabled" || strings.HasPrefix(k, "dill.broker") {
				return onHost{}, ErrTakeOverLabel
			}
		}
	}
	if local {
		// What the plan reuses is the stack's own here, so only volumes can ask.
		found = onHost{containers: found.containers}
		if found.containers {
			return found, nil
		}
		deployed, err := s.Store.DeployedLocally(in.Stack, born)
		if err != nil || deployed {
			return found, err
		}
	}
	found.volumes, found.other, found.volumesUnknown = s.stackVolumes(ctx, c, in.Host, in.Stack, plan, aside)
	if local && len(found.volumes) > 0 {
		// A deploy or job that did not succeed still made volumes. Those Dill
		// labelled for this stack, which were not there before it, are its own.
		made, err := s.Store.MadeLocally(in.Stack, born, found.volumes)
		if err != nil {
			return found, err
		}
		found.volumes = slices.DeleteFunc(found.volumes, func(name string) bool {
			_, notDill := found.other[name]
			return !notDill && slices.Contains(made, name)
		})
	}
	return found, nil
}

// onHost is what a host already has of a stack Brine has not deployed there.
type onHost struct {
	containers bool     // containers of the stack, noted for this machine only
	resources  bool     // containers, or resources the plan acts on or reuses
	volumes    []string // volumes of the stack's name, with their data
	// other are those of volumes that Dill did not make, by Compose project.
	other          map[string]string
	volumesUnknown bool // whether there are any could not be read
	others         bool // containers of the stack that no update set aside
}

func (o onHost) needsTakeOver() bool {
	return o.resources || len(o.volumes) > 0 || o.volumesUnknown
}

// stackVolumes names the volumes on the host that a deploy of a stack of this
// name would use with their data: those Dill made for one, and those Dill did
// not make that are named <stack>_<volume>, the name it gives a volume a project
// declares. Dill's plan lists no plain declaration, so the name is what tells;
// other holds the second kind, each with its Compose project, or empty. One the
// stack's own containers mount is already its own. A volume the plan names as
// external is wanted on purpose and is left out, as is one a container in aside
// mounts: an interrupted update's, not an earlier stack's. Volumes that cannot be
// read, or whose owners the agent does not report, are unknown and never none.
// One that the stack's move wrote there is left out.
func (s *Service) stackVolumes(ctx context.Context, c agentapi.HostServiceClient, host, stack string, plan *agentapi.DeployPlan, aside map[string]bool) (names []string, other map[string]string, unknown bool) {
	return listStackVolumes(ctx, c, stack, plan, aside, s.moved(stack, host), false)
}

func (s *Service) moved(stack, host string) string {
	if s.Moved == nil {
		return ""
	}
	return s.Moved(stack, host)
}

// movedVolumes are the volumes on the host that a move made. One that cannot be
// told is not among them, so that a person is asked about it.
func movedVolumes(ctx context.Context, c agentapi.HostServiceClient, move string) map[string]bool {
	ctx, cancel := context.WithTimeout(ctx, volumesTimeout)
	defer cancel()
	out := map[string]bool{}
	list, err := c.ListResources(ctx, &agentapi.ListResourcesRequest{})
	if err != nil {
		return out
	}
	for _, v := range list.GetVolumes().GetItems() {
		if v.GetMoveId() == move {
			out[v.GetName()] = true
		}
	}
	return out
}

// StackVolumes names the volumes of a stack on a host, which deleting the stack
// leaves there, the ones its own containers mount included.
func (s *Service) StackVolumes(ctx context.Context, host, stack string) (names []string, unknown bool) {
	c, err := s.Dir.Client(host)
	if err != nil {
		return nil, true
	}
	names, _, unknown = listStackVolumes(ctx, c, stack, nil, nil, "", true)
	return names, unknown
}

func listStackVolumes(ctx context.Context, c agentapi.HostServiceClient, stack string, plan *agentapi.DeployPlan, aside map[string]bool, move string, mounted bool) (names []string, other map[string]string, unknown bool) {
	ctx, cancel := context.WithTimeout(ctx, volumesTimeout)
	defer cancel()
	list, err := c.ListResources(ctx, &agentapi.ListResourcesRequest{})
	if err != nil || list.GetVolumes() == nil || !list.GetVolumes().GetStacksReported() {
		return nil, nil, true
	}
	containers, err := c.ListContainers(ctx, &agentapi.ListContainersRequest{})
	if err != nil {
		return nil, nil, true
	}
	own := map[string]bool{}
	for _, ct := range containers.GetContainers() {
		if ct.GetStack() == stack {
			own[ct.GetName()] = true
		}
	}
	external := map[string]bool{}
	for _, ch := range plan.GetChanges() {
		if ch.GetExternal() && ch.GetResource().GetKind() == "volume" {
			external[ch.GetResource().GetName()] = true
		}
	}
	for _, v := range list.GetVolumes().GetItems() {
		if move != "" && v.GetMoveId() == move {
			continue
		}
		foreign := v.GetStack() == "" && strings.HasPrefix(v.GetName(), stack+"_") &&
			(mounted || !slices.ContainsFunc(v.GetContainers(), func(n string) bool { return own[n] }))
		if (v.GetStack() != stack && !foreign) || external[v.GetName()] || slices.ContainsFunc(v.GetContainers(), func(n string) bool { return aside[n] }) {
			continue
		}
		names = append(names, v.GetName())
		if foreign {
			if other == nil {
				other = map[string]string{}
			}
			other[v.GetName()] = v.GetComposeProject()
		}
	}
	sort.Strings(names)
	return names, other, false
}

// volumesTimeout bounds the volume listing of a take-over check, so that a host
// that does not answer it is asked about rather than failing the plan.
const volumesTimeout = 30 * time.Second

// stackOnHost reports whether the host has a container of the stack. A listing
// that fails counts as none, which can only make a later deploy ask.
func stackOnHost(ctx context.Context, c agentapi.HostServiceClient, stack string) bool {
	ctx, cancel := context.WithTimeout(ctx, volumesTimeout)
	defer cancel()
	list, err := c.ListContainers(ctx, &agentapi.ListContainersRequest{})
	return err == nil && slices.ContainsFunc(list.GetContainers(), func(ct *agentapi.Container) bool { return ct.GetStack() == stack })
}
