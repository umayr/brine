package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/store"
)

var webMade = time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC)

// limitedRig is a Brine with the stacks web and db, and every kind of route.
type limitedRig struct {
	*peopleRig
	stacks map[string]time.Time
}

func newLimitedRig(t *testing.T) *limitedRig {
	t.Helper()
	rig := &limitedRig{newPeopleRig(t), map[string]time.Time{"web": webMade, "db": webMade}}
	routes := chi.NewRouter()
	var limited []string
	for route := range limitedRoutes {
		limited = append(limited, route)
	}
	for _, route := range slices.Concat(proposalRoutes, limited, keys(proposeRoutes)) {
		method, pattern, _ := strings.Cut(route, " ")
		routes.MethodFunc(method, pattern, func(http.ResponseWriter, *http.Request) {})
	}
	rig.a.SetRoutes(routes)
	if err := rig.a.EnableLimitedTokens(rig.dir); err != nil {
		t.Fatal(err)
	}
	rig.a.SetStacks(func(host, name string) (store.StackID, time.Time, error) {
		if host != "local" {
			name += "-on-" + host
		}
		made, ok := rig.stacks[name]
		if !ok {
			return "", made, errors.New("no such stack")
		}
		return store.StackID(name), made, nil
	})
	return rig
}

func (rig *limitedRig) limit(name string, l Limit) (secret string, err error) {
	err = errors.New("not run")
	rig.serve(rig.request(http.MethodPost, "/settings/tokens"), func(r *http.Request) {
		secret, err = rig.a.CreateLimitedToken(r, rig.password, name, l, time.Hour)
	})
	return secret, err
}

func (rig *limitedRig) must(name string, l Limit) string {
	rig.t.Helper()
	secret, err := rig.limit(name, l)
	if err != nil {
		rig.t.Fatal(err)
	}
	return secret
}

func (rig *limitedRig) file() string {
	rig.t.Helper()
	b, err := os.ReadFile(filepath.Join(rig.dir, limitedFile))
	if err != nil {
		rig.t.Fatal(err)
	}
	return string(b)
}

// try sends one request with the token and answers its status.
func (rig *limitedRig) try(token, route, stack string) int {
	method, pattern, _ := strings.Cut(route, " ")
	r := httptest.NewRequest(method, strings.NewReplacer("{host}", "local", "{name}", stack, "{id}", "abc", "{filename}", "compose.pkl").Replace(pattern), nil)
	r.Header.Set("Accept", "application/json")
	r.Header.Set("Authorization", "Bearer "+token)
	return rig.serve(r, nil)
}

func onWeb(right Right) Limit {
	return Limit{Right: right, Stacks: []BoundStack{{Name: "web", Made: webMade}}}
}

func TestALimitedTokenReachesItsRightsOfItsStacksOnly(t *testing.T) {
	t.Parallel()
	rig := newLimitedRig(t)
	for right := RightRead; right <= RightDeploy; right++ {
		bound, all := rig.must(right.String(), onWeb(right)), rig.must(right.String()+"-all", Limit{Right: right, All: true})
		for _, route := range slices.Concat(proposalRoutes, keys(proposeRoutes)) {
			if _, listed := limitedRoutes[route]; listed {
				continue
			}
			for _, token := range []string{bound, all} {
				if code := rig.try(token, route, "web"); code != http.StatusForbidden {
					t.Errorf("%s reaches %s: %d", right, route, code)
				}
			}
		}
		for route, need := range limitedRoutes {
			want := http.StatusOK
			if right < need {
				want = http.StatusForbidden
			}
			for _, token := range []string{bound, all} {
				if code := rig.try(token, route, "web"); code != want {
					t.Errorf("%s of %s: %d, want %d", right, route, code, want)
				}
			}
			if !strings.Contains(route, "{name}") {
				continue
			}
			// A stack that is not the token's and one that is not there are the
			// same, whatever the token may do.
			if code := rig.try(bound, strings.Replace(route, "{host}", "edge", 1), "web"); code != http.StatusNotFound {
				t.Errorf("%s of %s for the name on another host: %d", right, route, code)
			}
			for _, stack := range []string{"db", "absent"} {
				if code := rig.try(bound, route, stack); code != http.StatusNotFound {
					t.Errorf("%s of %s for %s: %d", right, route, stack, code)
				}
			}
		}
	}
}

func TestALimitedTokenStaysWithItsStackNotItsName(t *testing.T) {
	t.Parallel()
	rig := newLimitedRig(t)
	token := rig.must("ci", onWeb(RightDeploy))
	rig.stacks["web"] = webMade.Add(time.Nanosecond)
	if code := rig.try(token, "GET /api/stacks/{host}/{name}/plan", "web"); code != http.StatusNotFound {
		t.Error("a later stack of the name:", code)
	}
	rig.stacks["web"] = webMade
	rig.a.SetStacks(nil)
	if code := rig.try(token, "GET /api/stacks/{host}/{name}/plan", "web"); code != http.StatusNotFound {
		t.Error("without knowing when it was made:", code)
	}
}

func TestLimitedTokenIsKeptAsAHashAndNamedOnce(t *testing.T) {
	t.Parallel()
	rig := newLimitedRig(t)
	token := rig.must("ci", onWeb(RightPlan))
	if doc := rig.file(); strings.Contains(doc, strings.TrimPrefix(token, TokenPrefix)) {
		t.Fatal("the token itself is stored")
	}
	var who string
	var role Role
	rig.bearerOn(token, "/api/stacks", func(r *http.Request) { who, role = rig.a.User(r), RoleOf(r) })
	if who != "token:ci" || role != RoleDeployer {
		t.Fatal(who, role)
	}
	// The audit log knows a token by its name, whichever kind it is.
	if _, err := rig.limit("ci", onWeb(RightRead)); !errors.Is(err, ErrTokenInput) {
		t.Error("a second token of the name:", err)
	}
	if _, err := rig.create("ci", RoleViewer, time.Hour); !errors.Is(err, ErrTokenInput) {
		t.Error("a personal token of the name:", err)
	}
	if _, err := rig.create("mine", RoleViewer, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.limit("mine", onWeb(RightRead)); !errors.Is(err, ErrTokenInput) {
		t.Error("the name of a personal token:", err)
	}
	many := make([]BoundStack, maxBoundStacks+1)
	for i := range many {
		many[i] = BoundStack{Name: "web" + strings.Repeat("x", i), Made: webMade}
	}
	for name, l := range map[string]Limit{
		"no right":      {All: true},
		"unknown right": {Right: RightDeploy + 1, All: true},
		"no stack":      {Right: RightRead},
		"all and some":  {Right: RightRead, All: true, Stacks: []BoundStack{{Name: "web", Made: webMade}}},
		"no date":       {Right: RightRead, Stacks: []BoundStack{{Name: "web"}}},
		"twice":         {Right: RightRead, Stacks: []BoundStack{{Name: "web", Made: webMade}, {Name: "web", Made: webMade}}},
		"too many":      {Right: RightRead, Stacks: many},
	} {
		if _, err := rig.limit("bad", l); !errors.Is(err, ErrLimit) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// No token makes one, whatever it may do.
	r := httptest.NewRequest(http.MethodPost, "/settings/tokens", nil)
	r.Header.Set("Authorization", "Bearer "+rig.apiToken)
	rig.serve(r, func(r *http.Request) {
		if _, err := rig.a.CreateLimitedToken(r, rig.password, "x", onWeb(RightRead), time.Hour); !errors.Is(err, ErrCredentialSession) {
			t.Error("a token made a token:", err)
		}
		if err := rig.a.SetTokenDays(r, 5); !errors.Is(err, ErrCredentialSession) {
			t.Error("a token chose the default end:", err)
		}
	})
}

func (rig *peopleRig) bearerOn(token, path string, do func(*http.Request)) int {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.Header.Set("Authorization", "Bearer "+token)
	return rig.serve(r, do)
}

func TestLimitedTokenEndsAndIsRevokedAtOnce(t *testing.T) {
	t.Parallel()
	rig := newLimitedRig(t)
	token := rig.must("ci", onWeb(RightRead))
	started, ended := make(chan struct{}), make(chan error, 1)
	go rig.bearerOn(token, "/api/stacks", func(r *http.Request) {
		close(started)
		select {
		case <-r.Context().Done():
			ended <- context.Cause(r.Context())
		case <-time.After(10 * time.Second):
			ended <- nil
		}
	})
	<-started
	listed, err := rig.tokens()
	if err != nil || len(listed) != 1 || listed[0].Limit == nil || listed[0].Limit.Right != RightRead {
		t.Fatal(listed, err)
	}
	rig.serve(rig.request(http.MethodPost, "/settings/tokens/revoke"), func(r *http.Request) { err = rig.a.RevokeToken(r, listed[0].ID) })
	if err != nil {
		t.Fatal(err)
	}
	if err := <-ended; !errors.Is(err, context.Canceled) {
		t.Error("open after it was revoked:", err)
	}
	if code := rig.try(token, "GET /api/stacks", ""); code != http.StatusUnauthorized {
		t.Error("a revoked token:", code)
	}

	token = rig.must("ci", onWeb(RightRead))
	now := time.Now()
	rig.a.now = func() time.Time { return now.Add(2 * time.Hour) }
	if code := rig.try(token, "GET /api/stacks", ""); code != http.StatusUnauthorized {
		t.Error("an ended token:", code)
	}
}

func TestLastUseIsKeptByTheHour(t *testing.T) {
	t.Parallel()
	rig := newLimitedRig(t)
	token := rig.must("ci", onWeb(RightRead))
	now := time.Now().UTC().Truncate(time.Hour).Add(10 * time.Minute)
	rig.a.now = func() time.Time { return now }
	used := func() time.Time {
		t.Helper()
		tokens, err := rig.tokens()
		if err != nil || len(tokens) != 1 {
			t.Fatal(tokens, err)
		}
		return tokens[0].Used
	}
	if !used().IsZero() {
		t.Fatal("used before it was")
	}
	rig.try(token, "GET /api/stacks", "")
	if got := used(); !got.Equal(now.Truncate(time.Hour)) {
		t.Fatal(got)
	}
	before := rig.file()
	now = now.Add(40 * time.Minute)
	rig.try(token, "GET /api/stacks", "")
	if rig.file() != before {
		t.Error("written twice in an hour")
	}
	if err := rig.a.EnableLimitedTokens(rig.dir); err != nil || used().IsZero() {
		t.Error("forgotten at a restart:", err)
	}
}

func TestDefaultTokenDays(t *testing.T) {
	t.Parallel()
	rig := newLimitedRig(t)
	set := func(days int) (err error) {
		rig.serve(rig.request(http.MethodPost, "/settings/tokens"), func(r *http.Request) { err = rig.a.SetTokenDays(r, days) })
		return err
	}
	if got := rig.a.TokenDays(); got != 90 {
		t.Fatal(got)
	}
	for _, days := range []int{0, -1, 366} {
		if err := set(days); !errors.Is(err, ErrTokenDays) {
			t.Error(days, err)
		}
	}
	if err := set(30); err != nil || rig.a.TokenDays() != 30 {
		t.Fatal(err, rig.a.TokenDays())
	}
}

// A Brine of v0.38.0 refuses the whole of people.json over one field it does not
// know, so that file has to stay exactly what it was: a limited token is in no
// file such a Brine reads.
func TestLimitedTokensLeavePeopleJSONAlone(t *testing.T) {
	t.Parallel()
	rig := newLimitedRig(t)
	personal, err := rig.create("mine", RoleOwner, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	before := rig.document()
	limited := rig.must("ci", onWeb(RightDeploy))
	rig.try(limited, "GET /api/stacks", "")
	if rig.document() != before {
		t.Fatal("people.json was written")
	}
	if _, err := parsePeopleV0380([]byte(before)); err != nil {
		t.Fatal("v0.38.0 cannot read people.json:", err)
	}
	// What it does not know in people.json costs it every token.
	if _, err := parsePeopleV0380([]byte(strings.Replace(before, `"name": "mine"`, `"limit": {}, "name": "mine"`, 1))); err == nil {
		t.Fatal("the copy of the old parser accepts an unknown field")
	}
	// Such a Brine loads people.json only.
	old := newPeopleRig(t)
	if err := os.WriteFile(filepath.Join(old.dir, peopleFile), []byte(before), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(old.dir, limitedFile), []byte(rig.file()), 0600); err != nil {
		t.Fatal(err)
	}
	if err := old.a.EnablePeople(old.dir); err != nil {
		t.Fatal(err)
	}
	if code := old.bearer(personal, nil); code != http.StatusOK {
		t.Error("the personal token was lost:", code)
	}
	if code := old.bearer(limited, nil); code != http.StatusUnauthorized {
		t.Error("the limited token was accepted:", code)
	}
}

func TestDamagedLimitedDocument(t *testing.T) {
	t.Parallel()
	for name, damage := range map[string]func(path, good string) error{
		"not JSON": func(p, _ string) error { return os.WriteFile(p, []byte("{"), 0600) },
		"unknown field": func(p, good string) error {
			return os.WriteFile(p, []byte(strings.Replace(good, `"right"`, `"groups": [], "right"`, 1)), 0600)
		},
		"unknown right": func(p, good string) error {
			return os.WriteFile(p, []byte(strings.Replace(good, `"read"`, `"root"`, 1)), 0600)
		},
		"no stack": func(p, good string) error {
			return os.WriteFile(p, []byte(strings.Replace(good, `"name": "web"`, `"name": ""`, 1)), 0600)
		},
		"readable by others": func(p, _ string) error { return os.Chmod(p, 0644) },
	} {
		t.Run(name, func(t *testing.T) {
			rig := newLimitedRig(t)
			token := rig.must("ci", onWeb(RightRead))
			personal, err := rig.create("mine", RoleViewer, time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			if err := damage(filepath.Join(rig.dir, limitedFile), rig.file()); err != nil {
				t.Fatal(err)
			}
			before := rig.file()
			// Changed under a running Brine, it is not written over.
			if _, err := rig.limit("more", onWeb(RightRead)); !errors.Is(err, ErrLimitedUnavailable) || !rig.a.LimitedUnreadable() && name != "readable by others" {
				t.Error("written over a changed document:", err)
			}
			if err := rig.a.EnableLimitedTokens(rig.dir); !errors.Is(err, ErrLimitedUnavailable) || !rig.a.LimitedUnreadable() {
				t.Error(err)
			}
			if code := rig.try(token, "GET /api/stacks", ""); code != http.StatusUnauthorized {
				t.Error("accepted from a damaged document:", code)
			}
			if code := rig.bearer(personal, nil); code != http.StatusOK {
				t.Error("a personal token stopped:", code)
			}
			if rig.file() != before {
				t.Error("a damaged document was rewritten")
			}
		})
	}
	// Whose a limited token is, is known from people.json.
	rig := newLimitedRig(t)
	token := rig.must("ci", onWeb(RightRead))
	if err := os.WriteFile(filepath.Join(rig.dir, peopleFile), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := rig.a.EnablePeople(rig.dir); err == nil {
		t.Fatal("read")
	}
	if code := rig.try(token, "GET /api/stacks", ""); code != http.StatusUnauthorized {
		t.Error("accepted without people.json:", code)
	}
}

// A limited token never does more than the person who made it may do now.
func TestALimitedTokenFollowsItsMaker(t *testing.T) {
	rig := newSSORig(t)
	if err := rig.a.EnableLimitedTokens(rig.dir); err != nil {
		t.Fatal(err)
	}
	owner := rig.browser()
	owner.signIn()
	bob := rig.bob()
	var token string
	create := func(name string, right Right) (err error) {
		bob.b.run(http.MethodPost, "/settings/tokens", func(r *http.Request) {
			token, err = rig.a.CreateLimitedToken(r, "", name, Limit{Right: right, All: true}, time.Hour)
		})
		return err
	}
	if err := create("bobs", RightDeploy); err != nil {
		t.Fatal(err)
	}
	may := func() (right Right) {
		info, _, _, ok := rig.a.limitedToken(token)
		if !ok {
			return 0
		}
		return info.limit.Right
	}
	if got := may(); got != RightDeploy {
		t.Fatal(got)
	}
	rig.p.UserInfo["groups"] = []string{"viewers"}
	bob.b.signIn()
	if got := may(); got != RightRead {
		t.Error("after the role was lowered:", got)
	}
	if err := create("more", RightPlan); !errors.Is(err, ErrTokenInput) {
		t.Error("a viewer made a token that plans:", err)
	}
	if err := rig.change(owner, DisablePerson, 0, ""); err != nil {
		t.Fatal(err)
	}
	if got := may(); got != 0 {
		t.Error("the token of a disabled person:", got)
	}
}
