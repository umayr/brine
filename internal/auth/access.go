package auth

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/internal/store"
)

// A person who signed in through the provider has a role for every stack, or
// lines: a level on chosen stacks. With a line for all stacks they have the role
// of its level on every route, as anyone with that role, and on a stack's own
// routes the higher of it and what their other lines give. Without one they are
// "held": they reach only heldRoutes, and on each stack's routes have the role
// that their level for that stack gives.

// Level is what a line gives on the stacks it covers. Each may do what the ones
// below it may, but for taking over containers: see MayTakeOver.
type Level int

const (
	LevelView   Level = iota + 1 // what a viewer does
	LevelDeploy                  // what a deployer does
	// LevelPropose also suggests changes to the files, which an owner accepts.
	// On every route it is a deployer's: see [ProposingPerson].
	LevelPropose
	LevelEdit // saves the files and variables: see editRoutes
)

var levelNames = map[Level]string{LevelView: "view", LevelDeploy: "deploy", LevelPropose: "propose", LevelEdit: "edit"}

func (l Level) String() string { return levelNames[l] }

func (l Level) MarshalText() ([]byte, error) { return []byte(l.String()), nil }

func (l *Level) UnmarshalText(text []byte) error {
	for level, name := range levelNames {
		if name == string(text) {
			*l = level
			return nil
		}
	}
	return errors.New("unknown level")
}

// role is the role whose view and checks a stack of this level gets. No level
// is the owner's: what Edit adds is in editRoutes alone.
func (l Level) role() Role {
	switch l {
	case LevelView:
		return RoleViewer
	case LevelDeploy, LevelPropose, LevelEdit:
		return RoleDeployer
	}
	return 0
}

// Line gives a level on one target: all stacks, one group or one stack.
type Line struct {
	All   bool        `json:"all_stacks,omitempty"`
	Group string      `json:"group,omitempty"` // its ID
	Stack *BoundStack `json:"stack,omitempty"`
	Level Level       `json:"level"`
}

const (
	maxLines   = 50
	maxGroupID = 100
)

func (l Line) valid() bool {
	targets := 0
	for _, set := range []bool{l.All, l.Group != "", l.Stack != nil} {
		if set {
			targets++
		}
	}
	return targets == 1 && l.Level.String() != "" && len(l.Group) <= maxGroupID &&
		(l.Stack == nil || validStacks([]BoundStack{*l.Stack}))
}

func validLines(lines []Line) bool {
	return len(lines) <= maxLines && !slices.ContainsFunc(lines, func(l Line) bool { return !l.valid() })
}

// mostRole is the highest role any of the lines gives, on whatever stacks.
func mostRole(lines []Line) (role Role) {
	for _, l := range lines {
		role = max(role, l.Level.role())
	}
	return role
}

// allRole is the role that a line for all stacks gives, or 0 without one.
func allRole(lines []Line) (role Role) {
	for _, l := range lines {
		if l.All {
			role = max(role, l.Level.role())
		}
	}
	return role
}

// Group is a group of stacks as it is now.
type Group struct {
	Name   string
	Stacks []BoundStack
}

// SetGroups is startup-only: how to read the groups of stacks, by ID. Without
// it, or when they cannot be read, a line for a group covers nothing. A stack
// that cannot be read is in none.
func (a *Authenticator) SetGroups(read func() (map[string]Group, error)) { a.groups = read }

// access is what a person's lines cover as one request finds them.
type access struct {
	of     *Authenticator
	all    Level
	stacks []leveled
	// unread is the most that lines for groups would give, where the groups
	// could not be read and so those lines cover nothing.
	unread Level
}

type leveled struct {
	BoundStack
	level Level
}

// resolve reads what the lines cover now. It reads the groups, so a.mu must not
// be held.
func (a *Authenticator) resolve(lines []Line) *access {
	out := &access{of: a}
	given := map[string][]BoundStack{}
	var groups map[string]Group
	read, unread := false, false
	for _, l := range lines {
		switch {
		case l.All:
			out.all = max(out.all, l.Level)
		case l.Stack != nil:
			out.stacks = append(out.stacks, leveled{*l.Stack, l.Level})
		default:
			if !read && a.groups != nil {
				found, err := a.groups()
				if err == nil {
					groups = found
				} else {
					unread = true
				}
			}
			read = true
			if unread {
				out.unread = max(out.unread, l.Level)
			}
			for _, s := range groups[l.Group].Stacks {
				out.stacks = append(out.stacks, leveled{s, l.Level})
				given[l.Group] = append(given[l.Group], s)
			}
		}
	}
	if len(given) > 0 {
		a.noteGranted(given)
	}
	return out
}

// level is the highest level of the lines that cover this very stack.
func (x *access) level(id store.StackID, made time.Time) Level {
	level := x.all
	for _, s := range x.stacks {
		if s.level > level && covers([]BoundStack{s.BoundStack}, id, made) {
			level = s.level
		}
	}
	return level
}

// levelAt is level of the stack at an address; one that cannot be read has none.
func (x *access) levelAt(host, name string) (Level, BoundStack) {
	if x.of.stackNamed == nil {
		return 0, BoundStack{}
	}
	id, made, err := x.of.stackNamed(host, name)
	if err != nil {
		return 0, BoundStack{}
	}
	return x.level(id, made), BoundStack{ID: id, Name: name, Made: made}
}

// linesOf are the lines of a person who has no role, or none for anyone else.
func (a *Authenticator) linesOf(handle string) []Line {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.people == nil || a.people.broken {
		return nil
	}
	one := a.people.person(handle)
	if one == nil || one.Disabled || one.Role != "" {
		return nil
	}
	return slices.Clone(one.Lines)
}

// Held reports whether ctx's request is of a person who has lines and no role,
// or of a token of theirs.
func Held(ctx context.Context) bool {
	info, _ := ctx.Value(ctxKey{}).(requestInfo)
	return info.held != nil
}

// LinesDeploy reports whether some line of ctx's person lets them deploy, and
// so make a token that does.
func LinesDeploy(ctx context.Context) bool {
	info, _ := ctx.Value(ctxKey{}).(requestInfo)
	lines := cmp.Or(info.held, info.raised)
	return lines != nil && (lines.all >= LevelDeploy || slices.ContainsFunc(lines.stacks, func(s leveled) bool { return s.level >= LevelDeploy }))
}

// ProposingPerson is the person signed in with ctx's browser session whose
// level on this very stack is propose or above, and that level. At propose they
// are offered Propose. Above it they save the files instead, and have only a
// proposal from before, to take back. A token is never one.
func ProposingPerson(ctx context.Context, id store.StackID, made time.Time) (handle string, level Level) {
	info, _ := ctx.Value(ctxKey{}).(requestInfo)
	lines := cmp.Or(info.held, info.raised)
	if info.method != "cookie" || info.person == "" || lines == nil {
		return "", 0
	}
	if level = lines.level(id, made); level < LevelPropose {
		return "", 0
	}
	return info.person, level
}

// ErrAccessUnread: what a person may do cannot be told right now. It permits
// nothing, and does not say that they have lost anything.
var ErrAccessUnread = errors.New("access cannot be read right now")

// ProposeUnread reports a signed-in person whom [ProposingPerson] turns down
// where a group that could not be read may give them the level.
func ProposeUnread(ctx context.Context) bool {
	info, _ := ctx.Value(ctxKey{}).(requestInfo)
	lines := cmp.Or(info.held, info.raised)
	return info.method == "cookie" && info.person != "" && lines != nil && lines.unread >= LevelPropose
}

// MayPropose reports whether the person of handle may, as things are now,
// propose changes to this very stack, or is an owner. Their open drafts can be
// changed and accepted only while it is true. It is ErrAccessUnread while that
// cannot be told: with sign-in off, or the people or a group that could say so
// unreadable. a.mu and no lock of a stack's groups may be held.
func (a *Authenticator) MayPropose(handle string, id store.StackID, made time.Time) (bool, error) {
	a.mu.Lock()
	if a.oidc == nil || a.people == nil || a.people.broken {
		a.mu.Unlock()
		return false, ErrAccessUnread
	}
	var role Role
	var lines []Line
	if one := a.people.person(handle); one != nil && !one.Disabled && one.Issuer == a.oidc.issuer {
		role, lines = one.role(), slices.Clone(one.Lines)
	}
	a.mu.Unlock()
	if role != 0 {
		return role == RoleOwner, nil
	}
	if len(lines) == 0 {
		return false, nil
	}
	found := a.resolve(lines)
	if found.level(id, made) >= LevelPropose {
		return true, nil
	}
	if found.unread >= LevelPropose {
		return false, ErrAccessUnread
	}
	return false, nil
}

// MayTakeOver reports whether ctx's request may have a deploy take over
// containers that Dill did not make, which are of no stack. Someone whose right
// to deploy is from lines for chosen stacks may not. Nor may someone with Edit
// on the stack, who could write a recipe that names any of them.
func MayTakeOver(ctx context.Context) bool {
	info, _ := ctx.Value(ctxKey{}).(requestInfo)
	lines := cmp.Or(info.held, info.raised)
	if lines == nil {
		return true
	}
	if info.heldStack != nil && lines.level(info.heldStack.ID, info.heldStack.Made) >= LevelEdit {
		return false
	}
	return info.held == nil && info.raised.all >= LevelDeploy && info.raised.all < LevelEdit
}

// lined is info with what the lines of its person cover, most being the highest
// role its credential may have on any stack.
func (a *Authenticator) lined(info requestInfo, lines []Line, most Role) requestInfo {
	covered := a.resolve(lines)
	if covered.all == 0 {
		info.held = covered
		return info
	}
	info.raised, info.most, info.role = covered, most, min(most, covered.all.role())
	return info
}

// raise gives info, on a stack's own route, the role that the person's lines
// give on that stack, where it is more than the one they have on every stack.
func (a *Authenticator) raise(r *http.Request, info requestInfo) requestInfo {
	if info.raised == nil {
		return info
	}
	if host, name, inPath := a.routeStack(r); inPath {
		if level, stack := info.raised.levelAt(host, name); level > 0 {
			info.role, info.heldStack = max(info.role, min(info.most, level.role())), &stack
			info.edits = level >= LevelEdit && info.method == "cookie"
		}
	}
	return info
}

// heldRoutes are the only routes a held person and their tokens reach, but for
// those that editRoutes adds for the browser of one with Edit. Any other is
// refused. The stack in an address is checked before the handler runs; a route
// without one has to leave out what [MayStack] refuses. A route goes
// here only when its handler shows nothing of a stack that is not the person's:
// no name, count, container, port, image, host reading or error text.
var heldRoutes = map[string]bool{
	"POST /logout": true,

	// A stack's own routes, with the role their level for it gives. Not here,
	// so refused: moving it, which is between hosts; the Git checkout of a stack
	// from Git, which other stacks can share; its update rule, which names
	// groups; and the note on its volumes, which is for deleting it.
	// Cloning a workspace stack's files, which gives its own versions.
	"GET /git/{host}/{name}.git/info/refs":                       true,
	"POST /git/{host}/{name}.git/git-upload-pack":                true,
	"GET /stacks/{host}/{name}":                                  true,
	"GET /api/stacks/{host}/{name}":                              true,
	"GET /api/stacks/{host}/{name}/updates":                      true,
	"GET /api/stacks/{host}/{name}/containers":                   true,
	"GET /api/stacks/{host}/{name}/snapshots":                    true,
	"GET /api/stacks/{host}/{name}/backup":                       true,
	"GET /api/stacks/{host}/{name}/requests":                     true,
	"GET /api/stacks/{host}/{name}/requests/{id}":                true,
	"GET /api/stacks/{host}/{name}/containers/{container}/logs":  true,
	"GET /api/stacks/{host}/{name}/jobs":                         true,
	"GET /api/stacks/{host}/{name}/waiting":                      true,
	"GET /api/stacks/{host}/{name}/jobs/{job}/runs":              true,
	"GET /api/stacks/{host}/{name}/jobs/{job}/runs/{run}/log":    true,
	"GET /api/stacks/{host}/{name}/files":                        true,
	"GET /api/stacks/{host}/{name}/files/{filename}":             true,
	"GET /api/stacks/{host}/{name}/versions":                     true,
	"GET /api/stacks/{host}/{name}/versions/{number}":            true,
	"GET /api/stacks/{host}/{name}/plan":                         true,
	"GET /api/stacks/{host}/{name}/validate":                     true,
	"GET /web/stacks/{host}/{name}/containers":                   true,
	"GET /web/stacks/{host}/{name}/usage":                        true,
	"GET /web/stacks/{host}/{name}/drift":                        true,
	"GET /web/stacks/{host}/{name}/backups":                      true,
	"GET /web/stacks/{host}/{name}/job-tab":                      true,
	"GET /web/stacks/{host}/{name}/logs":                         true,
	"GET /web/stacks/{host}/{name}/job-tab/{job}/runs/{run}/log": true,
	"GET /web/stacks/{host}/{name}/host/history":                 true,
	"GET /web/stacks/{host}/{name}/host/kept":                    true,
	"GET /web/stacks/{host}/{name}/host/snapshots":               true,
	"GET /web/stacks/{host}/{name}/host/output":                  true,
	"GET /web/stacks/{host}/{name}/host/status":                  true,
	"GET /web/stacks/{host}/{name}/host/waits":                   true,
	"GET /web/stacks/{host}/{name}/host/review":                  true,
	"GET /web/stacks/{host}/{name}/versions/{number}":            true,
	"GET /web/stacks/{host}/{name}/download":                     true,
	"GET /web/stacks/{host}/{name}/line-counts":                  true,
	"GET /web/stacks/{host}/{name}/jobs":                         true,
	"GET /web/stacks/{host}/{name}/used-by":                      true,
	"POST /api/stacks/{host}/{name}/start":                       true,
	"POST /api/stacks/{host}/{name}/stop":                        true,
	"POST /api/stacks/{host}/{name}/restart":                     true,
	"POST /api/stacks/{host}/{name}/up":                          true,
	"POST /api/stacks/{host}/{name}/plan":                        true,
	"POST /api/stacks/{host}/{name}/apply":                       true,
	"POST /api/stacks/{host}/{name}/updates":                     true,
	"POST /api/stacks/{host}/{name}/down":                        true,
	"POST /api/stacks/{host}/{name}/job":                         true,
	"POST /api/stacks/{host}/{name}/jobs/{job}/run":              true,
	"POST /api/stacks/{host}/{name}/jobs/{job}/runs/{run}/stop":  true,
	"POST /api/stacks/{host}/{name}/jobs/{job}/pause":            true,
	"POST /api/stacks/{host}/{name}/jobs/{job}/resume":           true,
	"POST /api/stacks/{host}/{name}/saves/{service}/pause":       true,
	"POST /api/stacks/{host}/{name}/saves/{service}/resume":      true,
	"POST /api/stacks/{host}/{name}/recover":                     true,
	"POST /api/stacks/{host}/{name}/goback":                      true,
	"POST /api/stacks/{host}/{name}/update":                      true,
	"POST /api/stacks/{host}/{name}/update/pull":                 true,
	"POST /api/stacks/{host}/{name}/backup":                      true,
	"DELETE /api/stacks/{host}/{name}/waiting":                   true,
	"POST /web/stacks/{host}/{name}/logs/save":                   true,
	"POST /web/stacks/{host}/{name}/validate/saved":              true,
	"POST /web/stacks/{host}/{name}/updates":                     true,
	"POST /web/stacks/{host}/{name}/backups/run":                 true,
	"POST /web/stacks/{host}/{name}/job-tab/{job}/run":           true,
	"POST /web/stacks/{host}/{name}/job-tab/{job}/stop":          true,
	"POST /web/stacks/{host}/{name}/job-tab/{job}/pause":         true,
	"POST /web/stacks/{host}/{name}/job-tab/{job}/resume":        true,
	"POST /web/stacks/{host}/{name}/save-tab/{service}/pause":    true,
	"POST /web/stacks/{host}/{name}/save-tab/{service}/resume":   true,
	"POST /web/stacks/{host}/{name}/host/plan":                   true,
	"POST /web/stacks/{host}/{name}/host/apply":                  true,
	"POST /web/stacks/{host}/{name}/host/update-pull":            true,
	"POST /web/stacks/{host}/{name}/host/cancel":                 true,
	"POST /web/stacks/{host}/{name}/host/discard":                true,

	// Their own proposed change, which the handler gives to the level propose
	// alone.
	"POST /web/stacks/{host}/{name}/propose":          true,
	"POST /web/stacks/{host}/{name}/propose/check":    true,
	"POST /web/stacks/{host}/{name}/propose/withdraw": true,

	// Their stacks, and counts over those.
	"GET /":                    true,
	"GET /web/dashboard":       true,
	"GET /stacks":              true,
	"GET /web/stacks":          true,
	"GET /attention":           true,
	"GET /web/attention/count": true,
	// What the Attention page asks once, of the hosts not read yet.
	"GET /web/attention/hosts": true,
	"GET /web/palette":         true,
	"GET /api/stacks":          true,
	"GET /api/attention":       true,

	// The browser's own settings, and the person's own tokens.
	"GET /settings":                true,
	"GET /settings/live-updates":   true,
	"GET /settings/logs":           true,
	"GET /settings/tokens":         true,
	"POST /settings/tokens":        true,
	"POST /settings/tokens/revoke": true,
}

// admitHeld judges the request of a held person, or of a token of theirs, which
// does no more than most. A status of 0 admits it, with info as the handler is
// to see it: its role is the one for the stack of the address, or viewer.
func (a *Authenticator) admitHeld(r *http.Request, info requestInfo, most Role) (requestInfo, int) {
	info.role = min(most, RoleViewer)
	if r.Method == http.MethodPost && r.URL.RawPath == "" && r.URL.Path == "/logout" {
		return info, 0
	}
	route, ok := a.route(r)
	if !ok || !heldRoutes[route] && !editable(info, route) {
		return info, http.StatusForbidden
	}
	if personRoutes[route] {
		if info.method != "cookie" {
			return info, http.StatusForbidden
		}
		return info, 0
	}
	if host, name, inPath := a.routeStack(r); inPath {
		level, stack := info.held.levelAt(host, name)
		if level == 0 {
			return info, http.StatusNotFound
		}
		info.role, info.heldStack = min(most, level.role()), &stack
		info.edits = level >= LevelEdit && info.method == "cookie"
	}
	if need, listed := routeRoles[route]; (!listed || info.role < need) && !a.admitEdit(&info, route) {
		return info, http.StatusForbidden
	}
	return info, 0
}

// refuseHeld answers what admitHeld refused. A stack with no level is answered
// as one that does not exist, which comes here too.
func refuseHeld(w http.ResponseWriter, r *http.Request, info requestInfo, status int) {
	if status != http.StatusNotFound {
		refuseRole(w, r, info.method, info.user, info.role)
		return
	}
	noteIdentity(r.Context(), info.method, info.user)
	noteRole(r.Context(), info.role)
	noteRefusal(r.Context())
	if wantsJSON(r) {
		writeJSONError(w, status, "stack not found")
		return
	}
	http.Error(w, "Stack not found", status)
}

// Opens reports whether whoever sent ctx's request reaches the page at the
// address, so that a page offers a held person no closed one. It is true for
// anyone else, whose links follow their role.
func Opens(ctx context.Context, address string) bool {
	info, _ := ctx.Value(ctxKey{}).(requestInfo)
	if info.held == nil {
		return true
	}
	u, err := url.Parse(address)
	if err != nil || u.IsAbs() || u.Host != "" || !strings.HasPrefix(u.Path, "/") {
		return false
	}
	a := info.held.of
	r := (&http.Request{Method: http.MethodGet, URL: u}).WithContext(context.Background())
	route, ok := a.route(r)
	if !ok || !heldRoutes[route] && !editable(info, route) {
		return false
	}
	if host, name, inPath := a.routeStack(r); inPath {
		level, stack := info.held.levelAt(host, name)
		if level == 0 {
			return false
		}
		info.edits, info.heldStack = level >= LevelEdit, &stack
		return heldRoutes[route] || a.admitEdit(&info, route)
	}
	return true
}

var (
	ErrLines     = errors.New("choose up to 50 stacks or groups, each to view, deploy, propose or edit")
	ErrOwnAccess = errors.New("you cannot change your own access")
)

// SetAccess gives a person these lines in place of their role, or none, which
// leaves them no access. Lines for all stacks alone that are a role are that
// role, and are kept as it, so that saving it unchanged changes nothing. Where
// the provider's groups give their role, that role
// wins and there is nothing to set. It ends what they have open.
func (a *Authenticator) SetAccess(r *http.Request, handle string, lines []Line) error {
	sess, ok := a.cookieSession(r)
	if !ok || r.Method != http.MethodPost || sess.role != RoleOwner || a.oidc == nil {
		return ErrCredentialSession
	}
	if sess.person == handle {
		return ErrOwnAccess
	}
	if !validLines(lines) {
		return ErrLines
	}
	given := make([]Line, len(lines))
	for i, l := range lines {
		if l.Stack != nil {
			stack := *l.Stack
			l.Stack = &stack
		}
		given[i] = l
	}
	if len(given) == 0 {
		given = nil
	}
	// What they are kept as: the lines, or the role that they amount to.
	as, kept := "", given
	if !a.oidc.groups() && len(given) > 0 && !slices.ContainsFunc(given, func(l Line) bool { return !l.All || l.Level > LevelDeploy }) {
		as, kept = mostRole(given).String(), nil
	}
	var was []Line
	var role string
	err := func() error {
		a.mu.Lock()
		defer a.mu.Unlock()
		if sess.life.Err() != nil {
			return ErrCredentialSession
		}
		changed := false
		err := a.changePeopleLocked(func(p *storedPeople) error {
			one := p.person(handle)
			if one == nil || one.Issuer != a.oidc.issuer {
				return ErrPersonNotFound
			}
			// As for a role: the name of one who never had access can pass on.
			if !one.Had && r.PostFormValue("subject") != one.Subject {
				return ErrPersonNotFound
			}
			if one.Role != "" && a.oidc.groups() {
				return ErrRoleFromProvider
			}
			role, was = one.Role, one.Lines
			changed = one.Role != as || !reflect.DeepEqual(one.Lines, kept)
			one.Role, one.Lines = as, kept
			one.Had = one.Had || given != nil
			return nil
		})
		if err == nil && changed {
			a.endPersonLocked(handle)
		}
		return err
	}()
	if err != nil {
		return err
	}
	// After the unlock, as naming a group reads the stacks.
	noteChanges(r.Context(), a.accessChanges(handle, role, was, given))
	return nil
}

// accessChanges says what the audit log is told of giving handle the lines now
// in place of their role or of the lines was: one for each thing added, changed
// or removed, with its target by name.
func (a *Authenticator) accessChanges(handle, role string, was, now []Line) []string {
	var groups map[string]Group
	if a.groups != nil {
		groups, _ = a.groups()
	}
	target := func(l Line) string {
		switch {
		case l.Stack != nil:
			return "stack " + l.Stack.Name
		case l.Group != "":
			if g, ok := groups[l.Group]; ok {
				return "group " + g.Name
			}
			return "group " + l.Group
		}
		return "all stacks"
	}
	// Lines on the same thing count as the highest of them.
	type on struct {
		all   bool
		group string
		stack store.StackID
		made  int64
	}
	levels := func(lines []Line) (map[on]Level, []on, map[on]Line) {
		level, line := map[on]Level{}, map[on]Line{}
		var order []on
		for _, l := range lines {
			key := on{all: l.All, group: l.Group}
			if l.Stack != nil {
				key.stack, key.made = l.Stack.Ref(), l.Stack.Made.UnixNano()
			}
			if _, met := level[key]; !met {
				order, line[key] = append(order, key), l
			}
			level[key] = max(level[key], l.Level)
		}
		return level, order, line
	}
	// A viewer's or a deployer's role is a line for all stacks.
	if held, _ := ParseRole(role); held == RoleViewer || held == RoleDeployer {
		level := LevelView
		if held == RoleDeployer {
			level = LevelDeploy
		}
		was, role = []Line{{All: true, Level: level}}, ""
	}
	before, beforeOrder, beforeLine := levels(was)
	after, afterOrder, afterLine := levels(now)
	var out []string
	say := func(what string) { out = append(out, handle+": "+what) }
	if role != "" {
		say("removed role " + role)
	}
	for _, key := range beforeOrder {
		if _, kept := after[key]; !kept {
			say("removed " + target(beforeLine[key]) + " (" + before[key].String() + ")")
		}
	}
	for _, key := range afterOrder {
		switch level, had := before[key]; {
		case !had:
			say("added " + target(afterLine[key]) + " (" + after[key].String() + ")")
		case level != after[key]:
			say("changed " + target(afterLine[key]) + " (" + after[key].String() + ")")
		}
	}
	if len(out) == 0 {
		say("access unchanged")
	}
	return out
}
