package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/umayr/brine/internal/findings"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/groups"
	"github.com/umayr/brine/internal/imagetags"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/updates"
	"github.com/umayr/brine/internal/webhooks"
)

// The rule of a stack on its page and in the API. Everyone who sees the stack
// sees it; an owner's browser session sets it.

// updateRuleForm is a rule as it is typed and answered.
type updateRuleForm groups.Rule

// ruleTrigger is the schedule of a rule, without the stack it is for.
func ruleTrigger(f updateRuleForm) webhooks.Trigger {
	return webhooks.Trigger{Action: webhooks.ActionAutoUpdate, Enabled: true, Steps: f.Steps, Days: f.Days, Until: f.Until,
		WaitDays: f.WaitDays, Schedule: &webhooks.DailySchedule{At: f.From, Zone: strings.TrimSpace(f.Zone)}}
}

const badRule = "Choose at least one step and one day, two times, an IANA time zone such as Europe/London, and a wait of 0 to 30 days or none."

// readRuleForm is a rule as a form sends it.
func readRuleForm(form url.Values) updateRuleForm {
	f := updateRuleForm{Steps: form["steps"], Days: form["days"], From: form.Get("from"), Until: form.Get("until"), Zone: form.Get("zone")}
	if wait := strings.TrimSpace(form.Get("wait")); wait != "" {
		days, err := strconv.Atoi(wait)
		if err != nil {
			days = -1 // refused as out of range
		}
		f.WaitDays = &days
	}
	return f
}

// ruleOf is the trigger of a stack's rule on the target it has now.
func ruleOf(st *store.Stack, target string, f updateRuleForm) webhooks.Trigger {
	t := ruleTrigger(f)
	name := "Updates of " + st.Name
	t.Name, t.StackID, t.TargetID = name[:min(len(name), 100)], webhooks.StackID(st.ID, st.CreatedAt), target
	return t
}

// ruleRefusal is an update that the rule left to a person.
type ruleRefusal struct {
	Reason  string    `json:"reason"`
	Why     string    `json:"why"`
	Step    string    `json:"step"`
	Service string    `json:"service,omitempty"`
	From    string    `json:"from,omitempty"`
	To      string    `json:"to,omitempty"`
	At      time.Time `json:"at"`
}

// updateRuleView is what is said of a stack's rule.
type updateRuleView struct {
	Ref   string          `json:"-"`
	Stack string          `json:"-"`
	Rule  *updateRuleForm `json:"rule"`
	// Off says why no rule can be set, and Idle why the one set does nothing.
	Off  string `json:"unavailable,omitempty"`
	Idle string `json:"idle,omitempty"`
	// Tags are the steps each service's tag can take, as last deployed.
	Tags []tagSteps `json:"tags"`
	// Group names the group the rule is from, and Choices the groups with a
	// rule where the stack is in more than one.
	Group   string       `json:"from_group,omitempty"`
	Choices []ruleSource `json:"group_choices,omitempty"`
	// GroupsUnread says that the stack's groups cannot be read.
	GroupsUnread bool `json:"groups_unreadable,omitempty"`
	// Waiting are the versions it has not taken as they are too new, and
	// DefaultWait the days of a rule with none of its own.
	Waiting     []deploys.WaitingUpdate `json:"waiting"`
	DefaultWait int                     `json:"default_wait_days"`
	Wait        int                     `json:"-"` // the days this rule waits
	// Refusals are the updates it left to a person, newest first.
	Refusals []ruleRefusal `json:"refusals"`

	// Last is what came of the newest update it started, when that is not simply
	// a success.
	Last    *webhooks.IncomingRequest `json:"-"`
	LastWhy string                    `json:"-"`

	// Unread is set when Off says that the rule cannot be read, and OOB renders
	// the fact to replace the page's.
	Unread bool           `json:"-"`
	OOB    bool           `json:"-"`
	Error  string         `json:"-"`
	Saved  bool           `json:"-"`
	Form   updateRuleForm `json:"-"`
	may
}

// Line is the rule in a few words, and Level how they stand out.
func (v updateRuleView) Line() string {
	switch {
	case v.Unread:
		return "Unknown"
	case v.Rule == nil:
		return "By hand"
	case v.Idle != "":
		return capitalize(stepWords(v.Rule.Steps)) + ", does nothing now"
	case v.LastWhy != "":
		return capitalize(stepWords(v.Rule.Steps)) + ", needs a look"
	}
	return capitalize(stepWords(v.Rule.Steps))
}

func (v updateRuleView) Level() string {
	switch {
	case v.Unread:
		return levelUnknown
	case v.Rule != nil && (v.Idle != "" || v.LastWhy != ""):
		return levelWrong
	}
	return levelOff
}

// tagSteps is which steps a rule can make from the tag a service runs.
type tagSteps struct {
	Service string   `json:"service"`
	Tag     string   `json:"tag"`
	Steps   []string `json:"steps"`
}

func (s tagSteps) Text() string {
	has := func(step string) bool { return slices.Contains(s.Steps, step) }
	text := stepWords(s.Steps)
	switch {
	case len(s.Steps) == 1 && imagetags.Parse(s.Tag) == nil:
		text += " only; its next version is a major one"
	case len(s.Steps) == 1:
		text += " only; it is not a version"
	case !has(webhooks.StepPatch):
		text += "; it has no patch step"
	}
	if has(webhooks.StepMinor) && imagetags.Early(s.Tag) {
		text += "; below 1.0, a minor step may break the app"
	}
	return text
}

// tagSteps leaves out services whose image a rule never changes.
func (h *updatePages) tagSteps(st *store.Stack) []tagSteps {
	out := []tagSteps{}
	deployed, err := h.Deploys.DeployedImages(st)
	if err != nil {
		return out
	}
	for _, image := range deployed.Images {
		_, tag, ok := updates.Tagged(image.Reference)
		if !ok || image.Never {
			continue
		}
		steps := slices.DeleteFunc(imagetags.Steps(tag), func(s string) bool { return s == imagetags.Major })
		out = append(out, tagSteps{image.Service, tag, append([]string{webhooks.StepSame}, steps...)})
	}
	return out
}

// stepWords are the steps as people read them.
func stepWords(steps []string) string {
	return strings.Replace(strings.Join(steps, ", "), webhooks.StepSame, "same tag", 1)
}

// ruleSource is a group whose rule a stack can have.
type ruleSource struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Chosen bool   `json:"chosen"`
}

// Text is the rule in words.
func (f updateRuleForm) Text() string {
	var days []string
	when := "every day"
	if len(f.Days) < len(webhooks.UpdateDays) {
		for _, d := range f.Days {
			days = append(days, dayName(d))
		}
		when = strings.Join(days, ", ")
	}
	return stepWords(f.Steps) + "; " + when + " " + f.From + " to " + f.Until + " (" + f.Zone + ")"
}

func dayName(day string) string { return strings.ToUpper(day[:1]) + day[1:] }

// ruleChoice is one checkbox of the form.
type ruleChoice struct {
	Name, Value, Label string
	On                 bool
}

func (f updateRuleForm) StepChoices() []ruleChoice {
	var out []ruleChoice
	for i, label := range []string{"Same tag", "Patch", "Minor"} {
		step := webhooks.UpdateSteps[i]
		out = append(out, ruleChoice{"steps", step, label, slices.Contains(f.Steps, step)})
	}
	return out
}

func (f updateRuleForm) DayChoices() []ruleChoice {
	var out []ruleChoice
	for _, day := range webhooks.UpdateDays {
		out = append(out, ruleChoice{"days", day, dayName(day), slices.Contains(f.Days, day)})
	}
	return out
}

// firstRule is what the form of a stack without a rule offers.
func firstRule() updateRuleForm {
	return updateRuleForm{Steps: []string{webhooks.StepSame}, Days: webhooks.UpdateDays, From: "03:00", Until: "05:00"}
}

// updateRuleView reads the stack's rule and what came of it.
func (h *updatePages) updateRuleView(ctx context.Context, st *store.Stack) updateRuleView {
	v := updateRuleView{Stack: st.Name, Ref: h.at(st), may: mayOfContext(ctx), Refusals: []ruleRefusal{}, Waiting: []deploys.WaitingUpdate{}, DefaultWait: h.Deploys.WaitDays(nil),
		Form: firstRule(), Tags: h.tagSteps(st)}
	if h.Webhooks == nil {
		v.Off = "No update rules. " + h.noWebhooks()
		return v
	}
	id := webhooks.StackID(st.ID, st.CreatedAt)
	t, err := h.Webhooks.UpdateRule(ctx, id)
	refusals, readErr := h.ruleRefusals(ctx, st)
	if err != nil || readErr != nil {
		v.Off, v.Unread = "The rule cannot be read, so whether the stack updates by itself is unknown.", true
		return v
	}
	v.Refusals = refusals
	h.groups.ruleSources(&v, id, t)
	never := ruleNever(st)
	if t == nil {
		v.Off = never
		return v
	}
	v.Form = updateRuleForm{Steps: t.Steps, Days: t.Days, From: t.Schedule.At, Until: t.Until, Zone: t.Schedule.Zone, WaitDays: t.WaitDays}
	v.Wait = h.Deploys.WaitDays(t.WaitDays)
	rule := v.Form
	v.Rule = &rule
	if v.Idle = h.ruleIdle(st, *t, never, v.Tags); v.Idle == "" {
		v.Waiting = h.Deploys.Offers(st, *t).Waiting
	}
	last, err := h.Webhooks.LastRequest(ctx, t.ID)
	switch {
	case err != nil:
		v.LastWhy = "What came of its last update cannot be read."
	case last == nil || last.Status == "completed" && last.Outcome == "success":
	case last.Status == "rejected":
		v.Last, v.LastWhy = last, "Left to you: "+ruleReason(last.Reason)
	case last.Status == "waiting":
		v.Last, v.LastWhy = last, webhooks.WaitWords(last.Job, last.Reason)+"."
	case last.Status == "unknown":
		v.Last, v.LastWhy = last, "The outcome of its last update is unknown. Nothing more happens by itself until someone has looked."
	case last.Status == "completed" && last.Reason == "rolled_back":
		v.Last, v.LastWhy = last, "Its last update failed and was rolled back. That version is not tried again by itself."
	case last.Status == "completed":
		v.Last, v.LastWhy = last, "Its last update failed. See History."
	}
	return v
}

// ruleRefusals are the updates the stack's rule left to a person, newest first.
func (h *updatePages) ruleRefusals(ctx context.Context, st *store.Stack) ([]ruleRefusal, error) {
	out := []ruleRefusal{}
	if h.Webhooks == nil {
		return out, nil
	}
	refused, err := h.Webhooks.UpdateRefusals(ctx, webhooks.StackID(st.ID, st.CreatedAt))
	for _, r := range refused {
		out = append(out, ruleRefusal{Reason: r.Reason, Why: ruleReason(r.Reason), Step: r.Change.Step, Service: r.Change.Service, From: r.Change.From, To: r.Change.To, At: r.UpdatedAt})
	}
	return out, err
}

// ruleNever is why a rule can do nothing for such a stack, or "".
func ruleNever(st *store.Stack) string {
	switch {
	case st.Git != nil:
		return ruleReason("from_git")
	case st.Approval != nil && st.Approval.Required:
		return ruleReason("approval_needed")
	}
	return ""
}

func (h *updatePages) ruleIdle(st *store.Stack, t webhooks.Trigger, never string, tags []tagSteps) string {
	if never != "" {
		return never
	}
	if targets, ok := h.Triggers.(backupTargets); !ok || targets.BackupTargetID(st) != t.TargetID {
		return ruleReason("trigger_target_changed")
	}
	view := h.updateViewOf(st)
	switch {
	case view == nil:
		return "The stack has no deploy on its target yet, so nothing is updated."
	case !view.Enabled:
		return "Checks for newer images are off in Settings, so nothing is updated."
	case view.Note != "":
		return "Nothing is updated until the check works. " + view.Note
	case len(tags) > 0 && !slices.ContainsFunc(tags, func(tag tagSteps) bool {
		return slices.ContainsFunc(tag.Steps, func(step string) bool { return slices.Contains(t.Steps, step) })
	}):
		return "No tag of this stack can take the chosen steps, so nothing is updated. Edit shows what each can."
	}
	return ""
}

// saveUpdateRule saves the rule, or says why it was not and with which status.
func (h *updatePages) saveUpdateRule(ctx context.Context, st *store.Stack, f updateRuleForm) (int, string) {
	if why := ruleNever(st); why != "" {
		return http.StatusConflict, why
	}
	targets, ok := h.Triggers.(backupTargets)
	if !ok || h.Deploys.Updates() == nil {
		return http.StatusServiceUnavailable, "This stack's target cannot be updated by a rule."
	}
	id := webhooks.StackID(st.ID, st.CreatedAt)
	old, err := h.Webhooks.UpdateRule(ctx, id)
	if err != nil {
		return http.StatusServiceUnavailable, "The current rule cannot be read."
	}
	t := ruleOf(st, targets.BackupTargetID(st), f)
	if old != nil {
		t.ID, t.Version = old.ID, old.Version
	}
	return h.storeRule(ctx, t)
}

// storeRule saves the rule t, or says why it was not and with which status.
func (h *updatePages) storeRule(ctx context.Context, t webhooks.Trigger) (int, string) {
	check, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if h.Triggers.Validate(check, t) != nil {
		return http.StatusConflict, "This stack cannot be updated on its target now."
	}
	switch _, _, err := h.Webhooks.SaveTrigger(ctx, t); {
	case errors.Is(err, webhooks.ErrInvalid):
		return http.StatusBadRequest, badRule
	case errors.Is(err, webhooks.ErrConflict):
		return http.StatusConflict, "The rule changed meanwhile."
	case err != nil:
		return http.StatusServiceUnavailable, "The rule could not be stored."
	}
	return http.StatusOK, ""
}

func (h *updatePages) removeUpdateRule(ctx context.Context, st *store.Stack) (int, string) {
	t, err := h.Webhooks.UpdateRule(ctx, webhooks.StackID(st.ID, st.CreatedAt))
	if err == nil && t != nil && t.Group != "" {
		return http.StatusConflict, "This rule is from a group. Change it there, or give the stack its own."
	}
	if err == nil && t != nil {
		err = h.Webhooks.DeleteTrigger(ctx, t.ID, t.Version)
	}
	if err != nil {
		return http.StatusServiceUnavailable, "The rule could not be turned off."
	}
	return http.StatusOK, ""
}

// changeUpdateRule makes a change of the rule and answers with write, which
// gets the rule as it now is.
func (h *updatePages) changeUpdateRule(w http.ResponseWriter, r *http.Request, change func(context.Context, *store.Stack) (int, string), write func(code int, problem string, v updateRuleView)) {
	st, r, release, ok := h.ownerChange(w, r)
	if !ok {
		return
	}
	defer release()
	code, problem := http.StatusServiceUnavailable, h.noWebhooks()
	if h.Webhooks != nil {
		made, ok := h.changing(w, r, st.ID)
		if !ok {
			return
		}
		defer made()
		code, problem = change(r.Context(), st)
		h.SyncGroupRules(r.Context())
	}
	if problem != "" {
		problem += " Nothing was changed."
	}
	write(code, problem, h.updateRuleView(r.Context(), st))
}

func (h *updatePages) stackUpdateRule(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxHostForm)
	if r.ParseForm() != nil {
		http.Error(w, "Invalid form data. Nothing was changed.", http.StatusBadRequest)
		return
	}
	f := readRuleForm(r.PostForm)
	h.changeUpdateRule(w, r, func(ctx context.Context, st *store.Stack) (int, string) { return h.saveUpdateRule(ctx, st, f) }, func(_ int, problem string, v updateRuleView) {
		if problem != "" {
			v.Form = f // a refused save keeps what was typed
		}
		h.renderUpdateRule(w, problem, v)
	})
}

func (h *updatePages) stackUpdateRuleOff(w http.ResponseWriter, r *http.Request) {
	h.changeUpdateRule(w, r, h.removeUpdateRule, func(_ int, problem string, v updateRuleView) { h.renderUpdateRule(w, problem, v) })
}

func (h *updatePages) renderUpdateRule(w http.ResponseWriter, problem string, v updateRuleView) {
	if problem != "" {
		audit.Failed(w)
	}
	v.Error, v.Saved, v.OOB = problem, problem == "", true
	h.render(w, "stack-update-rule", v)
}

// updateRuleAPI is GET, PUT and DELETE /api/stacks/{host}/{name}/update-rule. A change
// needs an owner's browser session, as on the page.
func (h *updatePages) updateRuleAPI(w http.ResponseWriter, r *http.Request) {
	reply := func(code int, problem string, v updateRuleView) {
		if problem != "" {
			hooksReply(w, code, map[string]string{"error": problem})
			return
		}
		hooksReply(w, code, v)
	}
	switch r.Method {
	case http.MethodPut:
		var f updateRuleForm
		if hooksDecode(w, r, &f) {
			h.changeUpdateRule(w, r, func(ctx context.Context, st *store.Stack) (int, string) { return h.saveUpdateRule(ctx, st, f) }, reply)
		}
	case http.MethodDelete:
		h.changeUpdateRule(w, r, h.removeUpdateRule, reply)
	default:
		if st, ok := h.backups.backupAccess(w, r, false); ok {
			reply(http.StatusOK, "", h.updateRuleView(r.Context(), st))
		}
	}
}

// What names a refusal's change in History.
func (r ruleRefusal) What() string {
	switch {
	case r.Service != "":
		return "update of " + r.Service + " to " + imageTag(r.To)
	case r.Step == webhooks.StepUnclear:
		return "check for updates"
	}
	return "update of the same tags"
}

// ruleReasons are why a rule left an update to a person, by deploys.RuleStop.
var ruleReasons = map[string]string{
	"approval_needed":           "The stack needs a second person, and a rule is not one.",
	"from_git":                  "The stack is from Git, so the change belongs in the repository.",
	"undeployed_changes":        "The stack holds changes that are not deployed, or its containers were changed outside Brine. Plan it to see them.",
	"last_deploy_failed":        "The last deploy failed. Deploy the stack once.",
	"agent_source_not_planned":  "An agent wrote the stack's source, and nobody has applied a plan of it yet. Press Plan.",
	"source_restored":           "An earlier version of the stack's files was restored, and nobody has applied a plan of it yet. Press Plan.",
	"source_proposed":           "A proposed change to the stack's files was accepted, and nobody has applied a plan of it yet. Press Plan.",
	"repository_moved":          "The stack's repository has another address, branch or folder, and nobody has applied a plan of the stack since. Press Plan.",
	"agent_source_unknown":      "Whether an agent wrote the stack's source cannot be read.",
	"went_back":                 "The stack was taken back to an earlier deploy. Deploy it once for updates to go on.",
	webhooks.ReasonMaintenance:  "The stack is stopped for maintenance, so it was left as it is.",
	webhooks.ReasonStackStopped: "The stack is stopped or has no containers, so it was left as it is. Press Update on the stack's page.",
	"check_cannot_tell":         "The check cannot tell whether an image is newer.",
	"registry_unavailable":      "The registry could not be asked again before the pull.",
	"image_not_plain":           "The stack file does not write this image as one string of this service alone, so change it by hand.",
	"plan_has_more":             "The plan would change more than this service's image and container.",
	"rollback_unsupported":      "The host cannot roll this deploy back, and the stack asks for it.",
	"unresolved_request":        "An earlier request on this stack has no confirmed outcome. Inspect it below.",
	"plan_refused":              "Dill refused the plan. Press Update on the stack's page to see why.",
	"deploy_refused":            "It was refused before anything was sent. Press Update on the stack's page to see why.",
	"admission_denied":          "The stack or its target did not admit it. Save the rule again.",
	"trigger_target_changed":    "The stack's target changed. Save the rule again.",
}

func ruleReason(reason string) string {
	if why, ok := ruleReasons[reason]; ok {
		return why
	}
	return findings.BackupReason(reason)
}
