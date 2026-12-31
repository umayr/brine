package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/groups"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// The page of one person: the lines that say which stacks they reach, and how
// far.

const personPath = "/settings/people/access"

func personHref(handle string) string { return personPath + "?handle=" + url.QueryEscape(handle) }

// levelWords are the levels as the page says them, lowest first.
var levelWords = []struct {
	Level       auth.Level
	Value, Name string
}{{auth.LevelView, "view", "View"}, {auth.LevelDeploy, "deploy", "Deploy"}, {auth.LevelPropose, "propose", "Propose"}, {auth.LevelEdit, "edit", "Edit"}}

// editWarns is what the page says beside a line that gives Edit. folders is
// whose it says a recipe can mount: a line for one stack names the host. brine
// says that the line reaches Brine's own machine, and with it Brine's data.
func editWarns(folders string, brine bool) string {
	reaches := "Edit reaches the whole host"
	if brine {
		reaches += ", and Brine itself"
	}
	return reaches + ". A recipe can mount any " + folders + "."
}

func accessLevel(level auth.Level) string {
	for _, l := range levelWords {
		if l.Level == level {
			return l.Name
		}
	}
	return "Unknown"
}

// roleLevel is the level that a role for every stack is shown as; an owner's is
// none.
func roleLevel(role auth.Role) auth.Level {
	switch role {
	case auth.RoleViewer:
		return auth.LevelView
	case auth.RoleDeployer:
		return auth.LevelDeploy
	}
	return 0
}

// personLines are what a person has, a role for every stack as such a line.
func personLines(p auth.Person) []auth.Line {
	if level := roleLevel(p.Role); level != 0 {
		return []auth.Line{{All: true, Level: level}}
	}
	return p.Lines
}

// accessTarget is one thing a line can be for: every stack, a group or a stack.
type accessTarget struct {
	Value, Name, Host string
	// Warns is what a line with Edit for it is said to reach.
	Warns string
	// Reaches are the stacks it covers now, as they are called on the page.
	Reaches []string
	covers  []store.StackID
}

// accessTargets are what the lines of a person can be for.
type accessTargets struct {
	Groups, Stacks []accessTarget
	// GroupsUnread says that the groups cannot be read, so what a line for one
	// covers is unknown and nothing is saved.
	GroupsUnread bool
	stacks       []*store.Stack
	allWarns     string
}

func (h *accountPages) accessTargets(ctx context.Context) (accessTargets, error) {
	var out accessTargets
	all, err := h.Stacks.List()
	if err != nil {
		return out, err
	}
	out.stacks = all
	called := map[store.StackID]string{}
	// The stacks on Brine's own machine.
	local := map[store.StackID]bool{}
	for _, st := range all {
		if st.Host == "" || st.Host == hostdeploy.LocalHost {
			local[st.ID] = true
		}
		link := h.link(st)
		called[st.ID] = link.Name
		if link.Host != "" {
			called[st.ID] += " · " + link.Host
		}
		warns := editWarns("folder of "+h.hostName(cmp.Or(st.Host, hostdeploy.LocalHost)), local[st.ID])
		out.Stacks = append(out.Stacks, accessTarget{Value: "stack:" + link.At, Name: link.Name, Host: link.Host, Warns: warns, Reaches: []string{called[st.ID]}, covers: []store.StackID{st.ID}})
	}
	byName := func(a, b accessTarget) int { return strings.Compare(a.Name+"/"+a.Host, b.Name+"/"+b.Host) }
	slices.SortFunc(out.Stacks, byName)
	saved, err := h.Groups.List()
	out.GroupsUnread = err != nil
	for _, g := range saved {
		one := accessTarget{Value: "group:" + g.ID, Name: g.Name}
		for _, m := range g.Stacks {
			if name, ok := called[m.Stack]; ok && !m.Unreadable {
				one.Reaches, one.covers = append(one.Reaches, name), append(one.covers, m.Stack)
			}
		}
		slices.Sort(one.Reaches)
		one.Warns = editWarns("of its folders", slices.ContainsFunc(one.covers, func(id store.StackID) bool { return local[id] }))
		out.Groups = append(out.Groups, one)
	}
	slices.SortFunc(out.Groups, byName)
	// All stacks takes in Brine's own machine where that has stacks or can.
	out.allWarns = editWarns("of its folders", len(local) > 0 || h.Deploys.LocalOn() || !h.Deploys.PairedOn())
	return out, nil
}

// EditWarns is what a line with Edit for all stacks is said to reach.
func (t accessTargets) EditWarns() string { return t.allWarns }

// Warns is what a line with Edit for the chosen value is said to reach.
func (t accessTargets) Warns(value string) string {
	for _, one := range slices.Concat(t.Groups, t.Stacks) {
		if one.Value == value {
			return one.Warns
		}
	}
	return t.allWarns
}

// value is how the page's form says what a line is for, or "" for a stack or a
// group that is gone.
func (t accessTargets) value(l auth.Line) string {
	switch {
	case l.All:
		return "all"
	case l.Stack != nil:
		if i := slices.IndexFunc(t.stacks, func(s *store.Stack) bool { return s.ID == l.Stack.Ref() && s.CreatedAt.Equal(l.Stack.Made) }); i >= 0 {
			id := t.stacks[i].ID
			for _, one := range t.Stacks {
				if one.covers[0] == id {
					return one.Value
				}
			}
		}
	default:
		if i := slices.IndexFunc(t.Groups, func(g accessTarget) bool { return g.Value == "group:"+l.Group }); i >= 0 {
			return t.Groups[i].Value
		}
	}
	return ""
}

// accessWords are a person's access in a few words, for the list of people.
func (t accessTargets) words(p auth.Person) string {
	if p.Role == auth.RoleOwner {
		return "Owner"
	}
	lines := personLines(p)
	if len(lines) == 0 {
		return "None"
	}
	var all auth.Level
	levels := map[store.StackID]auth.Level{}
	for _, l := range lines {
		if l.All {
			all = max(all, l.Level)
			continue
		}
		value := t.value(l)
		for _, one := range slices.Concat(t.Groups, t.Stacks) {
			if one.Value == value {
				for _, id := range one.covers {
					levels[id] = max(levels[id], l.Level)
				}
			}
		}
	}
	more := 0
	for _, level := range levels {
		if level > all {
			more++
		}
	}
	switch {
	case all != 0 && more == 0:
		return accessLevel(all) + " · all stacks"
	case all != 0:
		return fmt.Sprintf("%s · all stacks, more on %d", accessLevel(all), more)
	case more == 0:
		return "No stacks"
	case more == 1:
		return "1 stack"
	}
	return fmt.Sprintf("%d stacks", more)
}

type personSettingsData struct {
	pageData
	Crumbs  []Crumb
	Who     personRow
	Targets accessTargets
	Rows    []accessRow
	// Fixed is the role the provider's groups give, which nobody changes here.
	Fixed string
	// Owner says that they are an owner, which their lines would end.
	Owner bool
	// Own says that this is who is asking: nobody changes their own access.
	Own         bool
	Levels      []struct{ Value, Name string }
	Error, Done string
}

// accessRow is one line in the form.
type accessRow struct{ Target, Level string }

// personPage shows one person. rows are what was sent and refused, or nil.
func (h *accountPages) personPage(w http.ResponseWriter, r *http.Request, status int, handle string, data *personSettingsData) {
	people, err := h.Auth.People()
	i := slices.IndexFunc(people, func(p auth.Person) bool { return p.Handle == handle })
	if err != nil || i < 0 || !auth.CookieAuthenticated(r) {
		h.peoplePage(w, r, http.StatusNotFound, &peopleSettingsData{Error: sentence(auth.ErrPersonNotFound.Error()) + "."})
		return
	}
	targets, err := h.accessTargets(r.Context())
	if err != nil {
		h.peoplePage(w, r, http.StatusServiceUnavailable, &peopleSettingsData{Error: "The stacks cannot be read. Nothing was changed."})
		return
	}
	data.pageData = h.head(r, "settings")
	data.Who, data.Targets, data.Owner = h.personRow(people[i], targets), targets, people[i].Role == auth.RoleOwner
	data.Own = h.Auth.Person(r) == handle
	data.Crumbs = []Crumb{{Label: "People", Href: peopleHref}, {Label: data.Who.Called()}}
	for _, l := range levelWords {
		data.Levels = append(data.Levels, struct{ Value, Name string }{l.Value, l.Name})
	}
	if h.Auth.ProviderGroups() && people[i].Role != 0 {
		data.Fixed = data.Who.Access
	}
	if data.Rows == nil {
		for _, l := range personLines(people[i]) {
			if value := targets.value(l); value != "" {
				data.Rows = append(data.Rows, accessRow{value, l.Level.String()})
			}
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	if status != http.StatusOK {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
	}
	h.render(w, "settings/person.html", data)
}

func (h *accountPages) settingsPerson(w http.ResponseWriter, r *http.Request) {
	h.personPage(w, r, http.StatusOK, r.URL.Query().Get("handle"), &personSettingsData{})
}

func (h *accountPages) changeAccess(w http.ResponseWriter, r *http.Request) {
	handle := r.PostFormValue("handle")
	targets, levels := r.PostForm["target"], r.PostForm["level"]
	rows := make([]accessRow, min(len(targets), len(levels)))
	for i := range rows {
		rows[i] = accessRow{targets[i], levels[i]}
	}
	lines, err := h.accessLines(rows)
	if err == nil && len(targets) != len(levels) {
		err = auth.ErrLines
	}
	if err == nil {
		err = h.Auth.SetAccess(r, handle, lines)
	}
	if err == nil {
		h.personPage(w, r, http.StatusOK, handle, &personSettingsData{Done: "Saved."})
		return
	}
	status := tokenStatus(err)
	switch {
	case errors.Is(err, auth.ErrPersonNotFound):
		status = http.StatusNotFound
	case errors.Is(err, auth.ErrLines), errors.Is(err, auth.ErrOwnAccess), errors.Is(err, auth.ErrRoleFromProvider), errors.Is(err, errAccessTarget):
		status = http.StatusBadRequest
	case errors.Is(err, errAccessGroups):
		status = http.StatusServiceUnavailable
	}
	h.personPage(w, r, status, handle, &personSettingsData{Rows: rows, Error: sentence(err.Error()) + ". Nothing was changed."})
}

var (
	errAccessTarget = errors.New("a stack or group you chose is not there any more")
	errAccessGroups = errors.New("the groups cannot be read")
)

// accessLines reads the lines of the form. A stack is the one there is now.
func (h *accountPages) accessLines(rows []accessRow) (lines []auth.Line, err error) {
	// A page made without the groups left out the lines for them.
	saved, unread := h.Groups.List()
	if unread != nil {
		return nil, errAccessGroups
	}
	for _, row := range rows {
		var line auth.Line
		if line.Level.UnmarshalText([]byte(row.Level)) != nil {
			return nil, auth.ErrLines
		}
		kind, at, _ := strings.Cut(row.Target, ":")
		switch kind {
		case "all":
			line.All = true
		case "group":
			if !slices.ContainsFunc(saved, func(g groups.Group) bool { return g.ID == at }) {
				return nil, errAccessTarget
			}
			line.Group = at
		case "stack":
			stacks, ok := h.boundStacks([]string{at})
			if !ok {
				return nil, errAccessTarget
			}
			line.Stack = &stacks[0]
		default:
			return nil, auth.ErrLines
		}
		if !slices.ContainsFunc(lines, func(l auth.Line) bool { return sameTarget(l, line) && l.Level == line.Level }) {
			lines = append(lines, line)
		}
	}
	return lines, nil
}

func sameTarget(a, b auth.Line) bool {
	if a.Stack != nil && b.Stack != nil {
		return a.Stack.ID == b.Stack.ID
	}
	return a.All == b.All && a.Group == b.Group && (a.Stack == nil) == (b.Stack == nil)
}

// stackReach is one person in a stack's own list of who reaches it.
type stackReach struct{ Name, Href, Access, From string }

// reachOf lists who reaches a stack, for an owner where there are others.
func (h *Handler) reachOf(r *http.Request, stack *store.Stack) []stackReach {
	if !h.Auth.OIDCEnabled() || !auth.IsOwner(r) {
		return nil
	}
	all, err := h.Auth.Reaches(stack.ID, stack.CreatedAt)
	if err != nil || len(all) == 0 {
		return nil
	}
	saved, _ := h.Groups.List()
	out := []stackReach{{Name: h.Auth.OwnerName(), Access: "Owner"}}
	for _, one := range all {
		row := stackReach{Name: personName(one.Handle), Href: personHref(one.Handle), Access: "Owner"}
		if level := max(roleLevel(one.Role), one.Level); level != 0 {
			row.Access, row.From = accessLevel(level), "all stacks"
			switch {
			case one.From.Stack != nil:
				row.From = "this stack"
			case one.From.Group != "":
				row.From = "a group"
				if i := slices.IndexFunc(saved, func(g groups.Group) bool { return g.ID == one.From.Group }); i >= 0 {
					row.From = "group " + saved[i].Name
				}
			}
		}
		out = append(out, row)
	}
	return out
}
