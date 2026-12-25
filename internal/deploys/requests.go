package deploys

import (
	"context"
	"errors"
	"fmt"
	"maps"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// Requests made without the review page. Each plans with the inputs the page
// uses, applies the plan it made and waits for the answer, and is refused where
// a person would have to confirm something first: see hostdeploy.Automate. by is
// who the records say asked. before, where there is one, runs once the plan is
// accepted; nothing is sent until it returns nil.

// Input is what such a request plans: the stack's host, variables and project,
// as the page would send them. confirm is the stack's name as a person typed it.
func (s *Service) Input(ctx context.Context, name, by string, action hostdeploy.Action, confirm string, services []string) (hostdeploy.PlanInput, *store.Stack, error) {
	var none hostdeploy.PlanInput
	stack, err := s.stacks.Get(name)
	if err != nil {
		return none, nil, err
	}
	host, deploys := s.Host(stack)
	if !deploys {
		return none, nil, hostdeploy.ErrNotDeployable
	}
	if hostdeploy.NeedsProject(action) && s.EngineBlocked(stack) {
		return none, nil, ErrEngine // stop and down are not gated, as on the page
	}
	vars, err := s.Variables(name)
	if err != nil {
		return none, nil, ErrVariables
	}
	src, err := s.Source(ctx, stack, nil)
	if err != nil {
		if hostdeploy.NeedsProject(action) || len(services) > 0 {
			return none, nil, fmt.Errorf("%w: %v", ErrSource, err)
		}
		// A stop or down goes on without the project, as on the page; Automate
		// then refuses to run it by labels unless a person typed the name.
		src = hostdeploy.Source{}
	}
	return hostdeploy.PlanInput{
		Stack: name, Host: host, Actor: by, Entrypoint: stack.EffectiveEntrypoint(),
		Variables: vars, Source: src, Action: action, Services: services, SendOptions: hostdeploy.SendOptions{Confirm: confirm},
	}, stack, nil
}

// Plan is the plan of an action. Nothing is saved or sent.
func (s *Service) Plan(ctx context.Context, name, by string, action hostdeploy.Action) (hostdeploy.AutomateResult, error) {
	in, _, err := s.Input(ctx, name, by, action, "", nil)
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	in.Transient = true
	rec, err := s.Requests.Plan(ctx, in)
	return hostdeploy.AutomateResult{Record: rec}, err
}

// Run plans and applies an action on the whole stack. confirm is the stack name
// a person typed for a teardown; automation passes none, so it never tears down.
func (s *Service) Run(ctx context.Context, name, by string, action hostdeploy.Action, confirm string, before func() error) (hostdeploy.AutomateResult, error) {
	in, _, err := s.Input(ctx, name, by, action, confirm, nil)
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	return s.Requests.Automate(ctx, in, before)
}

// RunServices is Run for start, stop or restart of some of the stack's services.
func (s *Service) RunServices(ctx context.Context, name, by string, action hostdeploy.Action, services []string) (hostdeploy.AutomateResult, error) {
	in, _, err := s.Input(ctx, name, by, action, "", services)
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	return s.Requests.Automate(ctx, in, nil)
}

// Up is Run for a deploy that puts the previous containers back if it fails, or
// deletes the expired snapshots its plan lists once it succeeds, or both. A host
// that cannot is refused.
func (s *Service) Up(ctx context.Context, name, by string, rollback, removeSnapshots bool) (hostdeploy.AutomateResult, error) {
	in, _, err := s.Input(ctx, name, by, hostdeploy.ActionUp, "", nil)
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	in.Rollback, in.RemoveSnapshots = hostdeploy.MustIf(rollback), hostdeploy.MustIf(removeSnapshots)
	return s.Requests.Automate(ctx, in, nil)
}

// Unattended is a deploy for Git auto-deploy, triggers and schedules, which have
// no person to choose rollback: the stack's setting chooses. A host that cannot
// roll back, or a Dill that refuses to for this recipe, gets nothing sent. The
// one deploy that goes without it is the one that replaces a bound file, and its
// record says so.
func (s *Service) Unattended(ctx context.Context, name, by string, before func() error) (hostdeploy.AutomateResult, error) {
	in, stack, err := s.Input(ctx, name, by, hostdeploy.ActionUp, "", nil)
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	return s.unattended(ctx, stack, in, before)
}

// unattended sends in, a deploy or an update, with rollback as the stack's
// setting chooses.
func (s *Service) unattended(ctx context.Context, stack *store.Stack, in hostdeploy.PlanInput, before func() error) (hostdeploy.AutomateResult, error) {
	in.Rollback, in.RollbackBySetting = hostdeploy.MustIf(stack.AutoRollback), true
	// It deletes expired snapshots too, which takes the recipe's own remove
	// command; the setting says so.
	in.RemoveSnapshots = hostdeploy.IfSupported
	out, err := s.Requests.Automate(ctx, in, before)
	if stack.AutoRollback && !out.Sent && hostdeploy.ReasonOf(err) == hostdeploy.ReasonUnsupported {
		err = fmt.Errorf("%w: %w", hostdeploy.ErrRollbackRefused, err)
	}
	return out, err
}

// Job runs one job of a stack. retry is the caller's explicit choice.
func (s *Service) Job(ctx context.Context, name, by, job string, retry bool) (hostdeploy.AutomateResult, error) {
	in, _, err := s.Input(ctx, name, by, hostdeploy.ActionJob, "", nil)
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	in.Job, in.RetryJob = job, retry
	return s.Requests.Automate(ctx, in, nil)
}

// backupIDVariable is what a backup job reads its run's ID from. Stack variables
// are all prefixed BRINE_VAR_, so none can stand in for it.
const backupIDVariable = "BRINE_BACKUP_ID"

// BackupActor is who a scheduled or asked-for backup's records say ran it.
const BackupActor = "stack backup"

// Backup runs a stack's backup job, as Job does, with the run's ID. It never
// retries a job whose last attempt has no known exit.
func (s *Service) Backup(ctx context.Context, name, job, id string, before func() error) (hostdeploy.AutomateResult, error) {
	in, _, err := s.Input(ctx, name, BackupActor, hostdeploy.ActionJob, "", nil)
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	vars := map[string]string{backupIDVariable: id}
	maps.Copy(vars, in.Variables)
	in.Job, in.Variables, in.PerRunVariable = job, vars, backupIDVariable
	return s.Requests.Automate(ctx, in, before)
}

// TakeDown takes down a stack on this machine before it is deleted. confirm is
// the stack name the person typed; with it, the down may run by the stack's
// labels when its project cannot be used, and removes exactly what a down by
// labels removes.
func (s *Service) TakeDown(ctx context.Context, name, by, confirm string) (hostdeploy.AutomateResult, error) {
	stack, err := s.stacks.Get(name)
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	if host, ok := s.Host(stack); !ok || host != hostdeploy.LocalHost {
		return hostdeploy.AutomateResult{}, hostdeploy.ErrNotDeployable
	}
	return s.Run(ctx, name, by, hostdeploy.ActionDown, confirm, nil)
}

// Recover plans and applies a recover with the caller's choice.
func (s *Service) Recover(ctx context.Context, name, by string, choice hostdeploy.RecoverChoice) (hostdeploy.AutomateResult, error) {
	stack, err := s.stacks.Get(name)
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	host, deploys := s.Host(stack)
	if !deploys {
		return hostdeploy.AutomateResult{}, hostdeploy.ErrNotDeployable
	}
	return s.Requests.Automate(ctx, hostdeploy.PlanInput{Stack: name, Host: host, Actor: by, Action: hostdeploy.ActionRecover, Recover: choice}, nil)
}

// RemoveSecretFiles removes the secret files Brine wrote for stack on its host,
// for a delete that asked to.
func (s *Service) RemoveSecretFiles(ctx context.Context, stack *store.Stack) error {
	host, ok := s.Host(stack)
	if !ok {
		return errors.New("the stack's host cannot be asked")
	}
	return s.Requests.RemoveSecretFiles(ctx, stack.Name, host)
}
