package hostdeploy

import (
	"maps"
	"slices"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
)

// HookWhen is how the jobs around a stop and a start are said to run, or "" for
// a hook of another phase.
func HookWhen(phase string) string {
	switch phase {
	case "beforeStop":
		return "before the stop"
	case "afterStart":
		return "after the start"
	}
	return ""
}

// changingSteps are the steps that act on a container or its data.
var changingSteps = []host.StepKind{host.StepSaving, host.StepRestoring, host.StepReplacing, host.StepStarting,
	host.StepRestarting, host.StepStopping, host.StepRemoving, host.StepReturning}

// FailedBeforeStop are the services whose beforeStop job ended r before
// anything was stopped, saved or replaced, or nil. The request can go ahead over
// them as over a "not now".
func (r *Record) FailedBeforeStop() []NotNow {
	if r == nil || r.Outcome != OutcomeFailed || r.Reason != host.ReasonJobFailed {
		return nil
	}
	var job string
	for _, s := range ResultOf(r).GetSteps() {
		kind := host.StepKind(s.GetKind())
		switch {
		case slices.Contains(changingSteps, kind):
			return nil
		case s.GetState() == string(host.StepFailed) && (kind == host.StepExec || kind == host.StepJob):
			job = s.GetResource().GetName() // one passed over comes before
		}
	}
	plan, err := PlanOf(r)
	if job == "" || err != nil {
		return nil
	}
	var out []NotNow
	for _, service := range beforeStopOf(plan, job) {
		out = append(out, NotNow{Service: service, Job: job, Failed: true})
	}
	// Those passed over already are again, or the same request would end at them.
	for _, n := range r.Anyway {
		if out != nil && n.Failed && !slices.ContainsFunc(out, func(o NotNow) bool { return o.Service == n.Service }) {
			out = append(out, n)
		}
	}
	return out
}

// hookFailed are the services that r, or what it went on from, found a
// beforeStop job of failing.
func (r *Record) hookFailed() []NotNow {
	if no := r.NotNowDeclined(); no != nil {
		return slices.DeleteFunc(no.Asked, func(n NotNow) bool { return !n.Failed })
	}
	return r.FailedBeforeStop()
}

// lastSent is the newest request on host that arrived and acts on containers, or
// nil: records are newest first.
func lastSent(records []*Record, on string) (last *Record) {
	for _, r := range records {
		if r.Host == on && r.State != StateReviewed && !r.Fenced && !IsJob(r.ActionName()) && (last == nil || r.Sent().After(last.Sent())) {
			last = r
		}
	}
	return last
}

// sameRequest reports whether r asks for what o did.
func (r *Record) sameRequest(o *Record) bool {
	a, b := r.request(), o.request()
	return r.ActionName() == o.ActionName() && r.GoBack == o.GoBack && slices.Equal(a.GetServices(), b.GetServices()) && maps.Equal(a.GetRestore(), b.GetRestore())
}

// beforeStopOf are the services whose beforeStop jobs the plan runs: those of
// job, or of every job where it is "".
func beforeStopOf(plan *agentapi.DeployPlan, job string) []string {
	var out []string
	for _, h := range plan.GetHooks() {
		if h.GetPhase() == "beforeStop" && (job == "" || h.GetJob() == job) {
			out = append(out, h.GetServices()...)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
