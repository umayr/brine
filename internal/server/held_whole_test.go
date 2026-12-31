package server

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// With a line for all stacks a person is exactly as someone with the role of its
// level. Where the provider's groups give roles it stays a line, so the two can
// be asked side by side.
func TestALineForAllStacksIsItsRole(t *testing.T) {
	f := heldFixtureOf(t, auth.OIDCConfig{OwnerGroup: "owners", DeployerGroup: "deployers", ViewerGroup: "viewers"})
	signIn := func(name, group string) principal {
		t.Helper()
		p, w := f.sso(t, "sub-"+name, name, group)
		if p.cookie == nil {
			t.Fatal(name, "cannot sign in:", w.Code, w.Body)
		}
		return p
	}
	lined := func(name string, lines ...auth.Line) principal {
		t.Helper()
		// Listed by a first sign-in with a group, then in none.
		f.sso(t, "sub-"+name, name, "viewers")
		f.sso(t, "sub-"+name, name, "")
		f.give(t, name, lines...)
		return signIn(name, "")
	}
	get := func(p principal, name, path string) (int, string) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		w := f.do(f.as(p, true, http.MethodGet, path).WithContext(ctx), &principal{cookie: p.cookie})
		body := scriptNonce.ReplaceAllString(w.Body.String(), "")
		return w.Code, strings.NewReplacer(p.csrf, "CSRF", name, "NAME").Replace(body)
	}
	for _, c := range []struct {
		level auth.Level
		group string
	}{{auth.LevelView, "viewers"}, {auth.LevelDeploy, "deployers"}} {
		byRole := signIn("vic"+c.group, c.group)
		byLine := lined("una"+c.group, auth.Line{All: true, Level: c.level})
		for _, route := range walkRoutes(t, f.s) {
			method, pattern, _ := strings.Cut(route, " ")
			path := heldPath(pattern, heldMine)
			if route == "POST /logout" || f.admits(fixtureRequest(method, path, "")) {
				continue
			}
			want := f.admits(f.as(byRole, true, method, path))
			if got := f.admits(f.as(byLine, true, method, path)); got != want {
				t.Errorf("%s, %s: a line reaches %v, the role %v", c.group, route, got, want)
			}
			if method != http.MethodGet || !want {
				continue
			}
			code, body := get(byRole, "vic"+c.group, path)
			gotCode, got := get(byLine, "una"+c.group, path)
			if gotCode != code || got != body {
				at := 0
				for at < min(len(got), len(body)) && got[at] == body[at] {
					at++
				}
				t.Errorf("%s, %s: a line gets %d …%.120s, the role %d …%.120s", c.group, route, gotCode, got[max(0, at-60):], code, body[max(0, at-60):])
			}
		}
	}

	// A line for one stack raises it there and nowhere else.
	raised := lined("rae", auth.Line{All: true, Level: auth.LevelView}, stackLine(f.mine, auth.LevelDeploy))
	viewer, deployer := signIn("role-v", "viewers"), signIn("role-d", "deployers")
	for _, route := range walkRoutes(t, f.s) {
		method, pattern, _ := strings.Cut(route, " ")
		for _, stack := range []string{heldMine, heldOther} {
			path := heldPath(pattern, stack)
			like := viewer
			if strings.Contains(pattern, "{host}/{name}") && stack == heldMine {
				like = deployer
			}
			if f.admits(fixtureRequest(method, path, "")) {
				continue
			}
			want := f.admits(f.as(like, true, method, path))
			if got := f.admits(f.as(raised, true, method, path)); got != want {
				t.Errorf("raised, %s of %s: reached %v, want %v", route, stack, got, want)
			}
		}
	}
}

// Saving only a line for all stacks is giving its role: a viewer saved as they
// were keeps their sessions, and nothing of them is stored as lines.
func TestALineForAllStacksIsStoredAsItsRole(t *testing.T) {
	f := newHeldFixture(t)
	p := f.held(t, "una", auth.Line{All: true, Level: auth.LevelView})
	f.give(t, "una", auth.Line{All: true, Level: auth.LevelView})
	if got := f.status(p, "/stacks"); got != http.StatusOK {
		t.Error("saved unchanged, the session ended:", got)
	}
	people, err := f.authn.People()
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(people, func(one auth.Person) bool { return one.Subject == "sub-una" })
	if people[at].Role != auth.RoleViewer || len(people[at].Lines) != 0 {
		t.Errorf("stored as role %v and lines %v", people[at].Role, people[at].Lines)
	}
}

// A line for one stack raises a person's tokens, and the work they left to wait,
// on that stack alone.
func TestARaisedPersonsTokensAndWaitingWork(t *testing.T) {
	f := newHeldFixture(t)
	dir := filepath.Join(backupTestRoot(t), "tokens")
	testutil.OK(t, os.Mkdir(dir, 0o700))
	testutil.OK(t, f.authn.EnableLimitedTokens(dir))
	p := f.held(t, "rae", auth.Line{All: true, Level: auth.LevelView}, stackLine(f.mine, auth.LevelDeploy))
	var tokens []string
	var grant auth.Grant
	f.asPerson(p, "/settings/tokens", url.Values{}, func(r *http.Request) {
		secret, err := f.authn.CreateToken(r, "", "role", auth.RoleDeployer, time.Hour)
		testutil.OK(t, err)
		tokens = append(tokens, secret)
	})
	f.asPerson(p, "/settings/tokens", url.Values{}, func(r *http.Request) {
		secret, err := f.authn.CreateLimitedToken(r, "", "limited", auth.Limit{Right: auth.RightDeploy, All: true}, 24*time.Hour)
		testutil.OK(t, err)
		tokens = append(tokens, secret)
	})
	for i, token := range tokens {
		admits := func(method, stack, rest string) bool {
			return f.admits(withToken(token, method, "/api/stacks/local/"+stack+rest))
		}
		if !admits(http.MethodPost, heldMine, "/plan") || admits(http.MethodPost, heldOther, "/plan") || !admits(http.MethodGet, heldOther, "/containers") {
			t.Errorf("token %d: deploys mine %v, the other %v, views it %v", i, admits(http.MethodPost, heldMine, "/plan"), admits(http.MethodPost, heldOther, "/plan"), admits(http.MethodGet, heldOther, "/containers"))
		}
	}
	r := f.as(p, true, http.MethodPost, "/web/stacks/local/"+heldMine+"/host/apply")
	f.authn.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		grant, _ = f.authn.Grant(r.Context())
	})).ServeHTTP(discard{}, r)
	for st, want := range map[*store.Stack]bool{f.mine: true, f.other: false} {
		if _, got := f.authn.Resume(context.Background(), grant, st.ID, st.CreatedAt); got != want {
			t.Errorf("waiting work on %s resumes: %v", st.Name, got)
		}
	}
}
