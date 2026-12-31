package agents

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/drafts"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/textdiff"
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

// FileChange is how a draft changes one file of the stack's saved source.
type FileChange struct {
	File string `json:"file"`
	New  bool   `json:"new,omitempty"`
	// Diff is the hunks of a unified diff, and Cut says that there is more.
	Diff string `json:"diff,omitempty"`
	Cut  bool   `json:"cut,omitempty"`
	// NotCompared says why there is no diff: read_stack leaves the text out, so
	// whether it differs is not said either.
	NotCompared string `json:"not_compared,omitempty"`
}

// changes compares the files that were sent with the saved ones, each side as
// read_stack gives it.
func changes(p proposal) []FileChange {
	before := map[string]File{}
	for _, f := range shown(p.source) {
		before[f.Name] = f
	}
	out, left := []FileChange{}, maxDiffText
	for _, f := range shown(p.files()) {
		if _, sent := p.Files[f.Name]; !sent {
			continue
		}
		old, was := before[f.Name]
		change := FileChange{File: f.Name, New: !was}
		switch why := cmp.Or(old.Omitted, f.Omitted); {
		case why != "":
			change.NotCompared = why
		case was && old.Text == f.Text:
			continue
		default:
			change.Diff, change.Cut = textdiff.Unified(old.Text, f.Text, min(maxFileDiff, left))
			left -= len(change.Diff)
		}
		out = append(out, change)
	}
	return out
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
	// Changes is what a check of a draft that is not saved answers.
	Changes []FileChange `json:"changed_files,omitempty"`
	Note    string       `json:"note,omitempty"`
}

func checkAnswer(c checked) *CheckAnswer {
	out := &CheckAnswer{Valid: c.Valid, Reason: string(c.Reason), Detail: c.Detail, NotGiven: c.notGiven, NotSet: c.notSet}
	for _, d := range c.Diagnostics {
		out.Places = append(out.Places, Place{File: d.File, Line: d.Line, Column: d.Column, Message: d.Message})
	}
	for _, n := range c.Needs {
		out.Asks = append(out.Asks, Asks{string(n.Kind), n.Workload, n.Value})
	}
	var notes []string
	if len(c.notGiven) > 0 {
		notes = append(notes, "A draft is given only the variables the stack's saved files already read by a plain name. A person can still accept it and set the others.")
	}
	if c.standIns {
		notes = append(notes, "Checked with stand-ins for the variables' values, which this token may not read: as many digits for a number, true for a boolean, <NAME> for anything else. With the real values the answer can differ.")
	}
	out.Note = strings.Join(notes, " ")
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
	leave, err := s.turn.enter(ctx, false)
	if err != nil {
		return nil, err
	}
	defer leave()
	c, err := s.check(ctx, got, p.Values)
	if err != nil {
		return nil, err
	}
	out := checkAnswer(c)
	out.Changes = changes(got)
	return out, nil
}

// PlanField is one difference of a container.
type PlanField struct {
	Name   string `json:"name"`
	Before string `json:"before,omitempty"`
	After  string `json:"after,omitempty"`
	Hidden bool   `json:"hidden,omitempty"`
	// Note says that what Before would be is left out.
	Note string `json:"note,omitempty"`
}

const oldValueNote = "changes; old value not shown"

// showsBefore reports whether an agent may read a field as it is now. What runs
// was deployed with values an agent may not know; its images and ports it can
// see anyway, or are nothing private.
func showsBefore(field string) bool { return field == "image" || strings.HasPrefix(field, "port.") }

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
	leave, err := s.turn.enter(ctx, false)
	if err != nil {
		return nil, err
	}
	c, err := s.check(ctx, got, p.Values)
	leave() // a person may go between
	if err != nil {
		return nil, err
	}
	out := &PlanAnswer{Draft: d.ID, Review: brine + ReviewPath(d.ID), Check: checkAnswer(c), Note: "Nothing was changed. A person reviews this draft at the review address, accepts it and deploys it."}
	if !c.Valid {
		out.Refused = "the recipe is not valid"
		return out, nil
	}
	given := c.given
	if !p.Values {
		if where := readsMore(got.files()); where != "" {
			out.Refused = "the recipe reads variables, or may (" + where + "), and this token may not read variables' values; a person sees the plan on the review page"
			return out, nil
		}
		given = map[string]string{}
	}
	if leave, err = s.turn.enter(ctx, false); err != nil {
		return nil, err
	}
	defer leave()
	if !p.Values {
		// A plan compares the draft with what runs, so it can confirm a guess.
		if err := s.limits.guess(got.Host + "/" + got.Stack); err != nil {
			return nil, err
		}
	}
	plan, err := s.plan(ctx, got, given)
	if err != nil {
		out.Refused, out.Detail = refusal(err)
		return out, nil
	}
	fillPlan(out, plan)
	return out, nil
}

// readsMore says where files may read a variable, or "". A plan of them made
// without any could differ from the one a deploy makes.
func readsMore(files map[string]string) string {
	if names := drafts.Reads(files); len(names) > 0 {
		return strings.Join(shortNames(names), ", ")
	}
	for _, m := range drafts.Marks(files, slices.Collect(maps.Keys(files))) {
		if m.Kind == drafts.MarkReads || m.Kind == drafts.MarkImports || m.Kind == drafts.MarkName {
			return "what may read more in " + m.File + ", line " + strconv.Itoa(m.Line)
		}
	}
	return ""
}

// refusal says why a host planned nothing, in words an agent may read.
func refusal(err error) (why, detail string) {
	var refused *hostdeploy.Refused
	var problem *Problem
	switch {
	case errors.As(err, &problem):
		return problem.Why, ""
	case errors.Is(err, hostdeploy.ErrStackOnHost), errors.Is(err, hostdeploy.ErrHostBusy):
		return err.Error(), ""
	case errors.As(err, &refused):
		switch reason := refused.Refusal.GetReason(); host.Reason(reason) {
		case host.ReasonEvaluationFailed, host.ReasonInvalidConfig:
			return "the host refused the recipe", refused.Refusal.GetDetail()
		case "":
			return "the host refused the plan; the review page says why", ""
		default:
			return "the host refused the plan (" + reason + "); the review page says why", ""
		}
	}
	return "the host could not plan it right now", ""
}

func fillPlan(out *PlanAnswer, plan *agentapi.DeployPlan) {
	out.Planned = true
	for _, c := range plan.GetChanges() {
		change := PlanChange{Kind: c.GetResource().GetKind(), Name: c.GetResource().GetName(), Service: c.GetResource().GetService(), Verb: c.GetVerb()}
		for _, f := range c.GetFields() {
			field := PlanField{Name: f.GetName(), Before: f.GetBefore(), After: f.GetAfter()}
			switch {
			case f.GetRedacted():
				field = PlanField{Name: f.GetName(), Hidden: true}
			case field.Before != "" && !showsBefore(field.Name):
				field.Before, field.Note = "", oldValueNote
			}
			change.Fields = append(change.Fields, field)
		}
		out.Changes = append(out.Changes, change)
	}
	for _, j := range plan.GetJobs() {
		out.Changes = append(out.Changes, PlanChange{Kind: "job", Name: j.GetJob(), Verb: j.Verb()})
	}
	for _, s := range plan.GetSaveSchedules() {
		out.Changes = append(out.Changes, PlanChange{Kind: "save schedule", Name: s.GetService(), Verb: s.Verb()})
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
