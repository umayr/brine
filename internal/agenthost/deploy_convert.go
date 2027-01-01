package agenthost

import (
	"github.com/umayr/brine/dill/host"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/internal/agentapi"
)

var actions = map[agentapi.DeployAction]host.Action{
	agentapi.DeployAction_DEPLOY_ACTION_UP:       host.Up,
	agentapi.DeployAction_DEPLOY_ACTION_STOP:     host.Stop,
	agentapi.DeployAction_DEPLOY_ACTION_START:    host.Start,
	agentapi.DeployAction_DEPLOY_ACTION_RESTART:  host.Restart,
	agentapi.DeployAction_DEPLOY_ACTION_DOWN:     host.Down,
	agentapi.DeployAction_DEPLOY_ACTION_REMOVE:   host.Remove,
	agentapi.DeployAction_DEPLOY_ACTION_TEARDOWN: host.Teardown,
	agentapi.DeployAction_DEPLOY_ACTION_JOB:      host.Job,
	agentapi.DeployAction_DEPLOY_ACTION_RECOVER:  host.Recover,
	agentapi.DeployAction_DEPLOY_ACTION_SAVE:     host.Save,
	// It starts a job as job runs one, and is checked as that is.
	agentapi.DeployAction_DEPLOY_ACTION_JOB_START: host.JobStart,
}

// recoverChoices map the choice of a recover. Unspecified is none: Dill refuses
// a recover without one, and every other action with one.
var recoverChoices = map[agentapi.RecoverChoice]host.RecoverChoice{
	agentapi.RecoverChoice_RECOVER_CHOICE_UNSPECIFIED: "",
	agentapi.RecoverChoice_RECOVER_CHOICE_PREVIOUS:    host.RecoverPrevious,
	agentapi.RecoverChoice_RECOVER_CHOICE_CURRENT:     host.RecoverCurrent,
}

var pulls = map[agentapi.PullPolicy]host.PullPolicy{
	agentapi.PullPolicy_PULL_POLICY_UNSPECIFIED: host.PullAsConfigured,
	agentapi.PullPolicy_PULL_POLICY_ALWAYS:      host.PullAlways,
	agentapi.PullPolicy_PULL_POLICY_MISSING:     host.PullMissing,
	agentapi.PullPolicy_PULL_POLICY_NEVER:       host.PullNever,
}

// hostRequest is Dill's request for a message. The project is a snapshot of
// this host that belongs to the request's stack: Brine never names a path.
func (s *Service) hostRequest(d *Deploying, in *agentapi.DeployRequest) (host.Request, error) {
	action, ok := actions[in.GetAction()]
	pull, pullOK := pulls[in.GetPull()]
	choice, choiceOK := recoverChoices[in.GetRecover()]
	if in == nil || !ok || !pullOK || !choiceOK {
		return host.Request{}, agentapi.NewError(agentapi.ReasonInvalidArgument, "the request has no known action")
	}
	if in.GetTimeout() != nil && in.GetTimeout().CheckValid() != nil {
		return host.Request{}, agentapi.NewError(agentapi.ReasonInvalidArgument, "the timeout is not valid")
	}
	request := host.Request{
		Action: action, Stack: in.GetStack(), Services: in.GetServices(), NoDeps: in.GetNoDeps(),
		JobName: in.GetJobName(), RetryJob: in.GetRetryJob(), Prune: in.GetPrune(), ForceRecreate: in.GetForceRecreate(),
		Pull: pull, AllowPrivileged: in.GetAllowPrivileged(), ForceImageRemoval: in.GetForceImageRemoval(), DeleteVolumes: in.GetDeleteVolumes(),
		// Dill refuses it on every action but stop, down and teardown.
		Rollback: in.GetRollback(), Recover: choice, TakeOver: in.GetTakeOver(),
		// Dill refuses each on an action that does not take it.
		SkipSnapshots: in.GetSkipSnapshots(), AcceptData: in.GetAcceptData(), RemoveSnapshots: in.GetRemoveSnapshots(),
	}
	request.Defaults, request.MinFreeDisk = hostDefaults(in.GetDefaults()), in.GetMinFreeDisk()
	if len(in.GetRestore()) > 0 {
		request.Restore = in.GetRestore()
	}
	if in.GetTimeout() != nil {
		request.Timeout = in.GetTimeout().AsDuration()
	}
	// Dill refuses them on every action but up, and one that is not an image ID.
	if len(in.GetImages()) > 0 {
		request.Images = in.GetImages()
	}
	if len(in.GetJobImages()) > 0 {
		request.JobImages = in.GetJobImages()
	}
	if in.GetRecipe() != nil {
		recipe, err := d.recipe(in.GetStack(), in.GetRecipe())
		if err != nil {
			return host.Request{}, err
		}
		// Dill ships for an up only; the other actions use the folder as it is.
		recipe.ShipBinds = d.ShipBinds && recipe.BindRoot != "" && action == host.Up
		request.Recipe = &recipe
	}
	return request, nil
}

// hostDefaults are Dill's for a message. Dill refuses what it cannot take.
func hostDefaults(in *agentapi.HostDefaults) host.HostDefaults {
	return host.HostDefaults{MemoryPercent: int(in.GetMemoryPercent()), PidsLimit: int(in.GetPidsLimit()),
		LogMaxSize: in.GetLogMaxSize(), LogMaxFile: int(in.GetLogMaxFile())}
}

// recipe is Dill's recipe for a message.
func (d *Deploying) recipe(stack string, in *agentapi.DeployRecipe) (host.Recipe, error) {
	dir, root, err := d.snapshotPath(stack, in.GetSnapshotId())
	if err != nil {
		return host.Recipe{}, err
	}
	recipe := host.Recipe{Root: root, Entrypoint: in.GetEntrypoint(), Variables: in.GetVariables()}
	if root != dir {
		recipe.Repository = dir
	}
	if d.BindRoot != nil {
		if recipe.BindRoot, err = d.BindRoot(stack); err != nil {
			return host.Recipe{}, agentapi.NewError(agentapi.ReasonInternal, "the stack's folder for bind mounts is not available: "+err.Error())
		}
	}
	return recipe, nil
}

func resourceMessage(r host.Resource) *agentapi.DeployResource {
	return &agentapi.DeployResource{Kind: string(r.Kind), Name: r.Name, Service: r.Service}
}

func planMessage(p host.Plan) *agentapi.DeployPlan {
	out := &agentapi.DeployPlan{Stack: p.Stack, Action: string(p.Action), Digest: p.Digest, UncheckedSecrets: p.UncheckedSecrets, Imports: p.Imports, ImportsUnknown: p.ImportsUnknown, Held: heldMessages(p.Held)}
	for _, c := range p.Changes {
		change := &agentapi.PlannedChange{
			Resource: resourceMessage(c.Resource), Verb: string(c.Verb), External: c.External, Services: c.Services, Jobs: c.Jobs, Detail: c.Detail,
		}
		if info := c.Container; info != nil {
			change.Container = &agentapi.PlannedContainer{Id: info.ID, Image: info.Image, ImageId: info.ImageID}
			if !info.Created.IsZero() {
				change.Container.Created = timestamppb.New(info.Created)
			}
		}
		for _, f := range c.Fields {
			change.Fields = append(change.Fields, &agentapi.PlannedField{Name: f.Name, Before: f.Before, After: f.After, Redacted: f.Redacted, HostDefault: f.HostDefault})
		}
		for _, f := range c.Defaults {
			change.Defaults = append(change.Defaults, &agentapi.PlannedField{Name: f.Name, After: f.After})
		}
		out.Changes = append(out.Changes, change)
	}
	for _, h := range p.Hooks {
		out.Hooks = append(out.Hooks, &agentapi.PlannedHook{Phase: h.Phase, Job: h.Job, Services: h.Services, Manual: h.Manual, Exec: h.Exec})
	}
	for _, j := range p.Jobs {
		out.Jobs = append(out.Jobs, &agentapi.PlannedJob{Job: j.Job, Change: string(j.Change)})
	}
	for _, s := range p.SaveSchedules {
		out.SaveSchedules = append(out.SaveSchedules, &agentapi.PlannedSaveSchedule{Service: s.Service, Change: string(s.Change)})
	}
	// Dill leaves both nil on every action but up.
	if p.Checks != nil {
		out.Checks = &agentapi.PlanChecks{Items: checkMessages(p.Checks)}
	}
	if p.Images != nil {
		out.Images = &agentapi.PlanImages{}
		for _, i := range p.Images {
			out.Images.Items = append(out.Images.Items, &agentapi.PlannedImage{
				Reference: i.Reference, Platform: i.Platform, Pull: string(i.Pull), Id: i.ID, Services: i.Services, Jobs: i.Jobs, Snapshots: i.Snapshots,
			})
		}
	}
	if p.Action == host.Up || p.Action == host.Job || p.Action == host.JobStart || p.Action == host.Save {
		out.Commands = &agentapi.PlanCommands{LeftOut: uint32(p.CommandsLeftOut)}
		for _, c := range p.Commands {
			out.Commands.Items = append(out.Commands.Items, &agentapi.PlannedCommand{Job: c.Job, Service: c.Service, Name: c.Name, Before: c.Before, After: c.After, Cut: c.Cut})
		}
	}
	for _, step := range p.Snapshots {
		m := &agentapi.PlannedSnapshot{Service: step.Service, Action: string(step.Action), Detail: step.Detail,
			WhileRunning: step.WhileRunning, SharedWith: step.SharedWith, Kind: string(step.Kind),
			SnapshotId: step.SnapshotID, ImageId: step.ImageID, Stops: step.Stops}
		if !step.Created.IsZero() {
			m.Created = timestamppb.New(step.Created)
		}
		out.Snapshots = append(out.Snapshots, m)
	}
	out.DataUnknown = unknownMessages(p.DataUnknown)
	for _, run := range p.Runs {
		out.Runs = append(out.Runs, plannedRunMessage(run))
	}
	out.AsksFirst = p.AsksFirst
	for _, a := range p.Asks {
		out.Asks = append(out.Asks, &agentapi.PlannedAsk{Service: a.Service, Jobs: a.Jobs})
	}
	for _, r := range p.Removals {
		m := &agentapi.PlannedRemoval{Service: r.Service, Waiting: uint32(r.Waiting), Why: r.Why}
		for _, s := range r.Snapshots {
			one := &agentapi.RemovableSnapshot{Id: s.ID, Kind: string(s.Kind), ImageId: s.ImageID, Retry: s.Retry}
			if !s.Created.IsZero() {
				one.Created = timestamppb.New(s.Created)
			}
			m.Snapshots = append(m.Snapshots, one)
		}
		out.Removals = append(out.Removals, m)
	}
	return out
}

func unknownMessages(items []host.DataUnknown) []*agentapi.UnknownData {
	var out []*agentapi.UnknownData
	for _, u := range items {
		out = append(out, &agentapi.UnknownData{Service: u.Service, SnapshotId: u.SnapshotID, RequestId: u.RequestID, Restored: u.Restored, ServiceCreated: u.ServiceCreated})
	}
	return out
}

func checkMessages(checks []host.Check) []*agentapi.PlanCheck {
	var out []*agentapi.PlanCheck
	for _, c := range checks {
		out = append(out, &agentapi.PlanCheck{Id: c.ID, Status: string(c.Status), Resource: resourceMessage(c.Resource), Detail: c.Detail, Remedy: c.Remedy})
	}
	return out
}

func eventMessage(e host.Event) *agentapi.DeployEvent {
	out := &agentapi.DeployEvent{
		Seq: e.Seq, RequestId: e.RequestID, Time: timestamppb.New(e.Time), Kind: string(e.Kind),
		Verb: string(e.Verb), Reason: string(e.Reason), Detail: e.Detail,
	}
	if e.Resource != nil {
		out.Resource = resourceMessage(*e.Resource)
	}
	return out
}

func resultMessage(r host.Result) *agentapi.DeployResult {
	out := &agentapi.DeployResult{
		RequestId: r.RequestID, Stack: r.Stack, Action: string(r.Action), EngineId: r.EngineID,
		Outcome: string(r.Outcome), Reason: string(r.Reason), Events: r.Events, Acknowledged: r.Acknowledged,
	}
	for _, item := range r.Resources {
		out.Resources = append(out.Resources, &agentapi.ResourceResult{
			Resource: resourceMessage(item.Resource), Verb: string(item.Verb), State: string(item.State),
			Reason: string(item.Reason), Detail: item.Detail, ContainerId: item.ContainerID, ImageId: item.ImageID,
			Stopped: item.Stopped, Restarted: item.Restarted,
		})
	}
	for _, step := range r.Steps {
		m := &agentapi.DeployStep{Kind: string(step.Kind), State: string(step.State), Start: timestamppb.New(step.Start), Cause: string(step.Cause)}
		if step.Resource != (host.Resource{}) {
			m.Resource = resourceMessage(step.Resource)
		}
		if !step.End.IsZero() {
			m.End = timestamppb.New(step.End)
		}
		if step.ExitCode != nil {
			m.ExitCode = new(int32(*step.ExitCode))
		}
		out.Steps = append(out.Steps, m)
	}
	return out
}

func secretStateMessage(s host.SecretState) *agentapi.SecretState {
	return &agentapi.SecretState{Grant: grantMessage(s.SecretGrant), Managed: s.Managed, Status: string(s.Status)}
}

func grantMessage(g host.SecretGrant) *agentapi.SecretGrant {
	return &agentapi.SecretGrant{Name: g.Name, Uid: g.UID, Gid: g.GID, Mode: g.Mode}
}

func hostGrant(g *agentapi.SecretGrant) host.SecretGrant {
	return host.SecretGrant{Name: g.GetName(), UID: g.GetUid(), GID: g.GetGid(), Mode: g.GetMode()}
}
