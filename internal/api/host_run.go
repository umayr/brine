package api

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/umayr/brine/internal/findings"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/web"
	"github.com/umayr/brine/internal/webhooks"
)

// automated is one request that plans and applies, asked by the one by names.
type automated = func(ctx context.Context, by string) (hostdeploy.AutomateResult, error)

// run makes such a request of the stack and tells what became of it, going on if
// the caller goes away. It is the reviewed path without the review: the plan is
// saved before it is sent and never resent. Whatever a person would have to
// confirm in the review (taking over a stack Brine did not deploy, or running a
// stop by labels without the project) is refused instead, since no one is there
// to read it.
func (h *API) run(r *http.Request, stack store.StackID, send automated) HostRun {
	var run HostRun
	if !h.Deploys.Ready() {
		run.Refused = "host_not_deployable"
		return run
	}
	ctx, cancel := httpx.Detached(r.Context(), h.DeployTimeout)
	defer cancel()
	out, err := send(ctx, apiActor(r))
	if held := hostdeploy.HeldBy(out, err); held != nil {
		run.Refused, run.Words, run.Held = "job_running", held.Error(), held
		return run
	}
	if err != nil && !out.Sent {
		run.Refused, run.Words = h.Deploys.ReasonInFull(err), h.Words(stack, hostdeploy.ShownError(ctx, err))
		return run
	}
	return h.told(ctx, out)
}

// runService is run for start, stop or restart of one service.
func (h *API) runService(r *http.Request, stack store.StackID, action, service string) HostRun {
	return h.run(r, stack, func(ctx context.Context, by string) (hostdeploy.AutomateResult, error) {
		return h.Deploys.RunServices(ctx, stack, by, hostdeploy.Action(action), []string{service})
	})
}

// takeDown takes down a stack on this machine before it is deleted, with the
// name the person typed, which lets the down run by labels.
func (h *API) takeDown(r *http.Request, stack store.StackID, confirm string) HostRun {
	var run HostRun
	if !h.Deploys.Ready() {
		run.Refused = "host_not_deployable"
		return run
	}
	ctx, cancel := httpx.Detached(r.Context(), h.DeployTimeout)
	defer cancel()
	out, err := h.Deploys.TakeDown(ctx, stack, apiActor(r), confirm)
	if held := hostdeploy.HeldBy(out, err); held != nil {
		run.Refused, run.Words, run.Held = "job_running", held.Error(), held
		return run
	}
	if err != nil && !out.Sent {
		run.Refused, run.Words = h.Deploys.ReasonInFull(err), h.Words(stack, hostdeploy.ShownError(ctx, err))
		return run
	}
	if out.Record != nil {
		run.RequestID = out.Record.RequestID
		run.ByLabels = out.Record.Fallback != ""
	}
	run.Outcome, run.Reason = outcomeTold(out)
	return run
}

// refuseFor answers that what was refused over err: nothing was sent.
func (h *API) refuseFor(ctx context.Context, w http.ResponseWriter, what string, stack store.StackID, after string, err error) {
	if held := hostdeploy.HeldBy(hostdeploy.AutomateResult{}, err); held != nil {
		writeHeld(w, what, held)
		return
	}
	refuse(w, what, h.Deploys.ReasonInFull(err), h.Words(stack, hostdeploy.ShownError(ctx, err)), after)
}

// apiActor is who the records say asked for something through the API.
func apiActor(r *http.Request) string { return "api: " + cmp.Or(auth.Identity(r), "api") }

// outcomeTold is success, failure or unknown, and why.
func outcomeTold(out hostdeploy.AutomateResult) (outcome, reason string) {
	_, told, _, reason := deploys.OperationOutcome(out)
	if told == webhooks.OutcomeUnavailable { // declined by the host: nothing ran
		told = webhooks.OutcomeFailure
	}
	return string(told), reason
}

// told is what is known of a request that was sent.
func (h *API) told(ctx context.Context, out hostdeploy.AutomateResult) HostRun {
	var run HostRun
	out.Record = hostdeploy.ShownRecord(ctx, out.Record)
	if out.Record != nil {
		run.RequestID = out.Record.RequestID
		for _, o := range h.Deploys.Requests.Output(ctx, out.Record) {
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
			run.Checks = append(run.Checks, HostCheck{ID: c.GetId(), Status: c.GetStatus(), Kind: c.GetResource().GetKind(), Name: c.GetResource().GetName(), Service: c.GetResource().GetService(), Detail: c.GetDetail(), Remedy: c.GetRemedy()})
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
			run.Note = findings.HeldByRemovalNote + " The host said: " + hostdeploy.ResultOf(out.Record).GetDetail()
		}
		// A declined deploy names nothing; what the host said as it planned does.
		if run.Reason == string(hostdeploy.ReasonDataUnknown) {
			run.Note = h.DataUnknownNote(out.Record.StackID)
		}
		// A deploy that failed on the way says why, as the stack page does.
		if out.Record.Outcome == hostdeploy.OutcomeFailed && run.Note == "" && len(run.Checks) == 0 {
			run.Note = findings.OutcomeReason(out.Record)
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

// jobsRun is what Dill reported for each job of a request, as "name: state".
func jobsRun(rec *hostdeploy.Record) (out []string) {
	for _, res := range hostdeploy.ResultOf(rec).GetResources() {
		if res.GetResource().GetKind() == "job" {
			state := res.GetState()
			// Done there says the job was started, not how it ran.
			if rec.ActionName() == hostdeploy.ActionJobStart && state == string(host.ResourceDone) {
				state = "started"
			}
			out = append(out, res.GetResource().GetName()+": "+state)
		}
	}
	return out
}

// planShown is a plan's own JSON, sent, as ctx's request may see it.
func planShown(ctx context.Context, sent json.RawMessage, plan *agentapi.DeployPlan) json.RawMessage {
	if _, bound := auth.Bounds(ctx); !bound && !auth.Held(ctx) {
		return sent
	}
	plan = hostdeploy.Shown(ctx, plan)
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

// snapshotsShown is what the host saved, saying which images it no longer has.
func snapshotsShown(items []*agentapi.DataSnapshot, images hostdeploy.ImagePresence) []HostSnapshot {
	out := []HostSnapshot{}
	for _, x := range items {
		s := HostSnapshot{ID: x.GetId(), Service: x.GetService(), State: x.GetState(), Kind: x.GetKind(), ImageID: x.GetImageId(), RemoveRequestID: x.GetRemoveRequestId()}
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
	return out
}
