package web

// Groups of stacks: Settings → Groups, the API and the runs made from a group.
// Everyone who sees stacks sees their groups; an owner's browser session
// changes them.

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/groups"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/runs"
	"github.com/umayr/brine/internal/settingsfile"
	"github.com/umayr/brine/internal/webhooks"
)

// groupPages are the groups of stacks, and the rules their stacks have from them.
type groupPages struct {
	*Handler
	// rules serialises the writing of those rules.
	rules sync.Mutex
	// problems says, by stack ID, why a group's rule was not saved.
	problems atomic.Pointer[map[string]string]
}

func (h *groupPages) routes(r router) {
	r.Get("/settings/groups", h.groupSettings)
	r.Post("/settings/groups", h.groupCreate)
	r.Post("/settings/groups/{id}", h.groupRename)
	r.Post("/settings/groups/{id}/stacks", h.groupStacks)
	r.Post("/settings/groups/{id}/move", h.groupMove)
	r.Post("/settings/groups/{id}/rule", h.groupRule)
	r.Post("/settings/groups/{id}/delete", h.groupDelete)
	r.Get("/api/groups", h.groupsAPI)
	r.Post("/api/groups", h.groupSaveAPI)
	r.Put("/api/groups/{id}", h.groupSaveAPI)
	r.Delete("/api/groups/{id}", h.groupDeleteAPI)
	r.Post("/web/stacks/{host}/{name}/update-rule/group", h.stackRuleGroup)
	r.Put("/api/stacks/{host}/{name}/update-rule/group", h.stackRuleGroup)
}

func groupStatus(err error) int {
	var invalid groups.Invalid
	switch {
	case errors.As(err, &invalid):
		return http.StatusBadRequest
	case errors.Is(err, groups.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, groups.ErrChanged), errors.Is(err, settingsfile.ErrSet):
		return http.StatusConflict
	}
	return http.StatusServiceUnavailable
}

// groupChange admits a change of the groups, which only an owner's browser
// session makes. The returned function ends the submission.
func (h *groupPages) groupChange(w http.ResponseWriter, r *http.Request) (*http.Request, func(), bool) {
	w.Header().Set("Cache-Control", "no-store")
	switch {
	case !auth.CookieAuthenticated(r) || !auth.IsOwner(r):
		http.Error(w, "Only an owner signed in with a browser session changes groups.", http.StatusForbidden)
	default:
		ctx, release, ok := h.Auth.SubmissionLease(r)
		if ok {
			return r.WithContext(ctx), release, true
		}
		http.Error(w, "Browser session changed; sign in again", http.StatusForbidden)
	}
	return r, nil, false
}

// nameOf is the name in a "host/name".
func nameOf(at string) string { return at[strings.IndexByte(at, '/')+1:] }

// members are the stacks named by "host/name" as a group holds them. One that is in old and
// cannot be read stays as it is.
func (h *groupPages) members(names []string, old []groups.Member) ([]groups.Member, error) {
	lookup := groups.Stacks(h.Stacks, h)
	find := lookup.Finder()
	out := []groups.Member{}
	for _, name := range names[:min(len(names), groups.MaxStacks+1)] {
		id, err := find(name)
		var identity string
		if err == nil && id != "" {
			identity, _, err = lookup.Stack(id)
		}
		i := slices.IndexFunc(old, func(m groups.Member) bool { return m.Value() == name })
		switch {
		case err != nil && i >= 0:
			out = append(out, old[i])
		case err != nil:
			return nil, groups.Invalid(name + " cannot be read")
		case identity == "":
			return nil, groups.Invalid(noStackAt(name))
		default:
			out = append(out, groups.Member{Stack: id, Name: nameOf(name), At: name, Identity: identity})
		}
	}
	return out, nil
}

// saveGroup saves a group and brings its stacks' rules up to date.
func (h *groupPages) saveGroup(ctx context.Context, g groups.Group) (groups.Group, error) {
	if g.Rule != nil {
		rule, ok := webhooks.NormalRule(ruleTrigger(updateRuleForm(*g.Rule)))
		if !ok {
			return g, groups.Invalid(strings.TrimSuffix(badRule, "."))
		}
		g.Rule.Steps, g.Rule.Days = rule.Steps, rule.Days
	}
	saved, err := h.Groups.Save(g)
	if err == nil {
		// A new group has no ID in the address, so the log is told it.
		audit.NoteObject(ctx, saved.ID)
		h.Auth.GroupsChanged()
		h.SyncGroupRules(ctx)
	}
	return saved, err
}

func (h *groupPages) deleteGroup(ctx context.Context, id string, version int) error {
	err := h.Groups.Delete(id, version)
	if err == nil {
		h.Auth.GroupsChanged()
		h.SyncGroupRules(ctx)
	}
	return err
}

// groupRun is a new run of a group's stacks, to be named, saved and planned on
// the runs page. It keeps the list it is saved with.
func (h *groupPages) groupRun(id, action string, saved []runs.View) (runs.Run, error) {
	run := runs.Run{Action: action}
	if runActionWords[action] == "" {
		run.Action = runs.Update
	}
	g, err := h.Groups.Get(id)
	if err != nil {
		return run, err
	}
	for _, m := range g.Stacks {
		run.Stacks = append(run.Stacks, runs.Member{Stack: m.Stack, Name: m.Name})
	}
	base := runActionWords[run.Action] + " " + g.Name
	run.Name = base
	for n := 2; slices.ContainsFunc(saved, func(v runs.View) bool { return v.Name == run.Name }); n++ {
		run.Name = base + " " + strconv.Itoa(n)
	}
	return run, nil
}

// ---------------------------------------------------------------- page

type groupMember struct {
	groups.Member
	Position int
	// Note says what of the group's rule or of the stack differs.
	Note        string
	First, Last bool
}

type groupCard struct {
	groups.Group
	Members []groupMember
	// Others are the stacks that can be added.
	Others []stackLink
	// Named is what else names the group.
	Named    []string
	RuleForm updateRuleView
	// RulesOff says why the group can have no update rule.
	RulesOff     string
	Error, Saved string
}

type groupsPageData struct {
	pageData
	Groups []groupCard
	// Unreadable says the saved groups cannot be read, so none is listed.
	Unreadable bool
}

// RemoveQuestion is asked before a group is removed.
func (c groupCard) RemoveQuestion() string {
	q := "Remove the group " + c.Name + "? No stack is removed."
	if len(c.Named) > 0 {
		q += " It is named by " + strings.Join(c.Named, " and ") + "."
	}
	return q
}

func (h *groupPages) groupCards(ctx context.Context, all []groups.Group) []groupCard {
	var stacks []stackLink
	if list, err := h.Stacks.List(); err == nil {
		for _, st := range list {
			stacks = append(stacks, h.link(st))
		}
		slices.SortFunc(stacks, func(a, b stackLink) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.At, b.At)) })
	}
	own := map[string]bool{}
	var alerts []webhooks.AlertDestination
	off := ""
	if h.Webhooks == nil {
		off = "No update rules. " + h.noWebhooks()
	} else {
		triggers, err := h.Webhooks.Triggers(ctx)
		if err != nil {
			off = "The update rules cannot be read."
		}
		for _, t := range triggers {
			own[t.StackID] = own[t.StackID] || t.Action == webhooks.ActionAutoUpdate && t.Group == ""
		}
		alerts, _ = h.Webhooks.AlertDestinations(ctx)
	}
	cards := make([]groupCard, len(all))
	for i, g := range all {
		c := groupCard{Group: g, RulesOff: off, Others: slices.Clone(stacks)}
		c.RuleForm = updateRuleView{DefaultWait: h.Deploys.WaitDays(nil), Form: firstRule()}
		if g.Rule != nil {
			c.RuleForm.Form = updateRuleForm(*g.Rule)
			c.Named = append(c.Named, "its update rule, which goes with it")
		}
		var told []string
		for _, a := range alerts {
			if slices.Contains(a.Groups, g.ID) {
				told = append(told, a.Name)
			}
		}
		if len(told) > 0 {
			c.Named = append(c.Named, "the alerts to "+strings.Join(told, ", ")+", which then tell nothing of its stacks")
		}
		for n, m := range g.Stacks {
			c.Others = slices.DeleteFunc(c.Others, func(s stackLink) bool { return s.At == m.At })
			v := groupMember{Member: m, Position: n + 1, First: n == 0, Last: n == len(g.Stacks)-1}
			from, choices := groups.RuleFor(all, m.Identity)
			switch {
			case m.Unreadable:
				v.Note = "cannot be read"
			case g.Rule == nil || off != "":
			case own[m.Identity]:
				v.Note = "has its own update rule"
			case from == nil && len(choices) > 1:
				v.Note = "in more than one group with a rule, so it has none until one is chosen on its page"
			case from != nil && from.ID != g.ID:
				v.Note = "has the rule from " + from.Name
			default:
				if st, err := h.Stacks.Get(m.Stack); err == nil && ruleNever(st) != "" {
					v.Note = "no rule: " + ruleNever(st)
				} else if why := h.groupRuleProblem(m.Identity); why != "" {
					v.Note = "does not have this rule as it is now: " + why + " Brine tries again every minute."
				}
			}
			c.Members = append(c.Members, v)
		}
		cards[i] = c
	}
	return cards
}

func (h *groupPages) groupSettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	d := &groupsPageData{pageData: h.head(r, "settings"), Unreadable: true}
	if auth.IsOwner(r) {
		all, err := h.Groups.List()
		d.Unreadable = err != nil
		d.Groups = h.groupCards(r.Context(), all)
	}
	h.render(w, "settings/groups.html", d)
}

// renderGroup answers a change with the group as it now is.
func (h *groupPages) renderGroup(w http.ResponseWriter, r *http.Request, id string, err error) {
	all, readErr := h.Groups.List()
	for _, c := range h.groupCards(r.Context(), all) {
		if c.ID != id {
			continue
		}
		if err != nil {
			audit.Failed(w)
			c.Error = sentence(err.Error()) + ". Nothing was changed."
		} else {
			c.Saved = "Saved."
		}
		h.render(w, "group-card", c)
		return
	}
	// The group is gone, or cannot be read: the page says which.
	if readErr != nil || err != nil {
		audit.Failed(w)
	}
	w.Header().Set("HX-Redirect", "/settings/groups")
}

// changeGroup makes one change of a group, as of the version its form had.
func (h *groupPages) changeGroup(w http.ResponseWriter, r *http.Request, change func(*groups.Group, url.Values) error) {
	r, release, ok := h.groupChange(w, r)
	if !ok {
		return
	}
	defer release()
	r.Body = http.MaxBytesReader(w, r.Body, maxHostForm)
	if r.ParseForm() != nil {
		http.Error(w, "Invalid form data. Nothing was changed.", http.StatusBadRequest)
		return
	}
	id := chi.URLParam(r, "id")
	g, err := h.Groups.Get(id)
	if err == nil {
		g.Version, _ = strconv.Atoi(r.PostFormValue("version"))
		if err = change(&g, r.PostForm); err == nil {
			_, err = h.saveGroup(r.Context(), g)
		}
	}
	h.renderGroup(w, r, id, err)
}

func (h *groupPages) groupCreate(w http.ResponseWriter, r *http.Request) {
	r, release, ok := h.groupChange(w, r)
	if !ok {
		return
	}
	defer release()
	r.Body = http.MaxBytesReader(w, r.Body, maxHostForm)
	if r.ParseForm() != nil {
		http.Error(w, "Invalid form data. Nothing was changed.", http.StatusBadRequest)
		return
	}
	if _, err := h.saveGroup(r.Context(), groups.Group{Name: r.PostFormValue("name"), Note: r.PostFormValue("note")}); err != nil {
		h.renderAlert(w, "error", sentence(err.Error())+".")
		return
	}
	w.Header().Set("HX-Redirect", "/settings/groups")
}

func (h *groupPages) groupRename(w http.ResponseWriter, r *http.Request) {
	h.changeGroup(w, r, func(g *groups.Group, form url.Values) error {
		g.Name, g.Note = form.Get("name"), form.Get("note")
		return nil
	})
}

// groupStacks takes the ticked stacks: those in the group keep their order, and
// new ones follow.
func (h *groupPages) groupStacks(w http.ResponseWriter, r *http.Request) {
	h.changeGroup(w, r, func(g *groups.Group, form url.Values) error {
		chosen := form["stack"]
		var names []string
		for _, m := range g.Stacks {
			if slices.Contains(chosen, m.Value()) {
				names = append(names, m.Value())
			}
		}
		for _, name := range chosen {
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
		var err error
		g.Stacks, err = h.members(names, g.Stacks)
		return err
	})
}

// groupMove moves a stack one place up or down.
func (h *groupPages) groupMove(w http.ResponseWriter, r *http.Request) {
	h.changeGroup(w, r, func(g *groups.Group, form url.Values) error {
		i := slices.IndexFunc(g.Stacks, func(m groups.Member) bool { return m.Value() == form.Get("stack") })
		j := i + map[string]int{"up": -1, "down": 1}[form.Get("to")]
		if i < 0 || j < 0 || j >= len(g.Stacks) || i == j {
			return groups.Invalid("The stack cannot be moved there")
		}
		g.Stacks[i], g.Stacks[j] = g.Stacks[j], g.Stacks[i]
		return nil
	})
}

// groupRule saves the group's update rule, or removes it with off.
func (h *groupPages) groupRule(w http.ResponseWriter, r *http.Request) {
	h.changeGroup(w, r, func(g *groups.Group, form url.Values) error {
		g.Rule = nil
		if form.Get("off") == "" {
			rule := groups.Rule(readRuleForm(form))
			g.Rule = &rule
		}
		return nil
	})
}

func (h *groupPages) groupDelete(w http.ResponseWriter, r *http.Request) {
	r, release, ok := h.groupChange(w, r)
	if !ok {
		return
	}
	defer release()
	version, _ := strconv.Atoi(r.PostFormValue("version"))
	id := chi.URLParam(r, "id")
	if err := h.deleteGroup(r.Context(), id, version); err != nil {
		h.renderGroup(w, r, id, err)
		return
	}
	w.Header().Set("HX-Redirect", "/settings/groups")
}

// ---------------------------------------------------------------- API

type apiGroupStack struct {
	Name       string `json:"name"`
	Host       string `json:"host,omitempty"`
	Unreadable bool   `json:"unreadable,omitempty"`
}

type apiGroup struct {
	ID      string          `json:"id"`
	Name    string          `json:"name"`
	Note    string          `json:"note"`
	Version int             `json:"version"`
	Stacks  []apiGroupStack `json:"stacks"`
	Rule    *groups.Rule    `json:"update_rule"`
}

func toAPIGroup(g groups.Group) apiGroup {
	out := apiGroup{ID: g.ID, Name: g.Name, Note: g.Note, Version: g.Version, Stacks: []apiGroupStack{}, Rule: g.Rule}
	for _, m := range g.Stacks {
		// Saving takes "host/name", which the two make.
		host, _, _ := strings.Cut(m.At, "/")
		out.Stacks = append(out.Stacks, apiGroupStack{Name: m.Name, Host: host, Unreadable: m.Unreadable})
	}
	return out
}

func groupError(w http.ResponseWriter, err error) {
	hooksReply(w, groupStatus(err), map[string]string{"error": sentence(err.Error()) + "."})
}

func (h *groupPages) groupsAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	switch {
	case !auth.Authenticated(r) || !auth.IsAccount(r):
		http.Error(w, "Authentication is required", http.StatusUnauthorized)
		return
	}
	all, err := h.Groups.List()
	if err != nil {
		groupError(w, err)
		return
	}
	out := []apiGroup{}
	for _, g := range all {
		out = append(out, toAPIGroup(g))
	}
	hooksReply(w, http.StatusOK, map[string]any{"groups": out})
}

// groupSaveAPI takes the whole group.
func (h *groupPages) groupSaveAPI(w http.ResponseWriter, r *http.Request) {
	r, release, ok := h.groupChange(w, r)
	if !ok {
		return
	}
	defer release()
	var in struct {
		Name    string       `json:"name"`
		Note    string       `json:"note"`
		Stacks  []string     `json:"stacks"`
		Rule    *groups.Rule `json:"update_rule"`
		Version int          `json:"version"`
	}
	if !hooksDecode(w, r, &in) {
		return
	}
	g := groups.Group{ID: chi.URLParam(r, "id"), Name: in.Name, Note: in.Note, Rule: in.Rule, Version: in.Version}
	var old []groups.Member
	var err error
	if g.ID != "" {
		var now groups.Group
		now, err = h.Groups.Get(g.ID)
		old = now.Stacks
	}
	if err == nil {
		g.Stacks, err = h.members(in.Stacks, old)
	}
	if err == nil {
		g, err = h.saveGroup(r.Context(), g)
	}
	if err != nil {
		groupError(w, err)
		return
	}
	hooksReply(w, http.StatusOK, toAPIGroup(g))
}

func (h *groupPages) groupDeleteAPI(w http.ResponseWriter, r *http.Request) {
	r, release, ok := h.groupChange(w, r)
	if !ok {
		return
	}
	defer release()
	version, _ := strconv.Atoi(r.URL.Query().Get("version"))
	if err := h.deleteGroup(r.Context(), chi.URLParam(r, "id"), version); err != nil {
		groupError(w, err)
		return
	}
	hooksReply(w, http.StatusNoContent, nil)
}

// ---------------------------------------------------------------- stack list

// listGroups is what a list of stacks does with groups: ?group=<id> shows one
// group's stacks, and ?gather=1 gathers by group. The browser keeps both in
// cookies, which an address without them follows.
type listGroups struct {
	All        []groups.Group
	Selected   string
	Gather     bool
	Unreadable bool
	// Gone is set when the group asked for is not there: all stacks are shown.
	Gone bool
}

const (
	groupCookie  = "brine-stack-group"
	gatherCookie = "brine-stack-gather"
)

func (h *groupPages) listGroupsOf(r *http.Request) listGroups {
	var out listGroups
	choice := func(param, cookie string) string {
		if r.URL.Query().Has(param) {
			return r.URL.Query().Get(param)
		}
		if c, err := r.Cookie(cookie); err == nil {
			return c.Value
		}
		return ""
	}
	// A group names stacks that need not be the person's.
	if auth.Held(r.Context()) {
		return out
	}
	var err error
	if out.All, err = h.Groups.List(); err != nil {
		out.Unreadable = true
		return out
	}
	out.Selected, out.Gather = choice("group", groupCookie), choice("gather", gatherCookie) == "1" && len(out.All) > 0
	if out.Selected != "" && !slices.ContainsFunc(out.All, func(g groups.Group) bool { return g.ID == out.Selected }) {
		out.Selected, out.Gone = "", r.URL.Query().Get("group") != ""
	}
	return out
}

// Query is the choice as the page address has it.
func (l listGroups) Query() string {
	return "group=" + l.Selected + "&gather=" + map[bool]string{true: "1", false: "0"}[l.Gather]
}

// Group is the group shown, or nil.
func (l listGroups) Group() *groups.Group {
	for _, g := range l.All {
		if g.ID == l.Selected {
			return &g
		}
	}
	return nil
}

// apply leaves in the view the stacks of the chosen group, names each stack's
// other groups and, when gathering, heads the list by group. A stack of two groups is
// under both, and those of none come last.
func (l listGroups) apply(v *stacksView) {
	names := map[string][]string{}
	for _, g := range l.All {
		for _, m := range g.Stacks {
			names[m.At] = append(names[m.At], g.Name)
		}
	}
	chosen := l.Group()
	if chosen != nil {
		v.Items = slices.DeleteFunc(v.Items, func(i stackItem) bool {
			return !slices.ContainsFunc(chosen.Stacks, func(m groups.Member) bool { return m.At == i.At })
		})
		v.Reading = slices.ContainsFunc(v.Items, func(i stackItem) bool { return i.Reading })
	}
	// The filter knows every group of a stack; the row names those that nothing
	// above it does.
	other := func(stack, head string) string {
		return strings.Join(slices.DeleteFunc(slices.Clone(names[stack]), func(name string) bool {
			return name == head || chosen != nil && name == chosen.Name
		}), ", ")
	}
	name := func(items []stackItem) {
		for n := range items {
			items[n].InGroups = other(items[n].At, "")
			items[n].Filter += " " + strings.Join(names[items[n].At], ", ")
		}
	}
	name(v.Items)
	for n := range v.Groups {
		v.Groups[n].Items = slices.DeleteFunc(v.Groups[n].Items, func(i stackItem) bool {
			return !slices.ContainsFunc(v.Items, func(o stackItem) bool { return o.At == i.At })
		})
		name(v.Groups[n].Items)
	}
	v.Groups = slices.DeleteFunc(v.Groups, func(g stackGroup) bool { return len(g.Items) == 0 })
	v.TableGroups = []stackGroup{{Items: v.Items}}
	if !l.Gather {
		return
	}
	// A head of a group says no host.
	if len(v.Groups) > 1 {
		for n := range v.Items {
			v.Items[n].ShowHost = v.Items[n].HostName
		}
	}
	// Each group's stacks in its order.
	var gathered []stackGroup
	for _, g := range l.All {
		if chosen != nil && g.ID != chosen.ID {
			continue
		}
		head := stackGroup{ID: g.ID, Name: g.Name, Key: "-" + g.ID}
		for _, m := range g.Stacks {
			if i := slices.IndexFunc(v.Items, func(i stackItem) bool { return i.At == m.At }); i >= 0 {
				item := v.Items[i]
				item.InGroups = other(item.At, g.Name)
				head.Items = append(head.Items, item)
			}
		}
		if len(head.Items) > 0 {
			gathered = append(gathered, head)
		}
	}
	none := stackGroup{Name: "No group", Key: "-none"}
	for _, i := range v.Items {
		if len(names[i.At]) == 0 {
			none.Items = append(none.Items, i)
		}
	}
	if len(none.Items) > 0 {
		slices.SortStableFunc(none.Items, func(a, b stackItem) int { return cmp.Compare(a.Name, b.Name) })
		gathered = append(gathered, none)
	}
	v.Groups, v.TableGroups, v.Gathered = gathered, gathered, true
}

// groupsInView names the hosts a list of stacks has a head for.
func (h *groupPages) groupsInView(r *http.Request, scope hostScope) []stackGroup {
	var out []stackGroup
	if len(scope.Choices) == 0 {
		return []stackGroup{{ID: hostdeploy.LocalHost, Name: h.machineName(r.Context()), Here: h.marksHere()}}
	}
	for _, c := range scope.Choices {
		if c.ID != "" && scope.Covers(c.ID) {
			out = append(out, stackGroup{ID: c.ID, Name: c.Name, Here: c.Here})
		}
	}
	return out
}
