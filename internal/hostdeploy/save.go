package hostdeploy

// A save saves the data of a stack's services and changes nothing else. It is
// Brine's backup of a stack's own data: nobody reviews one. It runs the files
// the host kept of the stack's last successful deploy, never newer ones, so
// that no recipe nobody deployed goes live through a backup, and with the
// variables and secrets that deploy ran.

import (
	"context"
	"crypto/hmac"
	"errors"
	"slices"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/store"
)

// Why a save is not made.
var (
	ErrSaveNeverDeployed = Named("never_deployed", NewNotSent("the stack has no deploy on this host; deploy it first"))
	ErrSaveDeployFailed  = Named("last_deploy_unsuccessful", NewNotSent("the last deploy did not succeed; deploy the stack again"))
	ErrSaveFilesGone     = Named("deployed_files_gone", NewNotSent("the host no longer has the files of the last deploy; deploy the stack again"))
	ErrSaveVariables     = Named("variables_changed_since_deploy", NewNotSent("the variables changed since the last deploy; deploy the stack"))
	ErrSaveSecrets       = Named("secrets_changed_since_deploy", NewNotSent("the secrets changed since the last deploy; deploy the stack"))
	ErrNoSnapshotBlock   = Named("no_snapshot_block", NewNotSent("no service of the deployed stack has a snapshot block; add one and deploy the stack"))
	// ErrNothingRunning skips a save: a stack someone stopped is left so.
	ErrNothingRunning = Named("nothing_running", NewNotSent("none of the services to save is running"))
)

// noSnapshots is Dill's refusal of a save of a recipe without a snapshot block,
// which it says in words alone.
const noSnapshots = "no service of the recipe has a snapshot block, so there is nothing to save"

// lastDeploy is the newest deploy of the stack that was sent to host and not
// declined there, however it ended, or nil.
func (s *Service) lastDeploy(stack store.StackID, host string) (*Record, error) {
	born, err := s.known(stack)
	if err != nil {
		return nil, err
	}
	records, err := s.Store.ListSince(stack, born)
	if err != nil {
		return nil, err
	}
	var last *Record
	for _, r := range records {
		if r.Host == host && r.SentAt != nil && r.Outcome != OutcomeDeclined && IsDeploy(r.ActionName()) &&
			(last == nil || r.SentAt.After(*last.SentAt)) {
			last = r
		}
	}
	return last, nil
}

// askSaved plans a save with the files of the deploy that runs on the host.
func (p *planning) askSaved(ctx context.Context) (err error) {
	p.earlier, err = bounded(ctx, PlanAnswerTimeout, PhaseAnswer, p.savedDeploy)
	if err != nil {
		return err
	}
	p.in.Entrypoint = p.earlier.request().GetRecipe().GetEntrypoint()
	p.req = request(&p.in, p.earlier.SnapshotID)
	p.plan, err = p.planProject(ctx, p.req)
	var refused *Refused
	switch {
	case errors.As(err, &refused) && refused.Refusal.GetDetail() == noSnapshots:
		return ErrNoSnapshotBlock
	case err != nil:
		return err
	}
	return p.somethingRuns(ctx)
}

// savedDeploy is the deploy whose files a save runs: the newest of the stack on
// the host, while the host can still run it with what it ran with.
func (p *planning) savedDeploy(ctx context.Context) (*Record, error) {
	last, err := p.lastDeploy(p.in.Stack, p.in.Host)
	switch {
	case err != nil:
		return nil, err
	case last == nil:
		return nil, ErrSaveNeverDeployed
	case !last.Succeeded():
		return nil, ErrSaveDeployFailed
	case last.EngineID != p.desc.GetEngine().GetId():
		return nil, ErrEngineChanged
	case last.request().GetRecipe() == nil:
		return nil, ErrUnreadable
	}
	if err := p.sameBindings(last); err != nil {
		return nil, err
	}
	kept, err := keptFiles(ctx, p.client, p.in.name)
	if err != nil {
		return nil, err
	}
	if !last.filesKept(kept) {
		return nil, ErrSaveFilesGone
	}
	return last, nil
}

// sameBindings refuses variables or secret bindings other than the deploy ran.
func (p *planning) sameBindings(deployed *Record) error {
	digest, err := p.Store.Digest(p.in.Variables)
	if err != nil {
		return err
	}
	if !hmac.Equal([]byte(digest), []byte(deployed.VariablesDigest)) {
		return ErrSaveVariables
	}
	revision, err := p.bindings(p.in.Stack)
	if err != nil {
		return err
	}
	if revision != deployed.BindingsRevision {
		return ErrSaveSecrets
	}
	return nil
}

// somethingRuns is ErrNothingRunning when no service the plan would save runs.
// Dill restarts the ones it stops, which the plan's changes say; one that it
// saves while it runs is read from the host.
func (p *planning) somethingRuns(ctx context.Context) error {
	if slices.ContainsFunc(p.plan.GetChanges(), func(c *agentapi.PlannedChange) bool { return c.GetVerb() == "restart" }) {
		return nil
	}
	saved := map[string]bool{}
	for _, step := range p.plan.GetSnapshots() {
		if step.GetAction() == "save" {
			saved[step.GetService()] = true
		}
	}
	list, err := bounded(ctx, PlanAnswerTimeout, PhaseAnswer, func(ctx context.Context) (*agentapi.ListContainersResponse, error) {
		return p.client.ListContainers(ctx, &agentapi.ListContainersRequest{})
	})
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(list.GetContainers(), func(c *agentapi.Container) bool {
		return c.GetStack() == p.in.name && saved[c.GetLabels()["dill.service"]] && c.GetState() == "running"
	}) {
		return ErrNothingRunning
	}
	return nil
}

// pullPlan is the plan that says which images applying rec may pull. A save's
// own lists none, so the images of its snapshot commands, which it may pull,
// are those the deploy whose files it runs planned.
func (s *Service) pullPlan(rec *Record, plan *agentapi.DeployPlan) (*agentapi.DeployPlan, error) {
	if rec.ActionName() != ActionSave {
		return plan, nil
	}
	deployed, err := s.Store.Load(rec.StackID, rec.Base)
	if err != nil {
		return nil, err
	}
	of, err := PlanOf(deployed)
	if err != nil {
		return nil, err
	}
	return &agentapi.DeployPlan{Action: string(ActionSave), Images: of.GetImages()}, nil
}
