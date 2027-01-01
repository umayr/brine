package hostdeploy

import (
	"context"
	"maps"
	"slices"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/store"
)

// Going back deploys an earlier successful deploy again: the project the host
// kept of it, run with the image IDs its containers had. It restores containers
// and configuration, never data, and nothing is pulled. The workspace or Git
// source is not touched. Variables and secrets are the current ones.

// GoBackError says what is missing to go back to a deploy.
type GoBackError struct{ Missing string }

func (e *GoBackError) Error() string { return "cannot go back to this version: " + e.Missing }

// Succeeded reports whether the record is a deploy that succeeded, which is what
// can be gone back to.
func (r *Record) Succeeded() bool {
	return IsDeploy(r.ActionName()) && r.Final() && r.Outcome == OutcomeSucceeded
}

// RunningNow is the record that last may have changed which version the stack
// runs, or nil. A review, a declined or fenced request, a job, a save, a start,
// stop or restart, and a request that failed without leaving a change do not.
func RunningNow(records []*Record) *Record {
	var out *Record
	for _, r := range records {
		switch r.ActionName() {
		case ActionJob, ActionJobStart, ActionSave, ActionStart, ActionStop, ActionRestart:
			continue
		}
		if r.State == StateReviewed || r.LeftNoChange() {
			continue
		}
		if out == nil || r.CreatedAt.After(out.CreatedAt) {
			out = r
		}
	}
	return out
}

// Unsettled reports whether the request that last changed the containers is a
// deploy that did not succeed. What it left may not be ready, although a plan
// finds nothing to change; deploying again starts it and waits for it.
func Unsettled(records []*Record) bool {
	r := RunningNow(records)
	return r != nil && IsDeploy(r.ActionName()) && !r.Succeeded()
}

// LeftNoChange reports whether a request that was sent certainly left the
// containers as they were: it was fenced or declined, a beforeStop job ended
// it, or it failed or was cancelled and Dill says nothing was attempted, or what
// was is put back.
func (r *Record) LeftNoChange() bool {
	if r.Fenced || r.Outcome == OutcomeDeclined || r.FailedBeforeStop() != nil {
		return true
	}
	if r.Outcome != OutcomeFailed && r.Outcome != OutcomeCancelled {
		return false
	}
	if r.RollbackState() == RolledBack {
		return true
	}
	resources := ResultOf(r).GetResources()
	return len(resources) > 0 && !slices.ContainsFunc(resources, func(item *agentapi.ResourceResult) bool {
		return item.GetState() != "not_attempted" && item.GetState() != "kept"
	})
}

// ChangedVariables names the variables that were added, removed or changed
// between two deploys. known is false when an older record kept too little to
// tell. Values are not kept.
func (s *Store) ChangedVariables(then, now *Record) (names []string, known bool) {
	if then.VariablesDigest == now.VariablesDigest {
		return nil, true
	}
	if then.VariableDigests == nil {
		// Without a digest of each, only a deploy that had none can be told.
		if empty, err := s.Digest(nil); err != nil || then.VariablesDigest != empty {
			return nil, false
		}
	}
	for name, digest := range now.VariableDigests {
		if then.VariableDigests[name] != digest {
			names = append(names, name)
		}
	}
	for name := range then.VariableDigests {
		if _, ok := now.VariableDigests[name]; !ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names, len(names) > 0
}

// GoBacks is what a stack's host has now to go back with.
type GoBacks struct {
	host, engine string
	snapshots    map[string]string // ID to digest
	images       ImagePresence
}

// GoBacks asks the host what it can run and which uploads and images it still
// has. It changes nothing.
func (s *Service) GoBacks(ctx context.Context, stack store.StackID, host string) (*GoBacks, error) {
	name, err := s.nameOf(stack)
	if err != nil {
		return nil, err
	}
	client, desc, err := s.describe(ctx, host)
	if err != nil {
		return nil, err
	}
	kept, err := keptFiles(ctx, client, name)
	if err != nil {
		return nil, err
	}
	// Images that could not be read rule nothing out: the plan asks Dill.
	return &GoBacks{host: host, engine: desc.GetEngine().GetId(), snapshots: kept, images: s.HostImages(ctx, host)}, nil
}

// keptFiles are the project uploads the host still has of the stack: ID to
// digest.
func keptFiles(ctx context.Context, c agentapi.HostServiceClient, stack string) (map[string]string, error) {
	list, err := c.ListSnapshots(ctx, &agentapi.ListSnapshotsRequest{Stack: stack})
	if err != nil {
		return nil, err
	}
	kept := map[string]string{}
	for _, snapshot := range list.GetSnapshots() {
		if snapshot.GetStack() == stack {
			kept[snapshot.GetSnapshotId()] = snapshot.GetDigest()
		}
	}
	return kept, nil
}

// filesKept reports whether the files the record sent are among those kept.
func (r *Record) filesKept(kept map[string]string) bool {
	return r.SnapshotID != "" && r.ArchiveDigest != "" && kept[r.SnapshotID] == r.ArchiveDigest
}

// Images returns the image ID each service and hook job of the deploy ran, or a
// GoBackError saying why it cannot be deployed again.
func (g *GoBacks) Images(r *Record) (services, jobs map[string]string, err error) {
	switch {
	case !r.Succeeded():
		return nil, nil, &GoBackError{"it is not a deploy that succeeded"}
	case r.Host != g.host:
		return nil, nil, &GoBackError{"it was deployed to another host"}
	case r.EngineID != g.engine:
		return nil, nil, &GoBackError{"the host's engine changed since then"}
	case !r.filesKept(g.snapshots):
		return nil, nil, &GoBackError{"the host no longer has the files of that deploy"}
	}
	if services, jobs, err = recordedImages(r); err != nil {
		return nil, nil, err
	}
	for _, service := range slices.Sorted(maps.Keys(services)) {
		if g.images.Gone(services[service]) {
			return nil, nil, &GoBackError{"the host no longer has the image that service " + service + " ran"}
		}
	}
	for _, job := range slices.Sorted(maps.Keys(jobs)) {
		if g.images.Gone(jobs[job]) {
			return nil, nil, &GoBackError{"the host no longer has the image that job " + job + " ran"}
		}
	}
	return services, jobs, nil
}

// recordedImages reads the image IDs from a deploy's plan and result. A service
// or hook job whose image was not recorded makes the whole deploy one that
// cannot be run again: nothing is left to a tag.
func recordedImages(r *Record) (services, jobs map[string]string, err error) {
	plan, perr := PlanOf(r)
	result := ResultOf(r)
	if perr != nil || result == nil {
		return nil, nil, &GoBackError{"its plan or result cannot be read"}
	}
	images := plan.GetImages().GetItems()

	ran := map[string]string{}
	for _, res := range result.GetResources() {
		service := res.GetResource().GetService()
		switch {
		case res.GetResource().GetKind() != "container" || service == "" || res.GetVerb() == "remove":
		case slices.Contains([]string{"failed", "unknown", "not_attempted"}, res.GetState()):
		case res.GetImageId() != "":
			ran[service] = res.GetImageId()
		}
	}
	// The services the deploy covered.
	covered := map[string]bool{}
	for _, image := range images {
		for _, service := range image.GetServices() {
			covered[service] = true
		}
	}
	for _, c := range plan.GetChanges() {
		if res := c.GetResource(); res.GetKind() == "container" && res.GetService() != "" && c.GetVerb() != "remove" {
			covered[res.GetService()] = true
		}
	}
	if len(covered) == 0 {
		return nil, nil, &GoBackError{"which services it ran was not recorded"}
	}
	services = map[string]string{}
	for service := range covered {
		if ran[service] == "" {
			return nil, nil, &GoBackError{"the image that service " + service + " ran was not recorded"}
		}
		services[service] = ran[service]
	}

	// Dill reports the image of a job's container. A job that got none, as one
	// that had already succeeded, has the one the plan found for it, unless it
	// pulls each time.
	required := map[string]bool{}
	for _, hook := range plan.GetHooks() {
		if !hook.GetManual() && !hook.GetExec() {
			required[hook.GetJob()] = true
		}
	}
	if len(required) > 0 && plan.GetImages() == nil {
		return nil, nil, &GoBackError{"the images its hook jobs ran were not recorded"}
	}
	jobs = map[string]string{}
	for _, image := range images {
		for _, job := range image.GetJobs() {
			if image.GetId() != "" && image.GetPull() != "always" {
				jobs[job] = image.GetId()
			}
		}
	}
	for _, res := range result.GetResources() {
		if res.GetResource().GetKind() == "job" && res.GetImageId() != "" {
			jobs[res.GetResource().GetName()] = res.GetImageId()
		}
	}
	for job := range required {
		if jobs[job] == "" {
			return nil, nil, &GoBackError{"the image that job " + job + " ran was not recorded"}
		}
	}
	return services, jobs, nil
}
