package server

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/groups"
	"github.com/umayr/brine/internal/testutil"
)

const accessPage = "/settings/people/access"

// person is one person as they are listed now.
func (f *heldFixture) person(t *testing.T, name string) auth.Person {
	t.Helper()
	people, err := f.authn.People()
	testutil.OK(t, err)
	for _, p := range people {
		if p.Subject == "sub-"+name {
			return p
		}
	}
	t.Fatal("nobody signed in as", name)
	return auth.Person{}
}

func accessForm(p auth.Person, lines ...string) url.Values {
	form := url.Values{"handle": {p.Handle}, "subject": {p.Subject}}
	for _, line := range lines {
		target, level, _ := strings.Cut(line, " ")
		form.Add("target", target)
		form.Add("level", level)
	}
	return form
}

func TestAnOwnerGivesAPersonLines(t *testing.T) {
	t.Parallel()
	f := newHeldFixture(t)
	f.sso(t, "sub-sam", "sam", "")
	sam := f.person(t, "sam")
	family, err := f.s.groups.Save(groups.Group{Name: "Family", Stacks: []groups.Member{member(f.mine)}})
	testutil.OK(t, err)

	w := f.post(accessPage, accessForm(sam, "group:"+family.ID+" view", "stack:local/"+heldMine+" deploy", "stack:local/"+heldMine+" deploy"), &f.owner)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Saved.") {
		t.Fatal(w.Code, w.Body)
	}
	if got := f.person(t, "sam").Lines; len(got) != 2 || got[0].Group != family.ID || got[1].Stack.ID != f.mine.ID || got[1].Level != auth.LevelDeploy {
		t.Fatalf("%+v", got)
	}
	if body := f.get("/settings/people", &f.owner).Body.String(); !strings.Contains(body, `<td data-l="Access">1 stack</td>`) {
		t.Error("the list does not say how many stacks:", body)
	}
	page := f.get(accessPage+"?handle="+url.QueryEscape(sam.Handle), &f.owner).Body.String()
	if strings.Count(page, "data-line>") != 3 { // and the empty one that Add copies
		t.Error("lines on the page:", strings.Count(page, "data-line>"))
	}
	// The stack says the same, by the line that gives the most.
	for stack, want := range map[string]bool{heldMine: true, heldOther: false} {
		body := f.get("/stacks/local/"+stack, &f.owner).Body.String()
		if got := strings.Contains(body, "Deploy</td><td class=\"ui-cell-muted\">this stack"); got != want {
			t.Errorf("%s says that sam reaches it: %v", stack, got)
		}
	}
	// The group shrinks to nothing, and the stack's own line is left.
	family.Stacks = nil
	_, err = f.s.groups.Save(family)
	testutil.OK(t, err)

	// None is no access, and every stack is a role.
	if w := f.post(accessPage, accessForm(sam), &f.owner); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body)
	}
	if got := f.person(t, "sam"); got.Role != 0 || len(got.Lines) != 0 {
		t.Errorf("%+v", got)
	}
}

func TestLinesThatAreRefusedChangeNothing(t *testing.T) {
	t.Parallel()
	f := newHeldFixture(t)
	f.held(t, "sam", stackLine(f.mine, auth.LevelView))
	sam := f.person(t, "sam")
	uneven := accessForm(sam, "all view")
	uneven.Add("target", "all")
	for name, c := range map[string]struct {
		form url.Values
		want int
	}{
		"no such stack":   {accessForm(sam, "stack:local/nothing view"), http.StatusBadRequest},
		"no such group":   {accessForm(sam, "group:nothing view"), http.StatusBadRequest},
		"no such target":  {accessForm(sam, "everything view"), http.StatusBadRequest},
		"no such level":   {accessForm(sam, "all owner"), http.StatusBadRequest},
		"a level kept":    {accessForm(sam, "all propose"), http.StatusBadRequest},
		"one level short": {uneven, http.StatusBadRequest},
		"nobody":          {url.Values{"handle": {"sso:nobody"}}, http.StatusNotFound},
	} {
		w := f.post(accessPage, c.form, &f.owner)
		if w.Code != c.want {
			t.Errorf("%s: %d, want %d", name, w.Code, c.want)
		}
	}
	if got := f.person(t, "sam").Lines; len(got) != 1 || got[0].Level != auth.LevelView {
		t.Errorf("%+v", got)
	}
}

// Only an owner's browser session opens the page or changes anything on it, and
// a stack tells nobody else who reaches it.
func TestOnlyAnOwnerSeesAndGivesLines(t *testing.T) {
	t.Parallel()
	f := newHeldFixture(t)
	held := f.held(t, "sam", stackLine(f.mine, auth.LevelDeploy))
	all := f.held(t, "maya", auth.Line{All: true, Level: auth.LevelDeploy})
	sam := f.person(t, "sam")
	address := accessPage + "?handle=" + url.QueryEscape(sam.Handle)
	for name, as := range map[string]*principal{"held": &held, "deployer": &all} {
		if code := f.get(address, as).Code; code != http.StatusForbidden {
			t.Errorf("%s opens it: %d", name, code)
		}
		if code := f.post(accessPage, accessForm(sam, "all deploy"), as).Code; code != http.StatusForbidden {
			t.Errorf("%s changes it: %d", name, code)
		}
		if w := f.get("/stacks/local/"+heldMine, as); w.Code != http.StatusOK || strings.Contains(w.Body.String(), "stack-access") || strings.Contains(w.Body.String(), "maya") != (name == "deployer") {
			t.Errorf("%s: a stack's page: %d", name, w.Code)
		}
	}
	if w := f.get(address, nil); w.Code == http.StatusOK {
		t.Error("opens without a sign-in")
	}
	r := fixtureRequest(http.MethodPost, accessPage, accessForm(sam, "all deploy").Encode())
	r.AddCookie(f.owner.cookie) // without its CSRF token
	if code := f.do(r, nil).Code; code != http.StatusForbidden {
		t.Error("without a CSRF token:", code)
	}
	if got := f.person(t, "sam").Lines; len(got) != 1 {
		t.Errorf("%+v", got)
	}
}
