package server

import (
	"context"
	"html"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/groups"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/secrets"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// editAdds is every route a line with Edit opens beyond what deploying reaches.
// The value says it is one of a workspace stack's files.
var editAdds = map[string]bool{
	"GET /stacks/{host}/{name}/edit":                    true,
	"PUT /web/stacks/{host}/{name}":                     true,
	"PUT /web/stacks/{host}/{name}/files/{filename}":    true,
	"DELETE /web/stacks/{host}/{name}/files/{filename}": true,
	"POST /web/stacks/{host}/{name}/files":              true,
	"POST /web/stacks/{host}/{name}/files/upload":       true,
	"POST /web/stacks/{host}/{name}/entrypoint":         true,
	"POST /web/stacks/{host}/{name}/validate":           true,
	"POST /web/stacks/{host}/{name}/fmt":                true,
	"GET /stacks/{host}/{name}/restore":                 true,
	"POST /stacks/{host}/{name}/restore":                true,
	"GET /stacks/{host}/{name}/variables":               false,
	"POST /stacks/{host}/{name}/variables":              false,
	"GET /web/stacks/{host}/{name}/variables":           false,
	"GET /web/stacks/{host}/{name}/managed-secrets":     false,
	"GET /web/stacks/{host}/{name}/needed-secrets":      false,
	"POST /stacks/{host}/{name}/managed-secrets/typed":  false,
}

// reaches lists the routes the middleware passes on, by what is asked.
func (f *heldFixture) reaches(t *testing.T, p principal, stack string) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, route := range walkRoutes(t, f.s) {
		method, pattern, _ := strings.Cut(route, " ")
		path := heldPath(pattern, stack)
		if route == "POST /logout" || f.admits(fixtureRequest(method, path, "")) {
			continue
		}
		out[route] = f.admits(f.as(p, true, method, path))
	}
	return out
}

// opened checks that editor reaches exactly what base does, and the routes of
// editAdds that want allows.
func opened(t *testing.T, who string, base, editor map[string]bool, want func(route string, files bool) bool) {
	t.Helper()
	for route := range editAdds {
		if _, ok := editor[route]; !ok {
			t.Errorf("%s is not a route of the router", route)
		}
	}
	for route, got := range editor {
		files, listed := editAdds[route]
		if expect := base[route] || listed && want(route, files); got != expect {
			t.Errorf("%s, %s: reached %v, want %v", who, route, got, expect)
		}
	}
}

func all(string, bool) bool  { return true }
func none(string, bool) bool { return false }

func TestEditOpensItsRoutesAlone(t *testing.T) {
	f := newHeldFixture(t)
	view := auth.Line{All: true, Level: auth.LevelView}
	held := f.held(t, "edie", stackLine(f.mine, auth.LevelEdit))
	heldDeploy := f.held(t, "dora", stackLine(f.mine, auth.LevelDeploy))
	raised := f.held(t, "rita", view, stackLine(f.mine, auth.LevelEdit))
	raisedDeploy := f.held(t, "rory", view, stackLine(f.mine, auth.LevelDeploy))
	everywhere := f.held(t, "alex", auth.Line{All: true, Level: auth.LevelEdit})
	deployer := f.held(t, "dana", auth.Line{All: true, Level: auth.LevelDeploy})

	for _, c := range []struct {
		who          string
		editor, base principal
	}{{"held", held, heldDeploy}, {"raised", raised, raisedDeploy}} {
		opened(t, c.who, f.reaches(t, c.base, heldMine), f.reaches(t, c.editor, heldMine), all)
		for _, stack := range []string{heldOther, "nosuchstack"} {
			opened(t, c.who+" on "+stack, f.reaches(t, c.base, stack), f.reaches(t, c.editor, stack), none)
		}
	}
	for _, stack := range []string{heldMine, heldOther} {
		opened(t, "all stacks on "+stack, f.reaches(t, deployer, stack), f.reaches(t, everywhere, stack), all)
	}

	// Files that come from Git are changed in the repository.
	testutil.OK(t, f.stacks.SwitchToGit(f.mine.ID, &store.GitSource{URL: "https://git.invalid/mine.git", Branch: "main"}, "compose.pkl"))
	opened(t, "a Git stack", f.reaches(t, heldDeploy, heldMine), f.reaches(t, held, heldMine), func(_ string, files bool) bool { return !files })
}

func TestEditFollowsTheStack(t *testing.T) {
	f := newHeldFixture(t)
	there := f.pairHosts(t)
	p := f.held(t, "edie", stackLine(f.mine, auth.LevelEdit))
	save := "/web/stacks/local/" + heldMine
	admitted := func(path string) bool { return f.admits(f.as(p, true, http.MethodPut, path)) }
	if !admitted(save) {
		t.Fatal("cannot save")
	}
	if admitted("/web/stacks/" + there.Host + "/mineremote") {
		t.Error("saves a stack without a line")
	}
	testutil.OK(t, f.stacks.SetHost(f.mine.ID, there.Host))
	if admitted(save) {
		t.Error("saves at the address the stack moved from")
	}
	if !admitted("/web/stacks/" + there.Host + "/" + heldMine) {
		t.Error("the moved stack is no longer theirs")
	}
	testutil.OK(t, f.stacks.Delete(f.mine.ID))
	testutil.Create(t, f.stacks, heldMine, "// another\n")
	if admitted(save) {
		t.Error("saves the new stack of the same name")
	}
}

// formAs sends a form by method as p's browser does.
func (f *heldFixture) formAs(p principal, method, path string, body io.Reader, htmx bool) *httptest.ResponseRecorder {
	r := f.as(p, true, method, path)
	r.Body = io.NopCloser(body)
	r.ContentLength = -1
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if htmx {
		r.Header.Set("HX-Request", "true")
	}
	return f.do(r, nil)
}

func (f *heldFixture) file(t *testing.T, name string) string {
	t.Helper()
	if name == "" {
		name = f.mine.EffectiveEntrypoint()
	}
	data, err := f.stacks.ReadFile(f.mine.ID, name)
	if err != nil {
		return "(none)"
	}
	return string(data)
}

func TestAnEditorsSavesAreTheirs(t *testing.T) {
	f := newHeldFixture(t)
	p := f.held(t, "edie", stackLine(f.mine, auth.LevelEdit))
	at := "/web/stacks/local/" + heldMine
	send := func(method, path string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		w := f.formAs(p, method, path, strings.NewReader(form.Encode()), true)
		if w.Code >= 300 || strings.Contains(w.Body.String(), "ui-alert--error") {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
		return w
	}
	send(http.MethodPut, at, url.Values{"pkl_content": {"// edie's\n"}, "active_file": {"compose.pkl"}})
	if got := f.file(t, "compose.pkl"); got != "// edie's\n" {
		t.Fatal("not saved:", got)
	}
	versions, err := f.s.versions.List(context.Background(), f.mine, 0, 10)
	testutil.OK(t, err)
	if len(versions) == 0 || !strings.Contains(versions[0].By, "edie") {
		t.Errorf("the version does not name them: %+v", versions)
	}
	f.s.audit.Flush()
	trail, err := os.ReadFile(f.s.audit.Path())
	testutil.OK(t, err)
	// Below owner, the entry is in that role's own file.
	entries, err := f.s.audit.Read("", 0, 200)
	testutil.OK(t, err)
	named := strings.Contains(string(trail), "edie")
	for _, e := range entries.Entries {
		named = named || strings.Contains(e.Actor, "edie") && e.Stack == heldMine && e.Result == "ok"
	}
	if !named {
		t.Errorf("the audit does not name them: %+v", entries.Entries)
	}

	testutil.OK(t, f.stacks.WriteFile(f.mine.ID, "other.pkl", "// other\n"))
	send(http.MethodPost, at+"/entrypoint", url.Values{"filename": {"other.pkl"}})
	if st, err := f.stacks.Get(f.mine.ID); err != nil || st.EffectiveEntrypoint() != "other.pkl" {
		t.Error("the main file:", err)
	}
	send(http.MethodPost, at+"/files", url.Values{"filename": {"more.txt"}})
	send(http.MethodPut, at+"/files/more.txt", url.Values{"pkl_content": {"more"}})
	if got := f.file(t, "more.txt"); got != "more" {
		t.Error("the added file:", got)
	}
	send(http.MethodDelete, at+"/files/more.txt", nil)
	if got := f.file(t, "more.txt"); got != "(none)" {
		t.Error("the deleted file:", got)
	}
	vars := "/stacks/local/" + heldMine + "/variables"
	if w := f.postAs(p, vars, url.Values{"action": {"save"}, "name": {"GREETING"}, "value": {"hello"}}); w.Code != http.StatusSeeOther {
		t.Error("set a variable:", w.Code, w.Body)
	}
	if page := f.get("/web/stacks/local/"+heldMine+"/variables", &p).Body.String(); !strings.Contains(page, "GREETING") {
		t.Error("the page does not show their variable")
	}
	if w := f.postAs(p, vars, url.Values{"action": {"delete"}, "name": {"GREETING"}}); w.Code != http.StatusSeeOther {
		t.Error("delete a variable:", w.Code, w.Body)
	}

	restore := "/stacks/local/" + heldMine + "/restore"
	versions, err = f.s.versions.List(context.Background(), f.mine, 0, 20)
	testutil.OK(t, err)
	first := strconv.Itoa(versions[len(versions)-1].Number)
	review := f.get(restore+"?version="+first, &p)
	seen := regexp.MustCompile(`name="seen" value="([^"]*)"`).FindStringSubmatch(review.Body.String())
	if seen == nil {
		t.Fatalf("no review: %d %s", review.Code, review.Body)
	}
	if w := f.postAs(p, restore, url.Values{"version": {first}, "seen": {seen[1]}}); w.Code >= 400 {
		t.Fatal("restore:", w.Code, w.Body)
	}
	if got := f.file(t, "compose.pkl"); got != "// mine\n" {
		t.Error("not restored:", got)
	}
	versions, err = f.s.versions.List(context.Background(), f.mine, 0, 20)
	testutil.OK(t, err)
	if !strings.Contains(versions[0].By, "edie") {
		t.Errorf("the restored version does not name them: %+v", versions[0])
	}

	// Neither a request's context nor the person is an owner's.
	f.asPerson(p, at+"/host/apply", nil, func(r *http.Request) {
		if auth.MayTakeOver(r.Context()) || auth.IsOwner(r) || auth.RoleOf(r) != auth.RoleDeployer {
			t.Error("takes over:", auth.MayTakeOver(r.Context()), "owner:", auth.IsOwner(r), auth.RoleOf(r))
		}
	})
}

// Every owner's check below the routes stays false, also with Edit on all.
func TestEditOnAllStacksIsNotAnOwner(t *testing.T) {
	f := newHeldFixture(t)
	p := f.held(t, "alex", auth.Line{All: true, Level: auth.LevelEdit})
	people, err := f.authn.People()
	testutil.OK(t, err)
	at := slices.IndexFunc(people, func(one auth.Person) bool { return one.Subject == "sub-alex" })
	if len(people[at].Lines) != 1 || people[at].Lines[0].Level != auth.LevelEdit {
		t.Errorf("stored as role %v and lines %v", people[at].Role, people[at].Lines)
	}
	f.asPerson(p, "/web/stacks/local/"+heldMine+"/host/apply", nil, func(r *http.Request) {
		if auth.MayTakeOver(r.Context()) || auth.IsOwner(r) || auth.RoleOf(r) != auth.RoleDeployer {
			t.Error("takes over:", auth.MayTakeOver(r.Context()), "owner:", auth.IsOwner(r), auth.RoleOf(r))
		}
	})
	f.asPerson(p, "/settings/tokens", url.Values{}, func(r *http.Request) {
		if _, err := f.authn.CreateToken(r, "", "cli", auth.RoleOwner, time.Hour); err == nil {
			t.Error("made an owner's token")
		}
		if _, err := f.authn.CreateProposeToken(r, "", "agent", auth.Proposal{New: true}, time.Hour); err == nil {
			t.Error("made a token that proposes")
		}
	})
}

// No token of a person with Edit saves or pushes: it is at most a deployer's.
func TestAnEditorsTokensOnlyDeploy(t *testing.T) {
	f := newHeldFixture(t)
	dir := filepath.Join(backupTestRoot(t), "tokens")
	testutil.OK(t, os.Mkdir(dir, 0o700))
	testutil.OK(t, f.authn.EnableLimitedTokens(dir))
	view := auth.Line{All: true, Level: auth.LevelView}
	named := 0
	mint := func(p principal) (tokens []string) {
		t.Helper()
		named++
		f.asPerson(p, "/settings/tokens", url.Values{}, func(r *http.Request) {
			secret, err := f.authn.CreateToken(r, "", "role"+strconv.Itoa(named), auth.RoleDeployer, time.Hour)
			testutil.OK(t, err)
			tokens = append(tokens, secret)
		})
		f.asPerson(p, "/settings/tokens", url.Values{}, func(r *http.Request) {
			secret, err := f.authn.CreateLimitedToken(r, "", "limited"+strconv.Itoa(named), auth.Limit{Right: auth.RightDeploy, All: true}, 24*time.Hour)
			testutil.OK(t, err)
			tokens = append(tokens, secret)
		})
		return tokens
	}
	for _, c := range []struct {
		who          string
		editor, base []auth.Line
	}{
		{"held", []auth.Line{stackLine(f.mine, auth.LevelEdit)}, []auth.Line{stackLine(f.mine, auth.LevelDeploy)}},
		{"raised", []auth.Line{view, stackLine(f.mine, auth.LevelEdit)}, []auth.Line{view, stackLine(f.mine, auth.LevelDeploy)}},
		{"all", []auth.Line{{All: true, Level: auth.LevelEdit}}, []auth.Line{{All: true, Level: auth.LevelDeploy}}},
	} {
		editor, base := mint(f.held(t, "e"+c.who, c.editor...)), mint(f.held(t, "d"+c.who, c.base...))
		for i := range editor {
			for _, route := range walkRoutes(t, f.s) {
				method, pattern, _ := strings.Cut(route, " ")
				path := heldPath(pattern, heldMine)
				if route == "POST /logout" || f.admits(fixtureRequest(method, path, "")) {
					continue
				}
				got := f.admits(withToken(editor[i], method, path))
				if want := f.admits(withToken(base[i], method, path)); got != want {
					t.Errorf("%s, token %d, %s: reached %v, a deployer's %v", c.who, i, route, got, want)
				}
			}
			for _, save := range [][2]string{
				{http.MethodPut, "/api/stacks/local/" + heldMine},
				{http.MethodPut, "/api/stacks/local/" + heldMine + "/files/compose.pkl"},
				{http.MethodPut, "/web/stacks/local/" + heldMine},
				{http.MethodPost, "/stacks/local/" + heldMine + "/variables"},
				{http.MethodPost, "/git/local/" + heldMine + ".git/git-receive-pack"},
				{http.MethodGet, "/git/local/" + heldMine + ".git/info/refs?service=git-receive-pack"},
			} {
				if f.admits(withToken(editor[i], save[0], save[1])) {
					t.Errorf("%s, token %d: %s %s is admitted", c.who, i, save[0], save[1])
				}
			}
		}
	}
}

// disable has the owner disable the person who signs in as name.
func (f *heldFixture) disable(t *testing.T, name string) {
	t.Helper()
	people, err := f.authn.People()
	testutil.OK(t, err)
	n := slices.IndexFunc(people, func(one auth.Person) bool { return one.Subject == "sub-"+name })
	f.asPerson(f.owner, "/settings/tokens", url.Values{}, func(r *http.Request) {
		testutil.OK(t, f.authn.ChangePerson(r, people[n].Handle, auth.DisablePerson, 0, ""))
	})
}

// late is a body that arrives only after before has run: between the request's
// admission and its write.
type late struct {
	before func()
	once   sync.Once
	io.Reader
}

func (l *late) Read(p []byte) (int, error) {
	l.once.Do(l.before)
	return l.Reader.Read(p)
}

// A line lowered, removed or lost with its group or its person while a save is
// on its way writes nothing.
func TestAnEditLostOnTheWaySavesNothing(t *testing.T) {
	f := newHeldFixture(t)
	at := "/web/stacks/local/" + heldMine
	vars := "/stacks/local/" + heldMine + "/variables"
	view := auth.Line{All: true, Level: auth.LevelView}
	// A second recipe, to make the main file.
	testutil.OK(t, f.stacks.WriteFile(f.mine.ID, "other.pkl", "// other\n"))
	group, err := f.s.groups.Save(groups.Group{Name: "team", Stacks: []groups.Member{member(f.mine)}})
	testutil.OK(t, err)
	writes := []struct {
		method, path string
		form         url.Values
	}{
		{http.MethodPut, at, url.Values{"pkl_content": {"// late\n"}, "active_file": {"compose.pkl"}}},
		{http.MethodPut, at + "/files/compose.pkl", url.Values{"pkl_content": {"// late\n"}}},
		{http.MethodPost, at + "/files", url.Values{"filename": {"late.txt"}}},
		{http.MethodPost, at + "/entrypoint", url.Values{"filename": {"other.pkl"}}},
		{http.MethodPost, vars, url.Values{"action": {"save"}, "name": {"LATE"}, "value": {"late"}}},
	}
	named := 0
	for _, person := range []string{"held", "raised", "group"} {
		for _, loss := range []string{"lowered", "removed", "disabled", "left the group"} {
			if (person == "group") != (loss == "left the group") {
				continue
			}
			for i, write := range writes {
				named++
				name := "late" + strings.Repeat("x", named)
				line := stackLine(f.mine, auth.LevelEdit)
				if person == "group" {
					line = auth.Line{Group: group.ID, Level: auth.LevelEdit}
				}
				lines := []auth.Line{line}
				if person == "raised" {
					lines = []auth.Line{view, line}
				}
				p := f.held(t, name, lines...)
				lose := func() {
					switch loss {
					case "lowered":
						lowered := slices.Clone(lines)
						lowered[len(lowered)-1].Level = auth.LevelDeploy
						f.give(t, name, lowered...)
					case "removed":
						if person == "raised" {
							f.give(t, name, view)
						} else {
							f.give(t, name, stackLine(f.other, auth.LevelDeploy))
						}
					case "disabled":
						f.disable(t, name)
					case "left the group":
						empty := group
						empty.Stacks = []groups.Member{}
						group, err = f.s.groups.Save(empty)
						testutil.OK(t, err)
					}
				}
				// The variables' form answers a refusal by status; the editor's
				// by a notice.
				htmx := i != len(writes)-1
				w := f.formAs(p, write.method, write.path, &late{before: lose, Reader: strings.NewReader(write.form.Encode())}, htmx)
				if !strings.Contains(w.Body.String(), "Not saved") {
					t.Errorf("%s, %s, %s %s: %d %.300s", person, loss, write.method, write.path, w.Code, w.Body)
				}
				if got := f.file(t, ""); got != "// mine\n" {
					t.Fatalf("%s, %s, %s %s wrote %q", person, loss, write.method, write.path, got)
				}
				if got := f.file(t, "late.txt"); got != "(none)" {
					t.Fatalf("%s, %s: made a file", person, loss)
				}
				if now, err := f.stacks.Get(f.mine.ID); err != nil || now.EffectiveEntrypoint() != f.mine.EffectiveEntrypoint() {
					t.Fatalf("%s, %s: changed the main file: %v", person, loss, err)
				}
				if page := f.get("/web/stacks/local/"+heldMine+"/variables", &f.owner).Body.String(); strings.Contains(page, "LATE") {
					t.Fatalf("%s, %s: set a variable", person, loss)
				}
				if person == "group" {
					group.Stacks = []groups.Member{member(f.mine)}
					group, err = f.s.groups.Save(group)
					testutil.OK(t, err)
				}
			}
		}
	}
}

// An Edit person is told nothing of a provider, and types no value over what a
// provider gives the stack.
func TestAnEditorLeavesProvidersAlone(t *testing.T) {
	f := newHeldFixture(t)
	p := f.held(t, "edie", stackLine(f.mine, auth.LevelEdit))
	bound := &secretfiles.Binding{Connection: "quokkavault", Kind: secrets.KindVault, Path: "quokkapath/db", Key: "quokkakey"}
	testutil.OK(t, f.s.secrets.Store.Set(f.mine.ID, "db-password", 0, "admin", bound))
	panel := "/web/stacks/local/" + heldMine + "/managed-secrets"
	if body := f.get(panel, &f.owner).Body.String(); !strings.Contains(body, "quokkapath") {
		t.Fatalf("the owner is not shown the binding: %s", body)
	}
	if w := f.get(panel, &p); w.Code != http.StatusOK || strings.Contains(w.Body.String(), "quokka") || !strings.Contains(w.Body.String(), "db-password") {
		t.Errorf("the panel: %d %s", w.Code, w.Body)
	}
	snapshot, err := f.s.secrets.Store.Load(f.mine.ID)
	testutil.OK(t, err)
	w := f.postAs(p, "/stacks/local/"+heldMine+"/managed-secrets/typed", url.Values{
		"revision": {strconv.FormatInt(snapshot.Revision, 10)}, "action": {"save"}, "name": {"db-password"}, "value": {"mine now"},
	})
	if w.Code != http.StatusConflict || strings.Contains(w.Body.String(), "quokka") {
		t.Errorf("a value over a binding: %d %s", w.Code, w.Body)
	}
	after, err := f.s.secrets.Store.Load(f.mine.ID)
	testutil.OK(t, err)
	if after.Revision != snapshot.Revision || after.Bindings["db-password"].Path != bound.Path {
		t.Errorf("the binding changed: %+v", after)
	}
}

// Where a line reaches Brine's own machine, the warning says that it reaches
// Brine itself.
func TestTheWarningNamesBrineWhereALineReachesIt(t *testing.T) {
	f := newHeldFixture(t)
	there := f.pairHosts(t)
	with, err := f.s.groups.Save(groups.Group{Name: "both", Stacks: []groups.Member{member(f.mine), member(there)}})
	testutil.OK(t, err)
	without, err := f.s.groups.Save(groups.Group{Name: "away", Stacks: []groups.Member{member(there)}})
	testutil.OK(t, err)
	f.sso(t, "sub-ada", "ada", "")
	page := f.get("/settings/people/access?handle="+url.QueryEscape(f.person(t, "ada").Handle), &f.owner).Body.String()
	warns := map[string]string{}
	for _, m := range regexp.MustCompile(`<option value="([^"]*)" data-warns="([^"]*)"`).FindAllStringSubmatch(page, -1) {
		warns[m[1]] = html.UnescapeString(m[2])
	}
	const brine = "Edit reaches the whole host, and Brine itself. A recipe can mount any "
	const host = "Edit reaches the whole host. A recipe can mount any "
	for value, want := range map[string]string{
		"all":                       brine + "of its folders.",
		"group:" + with.ID:          brine + "of its folders.",
		"group:" + without.ID:       host + "of its folders.",
		"stack:otterbox/mineremote": host + "folder of otterbox.",
	} {
		if got := warns[value]; got != want {
			t.Errorf("%s: %q, want %q (of %q)", value, got, want, slices.Collect(maps.Keys(warns)))
		}
	}
	// This machine's name is its own.
	if got := warns["stack:local/"+heldMine]; !strings.HasPrefix(got, brine+"folder of ") || strings.HasSuffix(got, "of its folders.") {
		t.Error("a stack of this machine:", got)
	}
}

// A save refused because the file changed is not recorded as made.
func TestARefusedSaveIsNotRecordedAsAccepted(t *testing.T) {
	f := newHeldFixture(t)
	p := f.held(t, "edie", stackLine(f.mine, auth.LevelEdit))
	for who, as := range map[string]principal{"edie": p, "the owner": f.owner} {
		form := url.Values{"pkl_content": {"// new\n"}, "active_file": {"compose.pkl"}, "base": {strings.Repeat("0", 64)}}
		w := f.formAs(as, http.MethodPut, "/web/stacks/local/"+heldMine, strings.NewReader(form.Encode()), true)
		if !strings.Contains(w.Body.String(), "Overwrite") {
			t.Fatalf("%s: not refused: %d %s", who, w.Code, w.Body)
		}
		f.s.audit.Flush()
		page, err := f.s.audit.Read("stack.", 0, 10)
		testutil.OK(t, err)
		if len(page.Entries) == 0 || page.Entries[0].Result == "accepted" {
			t.Errorf("%s: recorded as %+v", who, page.Entries)
		}
	}
}

// With Edit, shared variables: only those the stack reads.
func TestAnEditorIsShownTheSharedVariablesTheStackReads(t *testing.T) {
	pkl, err := exec.LookPath("pkl")
	if err != nil {
		t.Skip("pkl is not installed")
	}
	f := newHeldFixture(t)
	runner := f.s.Agent.Dill()
	runner.InProcess = &host.ValidateOptions{PklPath: pkl}
	runner.ResolveStack = func(string) (store.StackID, string, error) { return f.mine.ID, f.mine.Name, nil }
	runner.Variables, err = configvars.New(f.dataDir, f.stacks)
	testutil.OK(t, err)
	set := func(address, name, value string) {
		t.Helper()
		if w := f.postAs(f.owner, address, url.Values{"action": {"save"}, "name": {name}, "value": {value}}); w.Code != http.StatusSeeOther {
			t.Fatal(name, w.Code, w.Body)
		}
	}
	set("/variables", "SHARED_READ", "value-read")
	set("/variables", "SHARED_OTHER", "value-other")
	set("/stacks/local/"+heldMine+"/variables", "OWN", "value-own")
	testutil.OK(t, f.stacks.WriteFile(f.mine.ID, "compose.pkl", `x = read("env:DILL_VAR_SHARED_READ")`+"\n"))
	p := f.held(t, "edie", stackLine(f.mine, auth.LevelEdit))
	tab, editor := "/web/stacks/local/"+heldMine+"/variables", "/stacks/local/"+heldMine+"/edit"
	names := regexp.MustCompile(`(?m)^\s*variables: (.*),$`)
	suggested := func(as principal) string {
		t.Helper()
		w := f.get(editor, &as)
		found := names.FindStringSubmatch(w.Body.String())
		if found == nil {
			t.Fatalf("no suggestions: %d %s", w.Code, w.Body)
		}
		return found[1]
	}
	// Typed text whose own problem says whether it was given a variable's
	// value: the value is redacted, and the report quotes the line.
	given := func(as principal, name, value string) bool {
		text := `x = if (read("env:DILL_VAR_` + name + `") == "` + value + `") throw("was-" + "given") else throw("was-not")`
		form := url.Values{"pkl_content": {text}, "active_file": {"compose.pkl"}}
		body := f.formAs(as, http.MethodPost, "/web/stacks/local/"+heldMine+"/validate", strings.NewReader(form.Encode()), true).Body.String()
		return strings.Contains(body, "was-given")
	}
	const note = "Shared variables: only those the stack reads."

	all := f.get(tab, &f.owner).Body.String()
	for _, want := range []string{"SHARED_READ", "value-read", "SHARED_OTHER", "value-other", "OWN", "value-own"} {
		if !strings.Contains(all, want) {
			t.Errorf("the owner's tab lacks %s", want)
		}
	}
	if strings.Contains(all, note) || !strings.Contains(suggested(f.owner), "SHARED_OTHER") || !given(f.owner, "SHARED_OTHER", "value-other") {
		t.Error("the owner is not shown what they were:", suggested(f.owner))
	}

	mine := f.get(tab, &p).Body.String()
	for _, want := range []string{note, "SHARED_READ", "value-read", "OWN", "value-own"} {
		if !strings.Contains(mine, want) {
			t.Errorf("the tab lacks %s", want)
		}
	}
	if strings.Contains(mine, "SHARED_OTHER") || strings.Contains(mine, "value-other") {
		t.Error("the tab shows a shared variable the stack does not read")
	}
	if got := suggested(p); got != `["OWN","SHARED_READ"]` {
		t.Error("suggested:", got)
	}
	if given(p, "SHARED_OTHER", "value-other") {
		t.Error("a check of typed text is given a shared variable the stack does not read")
	}
	if !given(p, "SHARED_READ", "value-read") {
		t.Error("a check of typed text lacks what the stack reads")
	}
	// Refused saves draw the whole page.
	refused := f.postAs(p, "/stacks/local/"+heldMine+"/variables", url.Values{"action": {"save"}, "name": {"not a name"}, "value": {"x"}})
	if refused.Code != http.StatusBadRequest || strings.Contains(refused.Body.String(), "SHARED_OTHER") {
		t.Errorf("a refused save: %d", refused.Code)
	}

	// A file that cannot be read shows none.
	testutil.OK(t, f.stacks.WriteFile(f.mine.ID, "other.pkl", "// other\n"))
	found, err := filepath.Glob(filepath.Join(f.dataDir, "stacks", "*", "other.pkl"))
	testutil.OK(t, err)
	if len(found) != 1 {
		t.Fatal("other.pkl:", found)
	}
	testutil.OK(t, os.Chmod(found[0], 0))
	if body := f.get(tab, &p).Body.String(); strings.Contains(body, "SHARED_") || !strings.Contains(body, "OWN") {
		t.Error("with a file unread:", body)
	}
}
