package server

import (
	"net/http"
	"slices"

	"github.com/umayr/brine/internal/api"
	"github.com/umayr/brine/internal/hostdeploy"
)

// listedRequests is how many requests of a stack the API lists.
const listedRequests = 20

func (h hostStacks) PlanUp(r *http.Request, stack, actor string) (api.HostPlan, string, string) {
	var none api.HostPlan
	if h.s.web == nil || !h.s.web.HostDeployReady() {
		return none, "host_not_deployable", ""
	}
	review, err := h.s.web.PlanRunStep(r.Context(), stack, apiActor(actor), hostdeploy.ActionUp)
	if err != nil {
		return none, apiRefusalReason(h.s.web, err), apiRefusalWords(h.s.web, stack, err)
	}
	rec := review.Record
	plan, err := hostdeploy.PlanOf(rec)
	if err != nil {
		return none, "plan_refused", ""
	}
	out := api.HostPlan{RequestID: rec.RequestID, Rollback: rec.Rollback(), Plan: planShown(r.Context(), rec.Plan, plan)}
	if nothingToDo(plan) && !review.Unsettled {
		h.s.web.DiscardUpdate(stack, rec.RequestID)
		out.RequestID, out.UpToDate = "", true
	}
	return out, "", ""
}

func (h hostStacks) SendPlan(r *http.Request, stack, actor, request string) (*api.HostRequest, string, string) {
	if h.s.web == nil || !h.s.web.HostDeployReady() {
		return nil, "host_not_deployable", ""
	}
	out, err := h.s.web.SendPlanned(r.Context(), stack, apiActor(actor), request)
	if err != nil && !out.Sent {
		return nil, apiRefusalReason(h.s.web, err), apiRefusalWords(h.s.web, stack, err)
	}
	sent := h.requestShown(out.Record)
	return &sent, "", ""
}

// Request asks the host once about a request that Brine is not following and
// that has no outcome yet.
func (h hostStacks) Request(r *http.Request, stack, id string) (*api.HostRequest, error) {
	records, err := h.sentRequests(r, stack)
	if err != nil {
		return nil, err
	}
	at := slices.IndexFunc(records, func(rec *hostdeploy.Record) bool { return rec.RequestID == id })
	if at < 0 {
		return nil, nil
	}
	rec := records[at]
	out := h.requestShown(rec)
	if out.State == api.RequestEnded && h.s.web != nil {
		told := h.told(r.Context(), hostdeploy.AutomateResult{Record: rec})
		out.Note, out.Jobs, out.Snapshots, out.Checks, out.Output = told.Note, jobsRun(rec), told.Snapshots, told.Checks, told.Output
	}
	return &out, nil
}

func (h hostStacks) Requests(r *http.Request, stack string) ([]api.HostRequest, error) {
	records, err := h.sentRequests(r, stack)
	out := []api.HostRequest{}
	for _, rec := range records {
		// A plan that was not sent is its maker's, who has its ID.
		if rec.State != hostdeploy.StateReviewed && len(out) < listedRequests {
			out = append(out, h.requestShown(rec))
		}
	}
	return out, err
}

// sentRequests are the requests of the stack as it is now, newest first, and not
// those of an earlier one of its name.
func (h hostStacks) sentRequests(r *http.Request, stack string) ([]*hostdeploy.Record, error) {
	st, err := h.s.store.Get(stack)
	if err != nil {
		return nil, err
	}
	deploys := h.s.hostDeploys()
	deploys.SettleOpen(r.Context(), stack, st.CreatedAt)
	return deploys.Store.ListSince(stack, st.CreatedAt)
}

func (h hostStacks) requestShown(rec *hostdeploy.Record) api.HostRequest {
	out := api.HostRequest{ID: rec.RequestID, Action: string(rec.ActionName()), Actor: rec.Actor, PlannedAt: rec.CreatedAt, SentAt: rec.SentAt}
	switch {
	case rec.State == hostdeploy.StateReviewed:
		out.State = api.RequestPlanned
	case rec.Final() || rec.Fenced || rec.HostGone:
		out.State = api.RequestEnded
		out.Outcome, out.Reason = outcomeTold(hostdeploy.AutomateResult{Record: rec})
	case rec.Outcome == hostdeploy.OutcomeRunning || h.s.hostDeploys().Follow(rec.Stack, rec.RequestID) != nil:
		out.State = api.RequestRunning
	default:
		out.State = api.RequestUnconfirmed
	}
	return out
}
