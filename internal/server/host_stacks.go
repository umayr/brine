package server

import (
	"encoding/json"
	"net/http"

	"github.com/umayr/brine/internal/api"
)

// hostStacks lets the API run a host stack's up, stop and down. It is the
// reviewed path without the review: plan, then apply that plan, saved before it
// is sent and never resent, waiting for Dill's answer. Whatever a person would
// have to confirm in the review (taking over a stack Brine did not deploy, or
// running a stop by labels without the project) is refused instead, since no
// one is there to read it.
type hostStacks struct{ s *Server }

var _ api.HostStacks = hostStacks{}

func (h hostStacks) Run(r *http.Request, stack, actor, action, confirm string) api.HostRun {
	var run api.HostRun
	if h.s.web == nil || !h.s.web.HostDeployReady() {
		run.Refused = "host_not_deployable"
		return run
	}
	name := actor
	if name == "" {
		name = "api"
	}
	out, err := h.s.web.AutomateHostDeploy(r.Context(), stack, "api: "+name, action, confirm, true, nil)
	if err != nil && !out.Sent {
		run.Refused = hostRefusalReason(h.s.web, err)
		return run
	}
	if out.Record != nil {
		run.RequestID = out.Record.RequestID
	}
	_, run.Outcome, _, run.Reason = hostOutcome(out)
	if run.Outcome == "unavailable" { // declined by the host: nothing ran
		run.Outcome = "failure"
	}
	return run
}

// Remove takes down a stack on this machine before it is deleted, with the name
// the person typed, which lets the down run by labels.
func (h hostStacks) Remove(r *http.Request, stack, actor, confirm string) api.HostRun {
	var run api.HostRun
	if h.s.web == nil || !h.s.web.HostDeployReady() {
		run.Refused = "host_not_deployable"
		return run
	}
	name := actor
	if name == "" {
		name = "api"
	}
	out, err := h.s.web.RemoveForDelete(r.Context(), stack, "api: "+name, confirm)
	if err != nil && !out.Sent {
		run.Refused = hostRefusalReason(h.s.web, err)
		return run
	}
	if out.Record != nil {
		run.RequestID = out.Record.RequestID
		run.ByLabels = out.Record.Fallback != ""
	}
	_, run.Outcome, _, run.Reason = hostOutcome(out)
	if run.Outcome == "unavailable" { // declined by the host: nothing ran
		run.Outcome = "failure"
	}
	return run
}

func (h hostStacks) Plan(r *http.Request, stack, actor string) (json.RawMessage, string) {
	if h.s.web == nil || !h.s.web.HostDeployReady() {
		return nil, "host_not_deployable"
	}
	name := actor
	if name == "" {
		name = "api"
	}
	out, err := h.s.web.AutomateHostDeploy(r.Context(), stack, "api: "+name, "up", "", false, nil)
	if err != nil {
		return nil, hostRefusalReason(h.s.web, err)
	}
	if out.Record == nil || len(out.Record.Plan) == 0 {
		return nil, "plan_refused"
	}
	return json.RawMessage(out.Record.Plan), ""
}
