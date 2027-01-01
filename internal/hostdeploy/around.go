package hostdeploy

import (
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
	return out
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
