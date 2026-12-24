package agents

import (
	"context"
	"errors"
	"slices"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hostdeploy"
)

// What an agent is told of a check and a plan is picked here, field by field.
// Whatever Dill or a host adds later is not passed on until it is named here,
// and what they say in free text of anything but the recipe itself is left to
// the page where a person reviews the draft: it can name other stacks'
// containers and paths of the host.

// Place is where a recipe is wrong.
type Place struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Column  int    `json:"column,omitempty"`
	Message string `json:"message"`
}

// Asks is one thing a recipe asks of the host.
type Asks struct {
	Kind     string `json:"kind"`
	Workload string `json:"of,omitempty"`
	Value    string `json:"value,omitempty"`
}

// CheckAnswer is what an agent is told of a check.
type CheckAnswer struct {
	Valid  bool    `json:"valid"`
	Reason string  `json:"reason,omitempty"`
	Detail string  `json:"detail,omitempty"`
	Places []Place `json:"places,omitempty"`
	// NotGiven are variables the draft reads that the saved source does not.
	NotGiven []string `json:"variables_not_given,omitempty"`
	NotSet   []string `json:"variables_not_set,omitempty"`
	Asks     []Asks   `json:"asks_for,omitempty"`
	Note     string   `json:"note,omitempty"`
}

func checkAnswer(c checked) *CheckAnswer {
	hide := func(s string) string { return hideValues(s, c.given) }
	out := &CheckAnswer{Valid: c.Valid, Reason: string(c.Reason), Detail: hide(c.Detail), NotGiven: c.notGiven, NotSet: c.notSet}
	for _, d := range c.Diagnostics {
		out.Places = append(out.Places, Place{File: d.File, Line: d.Line, Column: d.Column, Message: hide(d.Message)})
	}
	for _, n := range c.Needs {
		out.Asks = append(out.Asks, Asks{string(n.Kind), n.Workload, hide(n.Value)})
	}
	switch {
	case c.NeedsNetwork:
		out.Note = "The recipe needs something from the network, which a draft never gets: a package this Brine has not downloaded, or an https: read. Import what the stack's files already import, or ask a person."
	case len(c.notGiven) > 0:
		out.Note = "A draft is given only the variables the stack's saved files already read by a plain name. A person can still accept it and set the others."
	}
	return out
}

// Check evaluates a draft without saving it.
func (s *Service) Check(ctx context.Context, p auth.Proposer, in Input) (*CheckAnswer, error) {
	release, err := s.limits.heavy(p.TokenID)
	if err != nil {
		return nil, err
	}
	defer release()
	got, err := s.propose(ctx, p, in)
	if err != nil {
		return nil, err
	}
	c, err := s.check(ctx, got)
	if err != nil {
		return nil, err
	}
	return checkAnswer(c), nil
}

// PlanField is one difference of a container.
type PlanField struct {
	Name   string `json:"name"`
	Before string `json:"before,omitempty"`
	After  string `json:"after,omitempty"`
	Hidden bool   `json:"hidden,omitempty"`
}

// PlanChange is what a deploy would do to one thing.
type PlanChange struct {
	Kind    string      `json:"kind"`
	Name    string      `json:"name"`
	Service string      `json:"service,omitempty"`
	Verb    string      `json:"verb"`
	Fields  []PlanField `json:"fields,omitempty"`
}

// PlanHook is a job a deploy would run around it.
type PlanHook struct {
	Phase string `json:"phase"`
	Job   string `json:"job"`
}

// PlanCheck is how one of Dill's checks came out, without why.
type PlanCheck struct {
	ID     string `json:"check"`
	Of     string `json:"of,omitempty"`
	Status string `json:"status"`
}

// PlanAnswer is what an agent is told of a plan.
type PlanAnswer struct {
	Draft string `json:"draft"`
	// Review is where a person reviews, accepts or discards the draft.
	Review  string       `json:"review"`
	Check   *CheckAnswer `json:"check"`
	Planned bool         `json:"planned"`
	// Refused is why there is no plan.
	Refused string       `json:"refused,omitempty"`
	Detail  string       `json:"detail,omitempty"`
	Changes []PlanChange `json:"changes,omitempty"`
	Hooks   []PlanHook   `json:"jobs,omitempty"`
	Checks  []PlanCheck  `json:"checks,omitempty"`
	// Unchecked are secrets whose files are not on the host yet.
	Unchecked []string `json:"secrets_not_checked,omitempty"`
	Note      string   `json:"note"`
}

// ReviewPath is the page of a draft.
func ReviewPath(id string) string { return "/drafts/" + id }

// Plan checks and plans a saved draft. A recipe that is wrong, or that the host
// refuses, is an answer.
func (s *Service) Plan(ctx context.Context, p auth.Proposer, id, brine string) (*PlanAnswer, error) {
	release, err := s.limits.heavy(p.TokenID)
	if err != nil {
		return nil, err
	}
	defer release()
	d, err := s.draft(ctx, p, id)
	if err != nil {
		return nil, err
	}
	got, err := s.open(ctx, d)
	if err != nil {
		return nil, err
	}
	c, err := s.check(ctx, got)
	if err != nil {
		return nil, err
	}
	out := &PlanAnswer{Draft: d.ID, Review: brine + ReviewPath(d.ID), Check: checkAnswer(c), Note: "Nothing was changed. A person reviews this draft at the review address, accepts it and deploys it."}
	if !c.Valid {
		out.Refused = "the recipe is not valid"
		return out, nil
	}
	plan, err := s.plan(ctx, got, c.given)
	if err != nil {
		out.Refused, out.Detail = refusal(err, c.given)
		return out, nil
	}
	fillPlan(out, plan, c.given)
	return out, nil
}

// refusal says why a host planned nothing, in words an agent may read.
func refusal(err error, given map[string]string) (why, detail string) {
	var refused *hostdeploy.Refused
	var problem *Problem
	switch {
	case errors.As(err, &problem):
		return problem.Why, ""
	case errors.Is(err, hostdeploy.ErrDraftsUnsupported), errors.Is(err, hostdeploy.ErrStackOnHost), errors.Is(err, hostdeploy.ErrHostBusy):
		return err.Error(), ""
	case errors.As(err, &refused):
		switch reason := refused.Refusal.GetReason(); host.Reason(reason) {
		case host.ReasonEvaluationFailed, host.ReasonInvalidConfig:
			return "the host refused the recipe", hideValues(refused.Refusal.GetDetail(), given)
		case "":
			return "the host refused the plan; the review page says why", ""
		default:
			return "the host refused the plan (" + reason + "); the review page says why", ""
		}
	}
	return "the host could not plan it right now", ""
}

func fillPlan(out *PlanAnswer, plan *agentapi.DeployPlan, given map[string]string) {
	out.Planned = true
	for _, c := range plan.GetChanges() {
		change := PlanChange{Kind: c.GetResource().GetKind(), Name: hideValues(c.GetResource().GetName(), given), Service: c.GetResource().GetService(), Verb: c.GetVerb()}
		for _, f := range c.GetFields() {
			if f.GetRedacted() {
				change.Fields = append(change.Fields, PlanField{Name: f.GetName(), Hidden: true})
				continue
			}
			change.Fields = append(change.Fields, PlanField{Name: f.GetName(), Before: hideValues(f.GetBefore(), given), After: hideValues(f.GetAfter(), given)})
		}
		out.Changes = append(out.Changes, change)
	}
	for _, h := range plan.GetHooks() {
		out.Hooks = append(out.Hooks, PlanHook{h.GetPhase(), h.GetJob()})
	}
	for _, c := range plan.GetChecks().GetItems() {
		check := PlanCheck{ID: c.GetId(), Status: c.GetStatus(), Of: c.GetResource().GetService()}
		if !slices.Contains(out.Checks, check) {
			out.Checks = append(out.Checks, check)
		}
	}
	out.Unchecked = plan.GetUncheckedSecrets()
}
