package deploys

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/umayr/brine/internal/history"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// Requests made without the review page. Each plans with the inputs the page
// uses, applies the plan it made and waits for the answer, and is refused where
// a person would have to confirm something first: see hostdeploy.Automate. by is
// who the records say asked. before, where there is one, runs once the plan is
// accepted; nothing is sent until it returns nil.

// automate makes such a request of what in asks.
func (s *Service) automate(ctx context.Context, id store.StackID, in hostdeploy.PlanInput, before func() error) (hostdeploy.AutomateResult, error) {
	in, _, err := s.input(ctx, id, in)
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	return s.Requests.Automate(ctx, in, before)
}

// input is in with the stack's host, variables and project, as the page would
// send them.
func (s *Service) input(ctx context.Context, id store.StackID, in hostdeploy.PlanInput) (hostdeploy.PlanInput, *store.Stack, error) {
	stack, err := s.stacks.Get(id)
	if err == nil {
		err = s.fill(ctx, stack, &in, nil)
	}
	return in, stack, err
}

// fill completes in, which says what is asked of the stack and by whom, with the
// stack's host and what the action takes of its variables and project. notes is
// as for Source.
func (s *Service) fill(ctx context.Context, stack *store.Stack, in *hostdeploy.PlanInput, notes *[]string) error {
	host, deploys := s.Host(stack)
	if !deploys {
		return hostdeploy.ErrNotDeployable
	}
	in.Stack, in.Host, in.Entrypoint = stack.ID, host, stack.EffectiveEntrypoint()
	if in.Action == hostdeploy.ActionRecover {
		return nil // so it works when the stack's files are missing or broken
	}
	// Going back, a save and a job started as last deployed take the files the
	// host kept, so what the stack's own say of the engine does not gate them.
	// Stop and down are not gated either, so that a wrong recipe can still be
	// taken down.
	kept := in.GoBack != "" || in.Action == hostdeploy.ActionSave || in.Deployed
	project := hostdeploy.NeedsProject(in.Action) && !kept
	if project && s.EngineBlocked(stack) {
		return ErrEngine
	}
	var err error
	if in.Variables, err = s.Variables(stack.ID); err != nil {
		return ErrVariables
	}
	if kept {
		return nil
	}
	if project {
		s.keepPlanned(ctx, stack)
	}
	if in.Source, err = s.Source(ctx, stack, notes); err != nil {
		if project || len(in.Services) > 0 {
			return fmt.Errorf("%w: %v", ErrSource, err)
		}
		// A stop or down goes on without the project: the review says so, and
		// Automate runs it by labels only once a person typed the stack's name.
		in.Source = hostdeploy.Source{}
	}
	return nil
}

// keepPlanned keeps what the plan reads as a version, where it was changed outside
// Brine, so that the page can say later which version is deployed.
func (s *Service) keepPlanned(ctx context.Context, stack *store.Stack) {
	if s.versions == nil || stack.Git != nil {
		return
	}
	wait, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	// Only for reading, as whoever plans may have the stack for its run already.
	// One that is being saved goes on without: that save keeps what it leaves.
	unlock, err := s.dill.ReadStackContext(wait, stack.ID)
	if err != nil {
		return
	}
	defer unlock()
	s.versions.Saved(ctx, stack.ID, "", history.Outside)
}

// Plan is the plan of an action. Nothing is saved or sent.
func (s *Service) Plan(ctx context.Context, id store.StackID, by string, action hostdeploy.Action) (hostdeploy.AutomateResult, error) {
	in, _, err := s.input(ctx, id, hostdeploy.PlanInput{Actor: by, Action: action, Transient: true})
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	rec, err := s.Requests.Plan(ctx, in)
	return hostdeploy.AutomateResult{Record: rec}, err
}

// Run plans and applies an action on the whole stack. confirm is the stack name
// a person typed for a teardown; automation passes none, so it never tears down.
func (s *Service) Run(ctx context.Context, id store.StackID, by string, action hostdeploy.Action, confirm string, before func() error) (hostdeploy.AutomateResult, error) {
	return s.automate(ctx, id, hostdeploy.PlanInput{Actor: by, Action: action, SendOptions: hostdeploy.SendOptions{Confirm: confirm}}, before)
}

// RunServices is Run for start, stop or restart of some of the stack's services.
func (s *Service) RunServices(ctx context.Context, id store.StackID, by string, action hostdeploy.Action, services []string) (hostdeploy.AutomateResult, error) {
	return s.automate(ctx, id, hostdeploy.PlanInput{Actor: by, Action: action, Services: services}, nil)
}

// Up is Run for a deploy that puts the previous containers back if it fails, or
// deletes the expired snapshots its plan lists once it succeeds, or both. A host
// that cannot is refused.
func (s *Service) Up(ctx context.Context, id store.StackID, by string, rollback, removeSnapshots bool, takeOver ...string) (hostdeploy.AutomateResult, error) {
	options := hostdeploy.DeployOptions{Rollback: hostdeploy.MustIf(rollback), RemoveSnapshots: hostdeploy.MustIf(removeSnapshots)}
	return s.automate(ctx, id, hostdeploy.PlanInput{Actor: by, Action: hostdeploy.ActionUp, DeployOptions: options, TakeOverVolumes: takeOver}, nil)
}

// Unattended is a deploy for Git auto-deploy, triggers and schedules, which have
// no person to choose rollback: the stack's setting chooses. A host that cannot
// roll back, or a Dill that refuses to for this recipe, gets nothing sent. The
// one deploy that goes without it is the one that replaces a bound file, and its
// record says so.
func (s *Service) Unattended(ctx context.Context, id store.StackID, by string, before func() error) (hostdeploy.AutomateResult, error) {
	in, stack, err := s.input(ctx, id, hostdeploy.PlanInput{Actor: by, Action: hostdeploy.ActionUp})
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

// Job starts one job of a stack from its current files and returns once the host
// has recorded the run: see Started. retry is the caller's explicit choice.
func (s *Service) Job(ctx context.Context, id store.StackID, by, job string, retry bool, takeOver ...string) (hostdeploy.AutomateResult, error) {
	return s.automate(ctx, id, hostdeploy.PlanInput{Actor: by, Action: hostdeploy.ActionJobStart, Job: job, RetryJob: retry, TakeOverVolumes: takeOver}, nil)
}

// backupIDVariable is what a backup job reads its run's ID from. Stack variables
// are all prefixed DILL_VAR_, so none can stand in for it.
const backupIDVariable = "BRINE_BACKUP_ID"

// BackupActor is who a scheduled or asked-for backup's records say ran it.
const BackupActor = "stack backup"

// SaveData saves the data of the stack's services with a snapshot block, with
// the files of its last deploy: see hostdeploy.ActionSave. It deletes the
// expired snapshots too, as a scheduled update does.
func (s *Service) SaveData(ctx context.Context, stack store.StackID, before func() error) (hostdeploy.AutomateResult, error) {
	options := hostdeploy.DeployOptions{RemoveSnapshots: hostdeploy.IfSupported}
	return s.automate(ctx, stack, hostdeploy.PlanInput{Actor: BackupActor, Action: hostdeploy.ActionSave, DeployOptions: options}, before)
}

// SaveDataNow is SaveData that a person asked for by name. It returns once the
// save is sent.
func (s *Service) SaveDataNow(ctx context.Context, stack store.StackID, by string) (hostdeploy.AutomateResult, error) {
	options := hostdeploy.DeployOptions{RemoveSnapshots: hostdeploy.IfSupported}
	return s.automate(ctx, stack, hostdeploy.PlanInput{Actor: by, Action: hostdeploy.ActionSave, DeployOptions: options, SentOnly: true}, nil)
}

// Backup runs a stack's backup job, as Job does, with the run's ID. It never
// retries a job whose last attempt has no known exit.
func (s *Service) Backup(ctx context.Context, stack store.StackID, job, id string, before func() error) (hostdeploy.AutomateResult, error) {
	in, _, err := s.input(ctx, stack, hostdeploy.PlanInput{Actor: BackupActor, Action: hostdeploy.ActionJob, Job: job})
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	vars := map[string]string{backupIDVariable: id}
	maps.Copy(vars, in.Variables)
	in.Variables, in.PerRunVariable = vars, backupIDVariable
	return s.Requests.Automate(ctx, in, before)
}

// TakeDown takes down a stack on this machine before it is deleted. confirm is
// the stack name the person typed; with it, the down may run by the stack's
// labels when its project cannot be used, and removes exactly what a down by
// labels removes.
func (s *Service) TakeDown(ctx context.Context, id store.StackID, by, confirm string) (hostdeploy.AutomateResult, error) {
	stack, err := s.stacks.Get(id)
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	if host, ok := s.Host(stack); !ok || host != hostdeploy.LocalHost {
		return hostdeploy.AutomateResult{}, hostdeploy.ErrNotDeployable
	}
	return s.Run(ctx, id, by, hostdeploy.ActionDown, confirm, nil)
}

// Recover plans and applies a recover with the caller's choice.
func (s *Service) Recover(ctx context.Context, id store.StackID, by string, choice hostdeploy.RecoverChoice) (hostdeploy.AutomateResult, error) {
	return s.automate(ctx, id, hostdeploy.PlanInput{Actor: by, Action: hostdeploy.ActionRecover, Recover: choice}, nil)
}

// RemoveSecretFiles removes the secret files Brine wrote for stack on its host,
// for a delete that asked to.
func (s *Service) RemoveSecretFiles(ctx context.Context, stack *store.Stack) error {
	host, ok := s.Host(stack)
	if !ok {
		return errors.New("the stack's host cannot be asked")
	}
	return s.Requests.RemoveSecretFiles(ctx, stack.ID, host)
}

// ---------------------------------------------------------------- reviewed

// Review plans what a person asks on the stack's page, where in says what and by
// whom, and saves the plan for Apply. Only such a press of Plan evaluates source
// that is held; a stop or down does without it. notes is as for Source.
func (s *Service) Review(ctx context.Context, stack *store.Stack, in hostdeploy.PlanInput, notes *[]string) (*hostdeploy.Record, error) {
	if err := s.fill(ctx, stack, &in, notes); err != nil {
		return nil, err
	}
	in.Seen = hostdeploy.NeedsProject(in.Action)
	return s.Requests.Plan(ctx, in)
}

// Apply sends the plan a person reviewed on the stack's page. pause turns Git
// auto-deploy off before a go back or a restore is sent, so that it cannot
// deploy the new version over it; paused says that it did.
func (s *Service) Apply(ctx context.Context, stack *store.Stack, in hostdeploy.ApplyInput, pause bool) (run *hostdeploy.Run, paused bool, err error) {
	host, deploys := s.Host(stack)
	if !deploys {
		return nil, false, hostdeploy.ErrNotDeployable
	}
	in.Stack, in.Host, in.Seen = stack.ID, host, true
	rec, unread := s.Requests.Store.Load(stack.ID, in.RequestID)
	if in.Variables, err = s.Variables(stack.ID); err != nil && (unread != nil || rec.ActionName() != hostdeploy.ActionRecover) {
		return nil, false, ErrVariables // a recover takes none
	}
	if pause && unread == nil && (rec.GoBack != "" || len(rec.Restores()) > 0) {
		in.BeforeSend = func() error {
			err := s.PauseAutoDeploy(stack.ID)
			paused = err == nil
			return err
		}
	}
	run, err = s.Requests.Apply(ctx, in)
	return run, paused, err
}
