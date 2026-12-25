package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/api"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/web"
)

// hostStacks lets the API run a host stack's up, stop and down. It is the
// reviewed path without the review: plan, then apply that plan, saved before it
// is sent and never resent, waiting for Dill's answer. Whatever a person would
// have to confirm in the review (taking over a stack Brine did not deploy, or
// running a stop by labels without the project) is refused instead, since no
// one is there to read it.
type hostStacks struct{ s *Server }

var _ api.HostStacks = hostStacks{}

// apiRefusalWords is what the stack page says of err. A refusal over secret
// files is named in full by its reason, so nothing is added to it.
func apiRefusalWords(w *web.Handler, stack string, err error) string {
	var secret *secretfiles.Error
	if w == nil || errors.As(err, &secret) {
		return ""
	}
	return w.RefusalWords(stack, err)
}

// apiRefusalReason is hostRefusalReason for the API. A refusal over secret
// files names the secret and the fixed reason after the word, never a value.
func apiRefusalReason(w *web.Handler, err error) string {
	if errors.Is(err, hostdeploy.ErrNotReady) || errors.Is(err, hosts.ErrChecking) {
		return "host_not_ready: try again"
	}
	if errors.Is(err, hostdeploy.ErrNeedsApproval) {
		return "waiting_for_approval"
	}
	if errors.Is(err, hostdeploy.ErrOwnerOnly) {
		return "owner_only"
	}
	var pull *web.PullError
	var mixed *web.PlatformNeverError
	var login *web.PlatformLoginError
	var takeOver *hostdeploy.TakeOverError
	var missing *hostdeploy.GoBackError
	switch {
	case errors.Is(err, hostdeploy.ErrHostBusy):
		return "host_busy: " + hostdeploy.ErrHostBusy.Error()
	case errors.Is(err, hostdeploy.ErrNoTakeOver):
		return "take_over_not_needed"
	case errors.As(err, &takeOver) && len(takeOver.Volumes) > 0:
		reason := "take_over_needs_review: existing volumes " + strings.Join(takeOver.Volumes, ", ")
		if takeOver.Containers {
			reason += "; the host also has containers of this stack, which confirming takes over"
		}
		return reason
	case errors.As(err, &takeOver) && takeOver.Unknown:
		return "take_over_needs_review: volumes unknown"
	case errors.As(err, &login):
		return "platform_with_registry_login: " + login.Error()
	case errors.As(err, &pull) && pull.Login:
		return "pull_login_required: " + pull.Image + " (" + pull.Refusal() + ")"
	case errors.As(err, &mixed):
		return "platform_with_pull_never: " + mixed.Error()
	case errors.As(err, &pull) && pull.Unknown:
		return "pull_unknown: " + pull.Image
	case errors.As(err, &pull):
		return "pull_failed: " + pull.Image
	case errors.Is(err, web.ErrRegistryLogin):
		return "registry_credentials_unused"
	case errors.Is(err, hostdeploy.ErrSnapshotGone):
		return "no_such_snapshot"
	case errors.Is(err, hostdeploy.ErrUnrecordedSnapshot):
		return "unrecorded_snapshot_not_confirmed"
	case errors.Is(err, hostdeploy.ErrRestoreUnsupported), errors.Is(err, hostdeploy.ErrSnapshotsUnsupported):
		return "restore_unsupported"
	case errors.Is(err, hostdeploy.ErrRemovalUnsupported):
		return "snapshot_removal_unsupported"
	case errors.Is(err, hostdeploy.ErrNoImages), errors.Is(err, hostdeploy.ErrImageName):
		return "project_images_unavailable"
	case errors.Is(err, hostdeploy.ErrImageMissing):
		return "image_unavailable: " + err.Error()
	case errors.As(err, &missing):
		return "cannot_go_back: " + missing.Missing
	case errors.Is(err, web.ErrPauseAutoDeploy):
		return "auto_deploy_not_paused"
	case errors.Is(err, hostdeploy.ErrFilesChanged):
		return "files_changed"
	case errors.Is(err, hostdeploy.ErrBindingsChanged):
		return "bindings_changed"
	case errors.Is(err, hostdeploy.ErrNotFound), errors.Is(err, hostdeploy.ErrNotReviewed):
		return "review_replaced"
	}
	var secret *secretfiles.Error
	if errors.As(err, &secret) {
		if secret.Name == "" {
			return "secrets_unavailable: " + secret.Reason
		}
		return "secrets_unavailable: " + secret.Name + " (" + secret.Reason + ")"
	}
	var refusedHost *hosts.RefusedError
	if errors.As(err, &refusedHost) {
		return "host_refused: " + refusedHost.Reason
	}
	if errors.Is(err, web.ErrMayBeWriting) {
		return "restore_may_still_be_writing"
	}
	// The two of Dill's refusals that say what to ask for next.
	var refused *hostdeploy.Refused
	if errors.As(err, &refused) {
		switch refused.Reason() {
		case hostdeploy.ReasonDataUnknown:
			return refused.Refusal.GetReason() + dataUnknownWords(refused.Refusal.GetDataUnknown())
		case hostdeploy.ReasonUpdateInterrupted, hostdeploy.ReasonUnsupported:
			return refused.Refusal.GetReason()
		case "image_unavailable": // which of a go back's images are gone
			return refused.Refusal.GetReason() + ": " + refused.Refusal.GetDetail()
		}
		if refused.Upgrade != "" {
			return "plan_refused: " + refused.Upgrade
		}
	}
	return hostRefusalReason(w, err)
}

func (h hostStacks) Run(r *http.Request, stack, actor, action, confirm string) api.HostRun {
	return h.run(r, stack, actor, func(ctx context.Context, name string) (hostdeploy.AutomateResult, error) {
		return h.s.web.AutomateHostDeploy(ctx, stack, name, hostdeploy.Action(action), confirm, true, nil)
	})
}

// GoBack is Run for a deploy of the earlier one with that request ID.
func (h hostStacks) GoBack(r *http.Request, stack, actor, earlier string, pause bool) api.HostRun {
	var back web.GoBackResult
	run := h.run(r, stack, actor, func(ctx context.Context, name string) (hostdeploy.AutomateResult, error) {
		var err error
		back, err = h.s.web.AutomateHostGoBack(ctx, stack, name, earlier, pause)
		return back.AutomateResult, err
	})
	if run.Refused != "" {
		return run
	}
	notes := []string{run.Note, "Containers and configuration are restored, not data."}
	switch {
	case len(back.Changed) > 0:
		notes = append(notes, "Variables changed since that deploy, and the current values were used: "+strings.Join(back.Changed, ", ")+".")
	case !back.Known:
		notes = append(notes, "Current variables were used; Brine cannot tell which changed since that deploy.")
	}
	if back.Paused {
		notes = append(notes, "Git auto-deploy is paused.")
	}
	run.Note = strings.TrimSpace(strings.Join(notes, " "))
	return run
}

// RunJob is Run for one job, with what Dill reported for each job it ran.
func (h hostStacks) RunJob(r *http.Request, stack, actor, job string, retry bool) api.HostRun {
	var last *hostdeploy.Record
	var refusal error
	run := h.run(r, stack, actor, func(ctx context.Context, name string) (hostdeploy.AutomateResult, error) {
		out, err := h.s.web.AutomateHostJob(ctx, stack, name, job, retry)
		last, refusal = out.Record, err
		return out, err
	})
	// The two refusals a caller can act on have words of their own.
	var refused *hostdeploy.Refused
	switch {
	case run.Refused == "":
	case hostdeploy.NeedsRetry(refusal, job):
		run.Refused = "job_retry_required"
	case errors.As(refusal, &refused) && refused.Refusal.GetDetail() == "unknown job":
		run.Refused = "unknown_job"
	}
	if run.Refused == "" && last != nil {
		run.Jobs = jobsRun(last)
	}
	return run
}

// jobsRun is what Dill reported for each job of a request, as "name: state".
func jobsRun(rec *hostdeploy.Record) (out []string) {
	for _, res := range hostdeploy.ResultOf(rec).GetResources() {
		if res.GetResource().GetKind() == "job" {
			out = append(out, res.GetResource().GetName()+": "+res.GetState())
		}
	}
	return out
}

// RunService is Run for start, stop or restart of one service.
func (h hostStacks) RunService(r *http.Request, stack, actor, action, service string) api.HostRun {
	return h.run(r, stack, actor, func(ctx context.Context, name string) (hostdeploy.AutomateResult, error) {
		return h.s.web.AutomateHostDeployService(ctx, stack, name, hostdeploy.Action(action), service)
	})
}

func (h hostStacks) run(r *http.Request, stack, actor string, automate func(ctx context.Context, actor string) (hostdeploy.AutomateResult, error)) api.HostRun {
	var run api.HostRun
	if h.s.web == nil || !h.s.web.HostDeployReady() {
		run.Refused = "host_not_deployable"
		return run
	}
	out, err := automate(r.Context(), apiActor(actor))
	if err != nil && !out.Sent {
		run.Refused, run.Words = apiRefusalReason(h.s.web, err), apiRefusalWords(h.s.web, stack, err)
		return run
	}
	return h.told(r.Context(), out)
}

// apiActor is who the records say asked for something through the API.
func apiActor(name string) string { return "api: " + cmp.Or(name, "api") }

// outcomeTold is success, failure or unknown, and why.
func outcomeTold(out hostdeploy.AutomateResult) (outcome, reason string) {
	_, outcome, _, reason = hostOutcome(out)
	if outcome == "unavailable" { // declined by the host: nothing ran
		outcome = "failure"
	}
	return outcome, reason
}

// told is what is known of a request that was sent.
func (h hostStacks) told(ctx context.Context, out hostdeploy.AutomateResult) api.HostRun {
	var run api.HostRun
	if out.Record != nil {
		run.RequestID = out.Record.RequestID
		for _, o := range h.s.web.FailedOutput(ctx, out.Record) {
			run.Output = append(run.Output, o.Of()+" failed: "+o.Detail)
			if o.Unavailable {
				run.Output = append(run.Output, o.Of()+": its output could not be read")
			}
			for _, line := range o.Lines {
				run.Output = append(run.Output, o.Of()+" | "+line)
			}
		}
	}
	run.Outcome, run.Reason = outcomeTold(out)
	if out.Record != nil {
		for _, x := range hostdeploy.SnapshotResults(out.Record) {
			name := x.Service
			if x.Operation == "remove" { // one service can have several
				name += " " + x.ID
			}
			run.Snapshots = append(run.Snapshots, x.Operation+" "+name+": "+x.State)
		}
		for _, c := range hostdeploy.ResultOf(out.Record).GetChecks() {
			checkShown(ctx, c)
			run.Checks = append(run.Checks, api.HostCheck{ID: c.GetId(), Status: c.GetStatus(), Kind: c.GetResource().GetKind(), Name: c.GetResource().GetName(), Service: c.GetResource().GetService(), Detail: c.GetDetail(), Remedy: c.GetRemedy()})
		}
		switch out.Record.RollbackState() {
		case hostdeploy.RolledBack:
			run.Note = "The update did not succeed and the previous containers are back. Data is not restored."
		case hostdeploy.RollbackUncertain:
			run.Note = "The outcome is unknown: the previous containers may not all be back. Data is not restored."
		}
		if note := web.RestoredNote(out.Record); note != "" {
			run.Note = note
		}
		for _, f := range hostdeploy.SaveFailed(out.Record) {
			switch {
			case !f.Stopped:
				run.Note = "The save of " + f.Service + " may still be running. Check on the host that the command is no longer running."
			case out.Record.AfterSave[f.Service] == hostdeploy.ServiceRunning:
				run.Note = "Saving " + f.Service + " failed, so the update stopped. It is running again."
			case out.Record.AfterSave[f.Service] == hostdeploy.ServiceDown:
				run.Note = "Saving " + f.Service + " failed, so the update stopped. It is not running."
			default:
				run.Note = "Saving " + f.Service + " failed, so the update stopped. Whether it is running again is unknown."
			}
			if f.Stopped {
				run.Note += " If there is nothing worth saving, as after its volume was deleted, the review on the stack's page can skip the save."
			}
		}
		run.Note = strings.TrimSpace(run.Note + " " + strings.Join(web.RemovalNotes(out.Record), " "))
		if hostdeploy.HeldByRemoval(out.Record) {
			run.Note = web.HeldByRemovalNote + " The host said: " + hostdeploy.ResultOf(out.Record).GetDetail()
		}
		// A declined deploy names nothing; what the host said as it planned does.
		if run.Reason == string(hostdeploy.ReasonDataUnknown) {
			run.Note = h.s.web.DataUnknownNote(out.Record.Stack)
		}
		// Otherwise a decline says what the host did: its reason and its words.
		if out.Record.Outcome == hostdeploy.OutcomeDeclined && run.Note == "" && len(run.Checks) == 0 && out.Record.Reason != "" {
			run.Note = "Nothing was changed. The host said: " + string(out.Record.Reason)
			if detail := strings.Join(strings.Fields(hostdeploy.ResultOf(out.Record).GetDetail()), " "); detail != "" {
				run.Note += ": " + detail
			}
		}
	}
	return run
}

// RunUp is Run for up with rollback, the deletion of expired snapshots or both.
func (h hostStacks) RunUp(r *http.Request, stack, actor string, rollback, removeSnapshots bool) api.HostRun {
	return h.run(r, stack, actor, func(ctx context.Context, name string) (hostdeploy.AutomateResult, error) {
		return h.s.web.AutomateHostUp(ctx, stack, name, rollback, removeSnapshots)
	})
}

// RunRestore is Run for the restore of one snapshot.
func (h hostStacks) RunRestore(r *http.Request, stack, actor, service, snapshot, confirm string, unrecorded, pause bool) api.HostRun {
	return h.run(r, stack, actor, func(ctx context.Context, name string) (hostdeploy.AutomateResult, error) {
		return h.s.web.AutomateHostRestore(ctx, stack, name, service, snapshot, confirm, unrecorded, pause)
	})
}

// Snapshots lists what the stack's host has saved.
func (h hostStacks) Snapshots(r *http.Request, stack string) ([]api.HostSnapshot, string) {
	if h.s.web == nil || !h.s.web.HostDeployReady() {
		return nil, "host_not_deployable"
	}
	items, images, err := h.s.web.HostSavedData(r.Context(), stack)
	if err != nil {
		return nil, apiRefusalReason(h.s.web, err)
	}
	out := []api.HostSnapshot{}
	for _, x := range items {
		s := api.HostSnapshot{ID: x.GetId(), Service: x.GetService(), State: x.GetState(), Kind: x.GetKind(), ImageID: x.GetImageId(), RemoveRequestID: x.GetRemoveRequestId()}
		if images != nil && x.GetImageId() != "" {
			gone := images.Gone(x.GetImageId())
			s.ImageMissing = &gone
		}
		if x.GetCreated() != nil {
			at := x.GetCreated().AsTime()
			s.Created = &at
		}
		out = append(out, s)
	}
	return out, ""
}

// RunRecover is Run for a recover.
func (h hostStacks) RunRecover(r *http.Request, stack, actor string, choice hostdeploy.RecoverChoice) api.HostRun {
	return h.run(r, stack, actor, func(ctx context.Context, name string) (hostdeploy.AutomateResult, error) {
		return h.s.web.AutomateHostRecover(ctx, stack, name, choice)
	})
}

func (h hostStacks) UpdatePull(r *http.Request, stack, actor string, logins []engine.RegistryPullCredentials, rollback, removeSnapshots bool) (api.HostUpdate, string, string) {
	var none api.HostUpdate
	if h.s.web == nil || !h.s.web.HostDeployReady() {
		return none, "host_not_deployable", ""
	}
	review, err := h.s.web.UpdatePull(r.Context(), stack, apiActor(actor), logins, rollback, removeSnapshots)
	if err != nil {
		return none, apiRefusalReason(h.s.web, err), apiRefusalWords(h.s.web, stack, err)
	}
	rec := review.Record
	plan, err := hostdeploy.PlanOf(rec)
	if err != nil {
		return none, "plan_refused", ""
	}
	out := api.HostUpdate{RequestID: rec.RequestID, Pulled: rec.PulledFirst(), NotPulled: review.Pulls.NotPulled, Platform: review.Pulls.Platform, Plan: planShown(r.Context(), rec.Plan, plan)}
	if out.Pulled {
		out.Images = review.Pulls.Refs()
		out.UpToDate = nothingToDo(plan) && !review.Unsettled
		if out.UpToDate {
			h.s.web.DiscardUpdate(stack, rec.RequestID)
			out.RequestID = ""
		}
	}
	return out, "", ""
}

// nothingToDo reports whether a plan runs no hook, changes nothing and deletes no
// expired snapshot.
func nothingToDo(plan *agentapi.DeployPlan) bool {
	return len(plan.GetHooks()) == 0 && !slices.ContainsFunc(plan.GetChanges(), func(c *agentapi.PlannedChange) bool {
		return c.GetVerb() != "none" && c.GetVerb() != "keep"
	}) && !slices.ContainsFunc(plan.GetRemovals(), func(r *agentapi.PlannedRemoval) bool { return len(r.GetSnapshots()) > 0 })
}

func (h hostStacks) UpdateApply(r *http.Request, stack, actor, request string) api.HostRun {
	return h.run(r, stack, actor, func(ctx context.Context, name string) (hostdeploy.AutomateResult, error) {
		return h.s.web.ApplyUpdate(ctx, stack, name, request)
	})
}

// Remove takes down a stack on this machine before it is deleted, with the name
// the person typed, which lets the down run by labels.
func (h hostStacks) Remove(r *http.Request, stack, actor, confirm string) api.HostRun {
	var run api.HostRun
	if h.s.web == nil || !h.s.web.HostDeployReady() {
		run.Refused = "host_not_deployable"
		return run
	}
	out, err := h.s.web.RemoveForDelete(r.Context(), stack, apiActor(actor), confirm)
	if err != nil && !out.Sent {
		run.Refused, run.Words = apiRefusalReason(h.s.web, err), apiRefusalWords(h.s.web, stack, err)
		return run
	}
	if out.Record != nil {
		run.RequestID = out.Record.RequestID
		run.ByLabels = out.Record.Fallback != ""
	}
	run.Outcome, run.Reason = outcomeTold(out)
	return run
}

func (h hostStacks) Moving(stack string) error {
	return h.s.hostDeploys().NotMoving(context.Background(), stack)
}

// Hold keeps any request for the stack from starting until it is released.
func (h hostStacks) Hold(ctx context.Context, stack string) (func(), error) {
	if h.s.web == nil {
		return func() {}, ctx.Err()
	}
	return h.s.web.HoldHostStack(ctx, stack)
}

// Unresolved reports whether the stack has a request on its host that nothing
// has resolved yet, from the same records the review page reads.
func (h hostStacks) Unresolved(stack string) (bool, error) {
	if h.s.web == nil {
		return false, nil
	}
	return h.s.web.HostUnresolved(stack)
}

func (h hostStacks) Plan(r *http.Request, stack, actor string) (json.RawMessage, string, string) {
	if h.s.web == nil || !h.s.web.HostDeployReady() {
		return nil, "host_not_deployable", ""
	}
	out, err := h.s.web.AutomateHostDeploy(r.Context(), stack, apiActor(actor), "up", "", false, nil)
	if err != nil {
		return nil, apiRefusalReason(h.s.web, err), apiRefusalWords(h.s.web, stack, err)
	}
	if out.Record == nil || len(out.Record.Plan) == 0 {
		return nil, "plan_refused", ""
	}
	plan, err := hostdeploy.PlanOf(out.Record)
	if err != nil {
		return nil, "plan_refused", ""
	}
	return planShown(r.Context(), out.Record.Plan, plan), "", ""
}

// planShown is a plan's own JSON, sent, as ctx's request may see it.
func planShown(ctx context.Context, sent json.RawMessage, plan *agentapi.DeployPlan) json.RawMessage {
	if _, bound := auth.Bounds(ctx); !bound {
		return sent
	}
	for _, c := range plan.GetChecks().GetItems() {
		checkShown(ctx, c)
	}
	out, err := protojson.Marshal(plan)
	if err != nil {
		return nil
	}
	return out
}

// checkShown takes out of c what may name a container of another stack, which a
// token for chosen stacks is not told.
func checkShown(ctx context.Context, c *agentapi.PlanCheck) {
	if _, bound := auth.Bounds(ctx); bound && c.GetStatus() != string(host.CheckPass) && (c.GetId() == host.CheckPort || c.GetId() == host.CheckData) {
		c.Detail, c.Remedy = "The stack's page says what is in the way.", ""
	}
}

// RunAcceptData is Run for accepting data a restore left unknown.
func (h hostStacks) RunAcceptData(r *http.Request, stack, actor string, services []string, confirm string, mayBeWriting, fresh bool) api.HostRun {
	return h.run(r, stack, actor, func(ctx context.Context, name string) (hostdeploy.AutomateResult, error) {
		return h.s.web.AutomateHostAccept(ctx, stack, name, services, confirm, mayBeWriting, fresh)
	})
}

// dataUnknownWords names what a data_unknown refusal is over.
func dataUnknownWords(items []*agentapi.UnknownData) string {
	var out []string
	for _, u := range items {
		words := u.GetService()
		if u.GetRequestId() != "" {
			words += " restore request " + u.GetRequestId()
		}
		if u.GetSnapshotId() != "" {
			words += " snapshot " + u.GetSnapshotId()
		}
		out = append(out, words)
	}
	if len(out) == 0 {
		return ""
	}
	return ": " + strings.Join(out, "; ")
}
