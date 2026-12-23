package hostdeploy

import (
	"errors"
	"slices"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
)

// Rollback and recovery are Dill's. An up with rollback keeps the containers it
// replaces until every service is ready and puts them back if one fails; a
// recover settles one that was killed before it could. Both restore containers,
// never data.

// ActionRecover keeps the previous or the current containers of an update that
// was interrupted. It needs no project.
const ActionRecover = "recover"

// The choices of a recover. There is no default: nothing can tell which
// containers are good.
const (
	RecoverPrevious = "previous"
	RecoverCurrent  = "current"
)

// Dill's reasons that the pages act on.
const (
	ReasonUpdateInterrupted = "update_interrupted"
	ReasonUnsupported       = "unsupported"
)

var protoChoices = map[string]agentapi.RecoverChoice{
	RecoverPrevious: agentapi.RecoverChoice_RECOVER_CHOICE_PREVIOUS,
	RecoverCurrent:  agentapi.RecoverChoice_RECOVER_CHOICE_CURRENT,
}

var (
	// ErrRollbackUnsupported refuses a rollback for an agent that does not
	// report it. Such an agent ignores the field and would update without it.
	ErrRollbackUnsupported = errors.New("this host's agent does not support rollback; update the agent, or review without rollback")
	// ErrRollbackRefused marks Dill's refusal to roll back this recipe, for a
	// deploy no one is there to review without.
	ErrRollbackRefused = errors.New("the host cannot roll back this deploy")
	ErrRollbackAction  = errors.New("only a deploy or an update can roll back")
	ErrRecoverChoice   = errors.New("recovery needs a choice of the previous or the current containers, which no other action takes")
	// ErrNothingToRecover is a recover whose plan is empty, asked for with no one
	// to read the review.
	ErrNothingToRecover = errors.New("no interrupted update left anything to settle")
)

// recovers reports whether the agent knows recover, and with it rollback: both
// came in the same release of Dill and of the protocol, and an older agent
// ignores the fields it does not know.
func recovers(info *agentapi.DeployInfo) bool { return offers(info, ActionRecover) }

func (r *Record) request() *agentapi.DeployRequest {
	var req agentapi.DeployRequest
	if len(r.Request) == 0 || protojson.Unmarshal(r.Request, &req) != nil {
		return nil
	}
	return &req
}

// Rollback reports whether the request was reviewed with rollback.
func (r *Record) Rollback() bool { return r.request().GetRollback() }

// Recover is the choice a recover request made, or "".
func (r *Record) Recover() string {
	choice := r.request().GetRecover()
	for name, c := range protoChoices {
		if c == choice {
			return name
		}
	}
	return ""
}

// What a request with rollback left when it did not succeed.
const (
	// RolledBack: the update failed or was cancelled, and Dill reports the
	// previous containers back.
	RolledBack = "restored"
	// RollbackUncertain: the outcome is unknown, so the previous containers may
	// not all be back.
	RollbackUncertain = "unknown"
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
		return c.GetResource().GetKind() == "container" && (c.GetVerb() == "recreate" || c.GetVerb() == "remove")
	}) || slices.ContainsFunc(ResultOf(r).GetResources(), func(x *agentapi.ResourceResult) bool { return x.GetState() == "restored" })
}

// RollbackState is RolledBack or RollbackUncertain for a request with rollback
// that ended so, and "" for every other, including one that failed before it
// replaced anything.
func (r *Record) RollbackState() string {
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
		switch item.GetState() {
		case "restored":
			restored = true
		case "unknown":
			return RollbackUncertain
		}
	}
	if restored {
		return RolledBack
	}
	return ""
}
