package hostdeploy

import (
	"cmp"
	"slices"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
)

// Rollback and recovery are Dill's. An up with rollback keeps the containers it
// replaces until every service is ready and puts them back if one fails; a
// recover settles one that was killed before it could. Both restore containers,
// never data.

// The choices of a recover. There is no default: nothing can tell which
// containers are good.
const (
	RecoverPrevious = host.RecoverPrevious
	RecoverCurrent  = host.RecoverCurrent
)

var protoChoices = map[RecoverChoice]agentapi.RecoverChoice{
	RecoverPrevious: agentapi.RecoverChoice_RECOVER_CHOICE_PREVIOUS,
	RecoverCurrent:  agentapi.RecoverChoice_RECOVER_CHOICE_CURRENT,
}

var (
	// ErrRollbackRefused marks Dill's refusal to roll back this recipe, for a
	// deploy no one is there to review without.
	ErrRollbackRefused = Named("rollback_unsupported", NewNotSent("the host cannot roll back this deploy"))
	ErrRollbackAction  = NewNotSent("only a deploy or an update can roll back")
	ErrRecoverChoice   = NewNotSent("recovery needs a choice of the previous or the current containers, which no other action takes")
	// ErrNothingToRecover is a recover whose plan is empty, asked for with no one
	// to read the review.
	ErrNothingToRecover = Named("nothing_to_recover", NewNotSent("no interrupted update left anything to settle"))
)

func (r *Record) request() *agentapi.DeployRequest {
	var req agentapi.DeployRequest
	if len(r.Request) == 0 || protojson.Unmarshal(r.Request, &req) != nil {
		return nil
	}
	return &req
}

// Rollback reports whether the request was reviewed with rollback.
func (r *Record) Rollback() bool {
	req := r.request()
	return req.GetRollback() || len(req.GetTakeOver()) > 0 // Dill always rolls a take-over back
}

// TakesOver are the names of the containers Dill did not make that the request
// replaces, or their IDs where the plan does not name them.
func (r *Record) TakesOver() []string {
	ids := r.request().GetTakeOver()
	if len(ids) == 0 {
		return nil
	}
	names := map[string]string{}
	if plan, err := PlanOf(r); err == nil {
		for _, h := range plan.GetHeld() {
			names[h.GetId()] = h.GetName()
		}
	}
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = cmp.Or(names[id], id)
	}
	return out
}

// Recover is the choice a recover request made, or "".
func (r *Record) Recover() RecoverChoice {
	choice := r.request().GetRecover()
	for name, c := range protoChoices {
		if c == choice {
			return name
		}
	}
	return ""
}

// RollbackState is what a request with rollback left when it did not succeed.
type RollbackState string

const (
	// RolledBack: the update failed or was cancelled, and Dill reports the
	// previous containers back.
	RolledBack RollbackState = "restored"
	// RollbackUncertain: the outcome is unknown, so the previous containers may
	// not all be back.
	RollbackUncertain RollbackState = "unknown"
)

// Replaces reports whether the request had containers to put back: its plan
// replaced or removed one, or Dill says it put one back. A plan that cannot be
// read may have.
func (r *Record) Replaces() bool {
	plan, err := PlanOf(r)
	if err != nil {
		return true
	}
	return slices.ContainsFunc(plan.GetChanges(), func(c *agentapi.PlannedChange) bool {
		return c.GetResource().GetKind() == "container" && (c.GetVerb() == "recreate" || c.GetVerb() == "remove" || c.GetVerb() == "take_over")
	}) || slices.ContainsFunc(ResultOf(r).GetResources(), func(x *agentapi.ResourceResult) bool { return x.GetState() == string(host.ResourceRestored) })
}

// RollbackState is RolledBack or RollbackUncertain for a request with rollback
// that ended so, and "" for every other, including one that failed before it
// replaced anything.
func (r *Record) RollbackState() RollbackState {
	if r.State != StateRecorded || !r.Rollback() {
		return ""
	}
	switch r.Outcome {
	case OutcomeUnknown:
		return RollbackUncertain
	case OutcomeFailed, OutcomeCancelled:
	default:
		return ""
	}
	restored := false
	for _, item := range ResultOf(r).GetResources() {
		switch host.ResourceState(item.GetState()) {
		case host.ResourceRestored:
			restored = true
		case host.ResourceUnknown:
			return RollbackUncertain
		}
	}
	if restored {
		return RolledBack
	}
	return ""
}
