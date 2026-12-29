package web

// A group's update rule is one that each of its stacks has unless it has its
// own. Each is kept as that stack's rule, marked with the group, so that it is
// scheduled and told of as any other. SyncGroupRules brings them up to date.

import (
	"context"
	"log"
	"net/http"
	"reflect"
	"slices"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/groups"
	"github.com/umayr/brine/internal/webhooks"
)

// SyncGroupRules writes the rule each stack has from its group, and removes the
// one it no longer has. It is called at every change of a group or a rule, and
// once a minute for what else changes: a stack's target, or whether it can have
// a rule. Nothing is changed while the groups or the rules cannot be read, or
// for a stack that cannot be, and no rule of a group is removed while one of the
// settings file's members of it is not found. It reads Brine's own files and database only.
func (h *Handler) SyncGroupRules(ctx context.Context) {
	if h.Webhooks == nil {
		return
	}
	targets, ok := h.Triggers.(backupTargets)
	if !ok {
		return
	}
	h.groups.rules.Lock()
	defer h.groups.rules.Unlock()
	all, err := h.Groups.List()
	if err != nil {
		return
	}
	triggers, err := h.Webhooks.Triggers(ctx)
	if err != nil {
		return
	}
	own, derived := map[string]bool{}, map[string]webhooks.Trigger{}
	for _, t := range triggers {
		switch {
		case t.Action != webhooks.ActionAutoUpdate:
		case t.Group == "":
			own[t.StackID] = true
		default:
			derived[t.StackID] = t
		}
	}
	members, unsure := map[string]groups.Member{}, map[string]bool{}
	for _, g := range all {
		// A member of the settings file that is not found, or cannot be read,
		// may be any stack that has the group's rule.
		if g.Rule != nil && (len(g.Missing) > 0 || slices.ContainsFunc(g.Stacks, func(m groups.Member) bool { return m.Identity == "" })) {
			unsure[g.ID] = true
		}
		for _, m := range g.Stacks {
			if g.Rule != nil {
				members[m.Identity] = m
			}
		}
	}
	problems, known := map[string]string{}, map[string]string{}
	if last := h.groups.problems.Load(); last != nil {
		known = *last
	}
	for id, t := range derived {
		if _, ok := members[id]; !ok && !unsure[t.Group] {
			h.groups.dropRule(ctx, t)
		}
	}
	for id, m := range members {
		old, has := derived[id]
		from, _ := groups.RuleFor(all, id)
		if own[id] || m.Unreadable {
			continue
		}
		st, err := h.Stacks.Get(m.Stack)
		if err != nil || webhooks.StackID(st.ID, st.CreatedAt) != id {
			continue
		}
		if from == nil || ruleNever(st) != "" {
			if has {
				h.groups.dropRule(ctx, old)
			}
			continue
		}
		t := ruleOf(st, targets.BackupTargetID(st), updateRuleForm(*from.Rule))
		t.Group = from.ID
		if has {
			if old.Group == t.Group && old.TargetID == t.TargetID && old.Until == t.Until && reflect.DeepEqual(old.Schedule, t.Schedule) &&
				reflect.DeepEqual(old.Steps, t.Steps) && reflect.DeepEqual(old.Days, t.Days) && reflect.DeepEqual(old.WaitDays, t.WaitDays) {
				continue
			}
			t.ID, t.Version = old.ID, old.Version
		}
		if _, problem := h.updates.storeRule(ctx, t); problem != "" {
			problems[id] = problem
			if known[id] != problem { // it is tried once a minute
				log.Printf("update rule of %s from its group could not be saved: %s", st.Name, problem)
			}
		}
	}
	h.groups.problems.Store(&problems)
}

// groupRuleProblem is why the stack does not have the rule of its group, or "".
func (h *groupPages) groupRuleProblem(stackID string) string {
	if problems := h.problems.Load(); problems != nil {
		return (*problems)[stackID]
	}
	return ""
}

func (h *groupPages) dropRule(ctx context.Context, t webhooks.Trigger) {
	if err := h.Webhooks.DeleteTrigger(ctx, t.ID, t.Version); err != nil {
		log.Printf("update rule from a group could not be removed: %v", err)
	}
}

// ruleSources says which group the rule t of a stack is from, and which groups
// it can have one from.
func (h *groupPages) ruleSources(v *updateRuleView, stackID string, t *webhooks.Trigger) {
	if t != nil && t.Group == "" {
		return
	}
	all, err := h.Groups.List()
	if err != nil {
		v.GroupsUnread = true
		return
	}
	from, choices := groups.RuleFor(all, stackID)
	if t != nil {
		for _, g := range all {
			if g.ID == t.Group {
				v.Group = g.Name
			}
		}
	}
	if len(choices) > 1 {
		for _, g := range choices {
			v.Choices = append(v.Choices, ruleSource{ID: g.ID, Name: g.Name, Chosen: from != nil && from.ID == g.ID})
		}
	}
}

// stackRuleGroup chooses which of its groups' rules a stack has.
func (h *groupPages) stackRuleGroup(w http.ResponseWriter, r *http.Request) {
	id := ""
	if r.Method == http.MethodPut {
		var in struct {
			Group string `json:"group"`
		}
		if !hooksDecode(w, r, &in) {
			return
		}
		id = in.Group
	} else {
		r.Body = http.MaxBytesReader(w, r.Body, maxHostForm)
		id = r.PostFormValue("group")
	}
	st, r, release, ok := h.ownerChange(w, r)
	if !ok {
		return
	}
	defer release()
	code, problem := http.StatusServiceUnavailable, "Groups are not available."
	code, problem = http.StatusOK, ""
	if err := h.Groups.Choose(webhooks.StackID(st.ID, st.CreatedAt), id); err != nil {
		code, problem = groupStatus(err), sentence(err.Error())+"."
	} else {
		h.SyncGroupRules(r.Context())
	}
	if problem != "" {
		problem += " Nothing was changed."
	}
	v := h.updates.updateRuleView(r.Context(), st)
	switch {
	case chi.RouteContext(r.Context()).RoutePattern() != "/api/stacks/{host}/{name}/update-rule/group":
		h.updates.renderUpdateRule(w, problem, v)
	case problem != "":
		hooksReply(w, code, map[string]string{"error": problem})
	default:
		hooksReply(w, code, v)
	}
}
