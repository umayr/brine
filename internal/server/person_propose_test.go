//go:build linux || darwin

package server

import (
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/auth/oidctest"
	"github.com/umayr/brine/internal/drafts"
	"github.com/umayr/brine/internal/groups"
	"github.com/umayr/brine/internal/history"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/switches"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

// levelRig is a proposeRig where people sign in through a provider and have the
// lines the owner gives them. The switch for agents is off, as it starts.
type levelRig struct {
	*proposeRig
	people *heldFixture
}

func newLevelRig(t *testing.T) *levelRig {
	t.Helper()
	provider := oidctest.New(t)
	rig := newProposeRigWith(t, func(f *classFixture) {
		secret := filepath.Join(t.TempDir(), "client-secret")
		testutil.Write(t, secret, oidctest.ClientSecret)
		testutil.OK(t, f.authn.EnableLimitedTokens(f.s.Config.DataDir))
		testutil.OK(t, f.authn.EnableOIDC(auth.OIDCConfig{PublicURL: "http://127.0.0.1:8080", Issuer: provider.URL, ClientID: oidctest.ClientID, ClientSecretFile: secret}))
	})
	return &levelRig{rig, &heldFixture{ssoServer: &ssoServer{rig.classFixture, provider}, stacks: rig.stacks}}
}

func (rig *levelRig) lineOn(stack string, level auth.Level) auth.Line {
	rig.t.Helper()
	st, err := rig.stacks.Get(store.StackID(stack))
	testutil.OK(rig.t, err)
	return stackLine(st, level)
}

// with signs name in with that level on the stack.
func (rig *levelRig) with(name, stack string, level auth.Level) principal {
	rig.t.Helper()
	// The page the sign-in reads must be of the server there is now.
	rig.people.classFixture = rig.classFixture
	return rig.people.held(rig.t, name, rig.lineOn(stack, level))
}

// base is what a page opened now sends as the files it was filled from.
func (rig *levelRig) base(stack string) string {
	rig.t.Helper()
	source, err := rig.s.agents.PersonSource(rig.t.Context(), store.StackID(stack))
	testutil.OK(rig.t, err)
	return source.Digest
}

func (rig *levelRig) form(stack, note string, files map[string]string) url.Values {
	form := url.Values{"base": {rig.base(stack)}, "note": {note}}
	for name, text := range files {
		form.Set("file:"+name, text)
	}
	return form
}

func (rig *levelRig) proposes(p principal, stack, action string, form url.Values) *httptest.ResponseRecorder {
	rig.t.Helper()
	path := "/web/stacks/local/" + stack + "/propose"
	if action != "" {
		path += "/" + action
	}
	return rig.send(rig.post(p, path, form))
}

// proposed is a proposal that is kept.
func (rig *levelRig) proposed(p principal, note, image string) drafts.Draft {
	rig.t.Helper()
	w := rig.proposes(p, "app", "", rig.form("app", note, map[string]string{"compose.pkl": proposeRecipe(image)}))
	if w.Code != 200 || w.Header().Get("HX-Redirect") != "/stacks/local/app?tab=compose" {
		rig.t.Fatal("not proposed:", w.Code, w.Body)
	}
	for _, d := range rig.open() {
		if d.Note == note {
			return d
		}
	}
	rig.t.Fatal("no draft")
	return drafts.Draft{}
}

func (rig *levelRig) open() []drafts.Draft {
	rig.t.Helper()
	live, _, err := rig.s.agents.Drafts.List()
	testutil.OK(rig.t, err)
	return live
}

func (rig *levelRig) read(p principal, path string) (int, string) {
	rig.t.Helper()
	w := rig.send(rig.as(p, false, http.MethodGet, path))
	return w.Code, html.UnescapeString(w.Body.String())
}

func (rig *levelRig) accept(id string) *httptest.ResponseRecorder {
	rig.t.Helper()
	return rig.page("POST", "/drafts/"+id+"/accept", rig.accepting(id))
}

func TestAPersonsProposalIsAcceptedByAnOwner(t *testing.T) {
	t.Parallel()
	rig := newLevelRig(t)
	ola := rig.with("ola", "app", auth.LevelPropose)
	was := rig.source("app", "compose.pkl")

	_, page := rig.read(ola, "/stacks/local/app?tab=compose")
	for _, want := range []string{`id="propose-form"`, `id="propose-save"`, `name="file:compose.pkl"`, `value="` + rig.base("app") + `"`} {
		if !strings.Contains(page, want) {
			t.Error("the Compose tab lacks", want)
		}
	}
	if strings.Contains(page, "propose-state") || strings.Contains(page, "compose-validate") {
		t.Error("a state without a proposal, or the check of the saved files")
	}

	d := rig.proposed(ola, "a newer one", `"example.test/web:2"`)
	if handle, ok := d.Person(); !ok || handle != "sso:ola" || d.Maker != "sso:ola" || len(d.Files) != 1 {
		t.Fatalf("kept as %+v", d)
	}
	if rig.source("app", "compose.pkl") != was {
		t.Fatal("proposing saved the file")
	}
	_, page = rig.read(ola, "/stacks/local/app?tab=compose")
	for _, want := range []string{`data-propose-word>Waiting<`, "example.test/web:2", `id="propose-withdraw"`, "data-drafted"} {
		if !strings.Contains(page, want) {
			t.Error("their proposal lacks", want)
		}
	}

	// The owner's pages, as for an agent's draft, with their name.
	if _, page = rig.read(rig.owner, "/attention"); !strings.Contains(page, "Saved by ola.") || !strings.Contains(page, "/drafts/"+d.ID) {
		t.Error("Needs attention does not name it")
	}
	if _, page = rig.read(rig.owner, "/stacks/local/app"); !strings.Contains(page, `id="stack-drafts"`) || !strings.Contains(page, "saved by ola") {
		t.Error("the stack does not name it")
	}
	_, page = rig.read(rig.owner, "/drafts/"+d.ID)
	for _, want := range []string{"Saved by ola", "<figcaption>Note</figcaption>", "a newer one", `form="draft-accept"`, `>+ services { ["web"] { image = "example.test/web:2" } }<`, `>- services { ["web"] { image = read("env:DILL_VAR_IMAGE") } }<`} {
		if !strings.Contains(page, want) {
			t.Error("the review lacks", want)
		}
	}
	if w := rig.accept(d.ID); w.Code != 303 {
		t.Fatal(w.Code, w.Body)
	}
	if rig.source("app", "compose.pkl") != proposeRecipe(`"example.test/web:2"`) {
		t.Fatal("not saved")
	}
	st, err := rig.stacks.Get("app")
	testutil.OK(t, err)
	versions, err := rig.s.versions.List(t.Context(), st, 0, -1)
	testutil.OK(t, err)
	if v := versions[0]; v.How != history.Proposed || v.By != "sso:ola" || v.AcceptedBy != auth.LocalOwner {
		t.Fatalf("the version: %+v", v)
	}
	if _, page = rig.read(rig.owner, "/web/stacks/local/app/host/history"); !strings.Contains(page, "A proposal, accepted") || !strings.Contains(page, "ola, accepted by admin") {
		t.Error("History does not say whose it was and who accepted it", page)
	}
	if by, err := rig.stacks.Changers("app"); err != nil || !slices.Equal(by, []string{auth.LocalOwner, "sso:ola"}) {
		t.Fatal("authors:", by, err)
	}
	// Nothing deploys it on its own, and accepting sent nothing.
	if _, page = rig.read(rig.owner, "/stacks/local/app"); !strings.Contains(page, `id="stack-proposed-source"`) || strings.Contains(page, "An agent wrote") {
		t.Error("the stack does not hold it as a proposal")
	}
	if n := rig.host.sent; len(n) != 0 || rig.host.syntheticHost.sent() != 0 {
		t.Fatal("something was sent to the host")
	}
	log, err := rig.s.audit.Read("", 0, 100)
	testutil.OK(t, err)
	said := map[string]string{}
	for _, e := range log.Entries {
		if strings.HasPrefix(e.Action, "draft.") {
			said[e.Action] = e.Actor + " " + e.Stack + " " + e.Author
		}
	}
	if _, page = rig.read(rig.owner, "/settings/audit"); !strings.Contains(page, "<dt>Author</dt><dd><bdi>sso:ola</bdi>") {
		t.Error("the audit page does not say whose it was")
	}
	if said["draft.propose"] != "sso:ola app " || said["draft.accept"] != "admin app sso:ola" {
		t.Fatalf("the log: %q", said)
	}
}

func TestEachPersonHasOneDraftOfTheirOwn(t *testing.T) {
	t.Parallel()
	rig := newLevelRig(t)
	ola := rig.with("ola", "app", auth.LevelPropose)
	pia := rig.with("pia", "app", auth.LevelPropose)
	first := rig.proposed(ola, "first of ola", `"example.test/web:2"`)
	again := rig.proposed(ola, "second of ola", `"example.test/web:3"`)
	if again.ID != first.ID || len(rig.open()) != 1 {
		t.Fatal("proposing again did not replace", len(rig.open()))
	}
	other := rig.proposed(pia, "only of pia", `"example.test/web:4"`)
	for who, c := range map[string]struct {
		p            principal
		their, other drafts.Draft
		not          []string
	}{
		"ola": {ola, again, other, []string{"only of pia", "example.test/web:4"}},
		"pia": {pia, other, again, []string{"second of ola", "example.test/web:3"}},
	} {
		_, page := rig.read(c.p, "/stacks/local/app?tab=compose")
		for _, text := range append(c.not, c.other.ID) {
			if strings.Contains(page, text) {
				t.Errorf("%s is shown %q of the other", who, text)
			}
		}
		if !strings.Contains(page, c.their.Note) {
			t.Error(who, "is not shown theirs")
		}
		for _, id := range []string{c.their.ID, c.other.ID} {
			if code, _ := rig.read(c.p, "/drafts/"+id); code != http.StatusForbidden {
				t.Error(who, "opens a review:", code)
			}
			for _, action := range []string{"accept", "discard", "review"} {
				if w := rig.send(rig.post(c.p, "/drafts/"+id+"/"+action, rig.accepting(id))); w.Code != http.StatusForbidden {
					t.Error(who, action, w.Code)
				}
			}
		}
		if _, page = rig.read(c.p, "/attention"); strings.Contains(page, "/drafts/") {
			t.Error(who, "is told of drafts to review")
		}
	}
	// Taking back removes only theirs.
	if w := rig.proposes(pia, "app", "withdraw", nil); w.Header().Get("HX-Redirect") == "" {
		t.Fatal(w.Code, w.Body)
	}
	if open := rig.open(); len(open) != 1 || open[0].ID != again.ID {
		t.Fatal("left:", open)
	}
	if w := rig.proposes(pia, "app", "withdraw", nil); !strings.Contains(w.Body.String(), "nothing to take back") {
		t.Fatal(w.Code, w.Body)
	}
	other = rig.proposed(pia, "pia again", `"example.test/web:5"`)
	// One accepted, the other is outdated.
	if w := rig.accept(again.ID); w.Code != 303 {
		t.Fatal(w.Code, w.Body)
	}
	if _, page := rig.read(pia, "/stacks/local/app?tab=compose"); !strings.Contains(page, `data-propose-word>Outdated<`) {
		t.Error("it is not said to be outdated")
	}
	if _, page := rig.read(rig.owner, "/drafts/"+other.ID); !strings.Contains(page, "changed since this was proposed") || !strings.Contains(page, "Have them propose it again") || strings.Contains(page, "/accept") {
		t.Error("the review offers it, or speaks of an agent")
	}
	if w := rig.accept(other.ID); w.Code != 409 {
		t.Fatal(w.Code)
	}
}

func TestAnOutdatedProposalIsShownAgainstTheFilesNow(t *testing.T) {
	t.Parallel()
	rig := newLevelRig(t)
	ola := rig.with("ola", "app", auth.LevelPropose)
	d := rig.proposed(ola, "newer", `"example.test/web:2"`)
	before := rig.base("app")
	const tab = "/stacks/local/app?tab=compose"
	if _, page := rig.read(ola, tab); strings.Contains(page, "propose-since") {
		t.Fatal("said to have changed")
	}
	write := func(name, text string) {
		t.Helper()
		testutil.OK(t, rig.stacks.WriteFile("app", name, text))
	}
	write("compose.pkl", rig.source("app", "compose.pkl")+"// the owner's\n")
	// The page from before the change sends what would take the line out.
	old := url.Values{"base": {before}, "file:compose.pkl": {proposeRecipe(`"example.test/web:2"`)}}
	if w := rig.proposes(ola, "app", "", old); !strings.Contains(html.UnescapeString(w.Body.String()), "changed since you opened them") || w.Header().Get("HX-Redirect") != "" {
		t.Fatal(w.Code, w.Body)
	}
	_, page := rig.read(ola, tab)
	for _, want := range []string{`data-propose-word>Outdated<`, `id="propose-since"`, "The stack's files changed since you proposed.", `>- // the owner's<`, `value="` + rig.base("app") + `"`} {
		if !strings.Contains(page, want) {
			t.Error("the tab lacks", want)
		}
	}
	if d.Base == rig.base("app") || strings.Index(page, `id="propose-since"`) > strings.Index(page, `id="propose-form"`) {
		t.Error("not above the editor")
	}

	// Where not all of the difference can be shown, the page keeps the base of
	// the proposal, which is refused.
	testutil.OK(t, rig.s.agents.Drafts.Discard(d.ID))
	w := rig.proposes(ola, "app", "", rig.form("app", "with a file", map[string]string{"extra.conf": "mine\n"}))
	if w.Header().Get("HX-Redirect") == "" {
		t.Fatal(w.Body)
	}
	d = rig.open()[0]
	testutil.OK(t, rig.stacks.WriteFileBytes("app", "extra.conf", []byte("\x00\x01")))
	_, page = rig.read(ola, tab)
	if !strings.Contains(page, `value="`+d.Base+`"`) || strings.Contains(page, `value="`+rig.base("app")+`"`) || !strings.Contains(page, "cannot be shown") {
		t.Error("the new base is carried")
	}
}

// A hidden "Proposal to review" comes back when the person proposes something else,
// which keeps the draft's ID.
func TestAHiddenDraftComesBackWhenProposedAgain(t *testing.T) {
	t.Parallel()
	rig := newLevelRig(t)
	ola := rig.with("ola", "app", auth.LevelPropose)
	d := rig.proposed(ola, "first", `"example.test/web:2"`)
	const menu = `aria-label="Hide: app Proposal to review"`
	keys := rig.hideKeys(t, rig.owner, "app Proposal to review")
	if w := rig.hide(rig.owner, url.Values{"for": {"keep"}, "key": keys}); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	if _, page := rig.read(rig.owner, "/attention"); strings.Contains(page, menu) {
		t.Fatal("not hidden")
	}
	if again := rig.proposed(ola, "second", `"example.test/web:3"`); again.ID != d.ID {
		t.Fatal("another ID")
	}
	if _, page := rig.read(rig.owner, "/attention"); !strings.Contains(page, menu) {
		t.Error("it stays hidden")
	}
}

func TestOnlyALineThatLetsThemLetsAPersonPropose(t *testing.T) {
	t.Parallel()
	rig := newLevelRig(t)
	view := rig.with("vera", "app", auth.LevelView)
	deploy := rig.with("dora", "app", auth.LevelDeploy)
	elsewhere := rig.with("elsa", "other", auth.LevelPropose)
	ola := rig.with("ola", "app", auth.LevelPropose)
	// Their own draft waits while the others try.
	d := rig.proposed(ola, "kept", `"example.test/web:2"`)
	form := rig.form("app", "not this", map[string]string{"compose.pkl": "// not this\n"})
	untouched := func(who string) {
		t.Helper()
		if open := rig.open(); len(open) != 1 || open[0].Digest() != d.Digest() {
			t.Fatal(who, "changed the drafts:", open)
		}
	}
	tokenOf := func(p principal) string {
		w := rig.send(rig.post(p, "/settings/tokens", url.Values{"name": {"theirs"}, "role": {"deployer"}, "days": {"30"}}))
		found := regexp.MustCompile(`<code>([^<]{20,})</code>`).FindStringSubmatch(w.Body.String())
		if found == nil {
			t.Fatal(w.Code, w.Body)
		}
		return found[1]
	}
	tokens := map[string]string{
		"their own token":   tokenOf(ola),
		"the owner's token": rig.ownerToken,
		"an agent's token":  rig.agent("bot", auth.Proposal{Stacks: rig.bound("app")}),
		"a limited token":   rig.limited("lim", auth.RightDeploy, "app"),
	}
	people := map[string]principal{
		"view":          view,
		"deploy":        deploy,
		"another stack": elsewhere,
		"a deployer":    rig.session(t, "sso:roledeployer", auth.RoleDeployer),
		"a viewer":      rig.session(t, "sso:roleviewer", auth.RoleViewer),
		"an owner":      rig.owner,
	}
	for _, action := range []string{"", "check", "withdraw"} {
		for who, p := range people {
			want := http.StatusForbidden
			if who == "another stack" {
				want = http.StatusNotFound
			}
			if w := rig.proposes(p, "app", action, form); w.Code != want {
				t.Errorf("%s %q: %d %.200s", who, action, w.Code, w.Body)
			}
			untouched(who)
		}
		for who, token := range tokens {
			path := strings.TrimSuffix("/web/stacks/local/app/propose/"+action, "/")
			r := fixtureRequest(http.MethodPost, path, form.Encode())
			r.Header.Set("Authorization", "Bearer "+token)
			if w := rig.send(r); w.Code != http.StatusForbidden {
				t.Errorf("%s %q: %d %.200s", who, action, w.Code, w.Body)
			}
			untouched(who)
		}
		r := rig.post(ola, strings.TrimSuffix("/web/stacks/local/app/propose/"+action, "/"), form)
		r.Header.Del("X-CSRF-Token")
		if w := rig.send(r); w.Code != http.StatusForbidden {
			t.Errorf("without CSRF %q: %d", action, w.Code)
		}
		// Their line is for one stack: another, and one that is not there.
		for _, stack := range []string{"other", "fresh"} {
			if w := rig.proposes(ola, stack, action, form); w.Code != http.StatusNotFound {
				t.Errorf("%s %q: %d", stack, action, w.Code)
			}
		}
		untouched("another stack")
	}
	for who, p := range map[string]principal{"view": view, "deploy": deploy, "an owner": rig.owner} {
		if _, page := rig.read(p, "/stacks/local/app?tab=compose"); strings.Contains(page, `id="propose`) {
			t.Error(who, "is given the editor")
		}
	}

	// A new stack of the same name is not the one their line was for.
	testutil.OK(t, rig.stacks.Delete("app"))
	testutil.Create(t, rig.stacks, "app", "// new\n")
	for _, action := range []string{"", "check", "withdraw"} {
		if w := rig.proposes(ola, "app", action, form); w.Code != http.StatusNotFound {
			t.Errorf("a new stack %q: %d %.200s", action, w.Code, w.Body)
		}
	}
	if rig.source("app", "compose.pkl") != "// new\n" {
		t.Fatal("changed")
	}
}

// A line that goes after the request was admitted, and before it writes.
func TestALineRemovedWhileTheRequestRuns(t *testing.T) {
	t.Parallel()
	rig := newLevelRig(t)
	real := rig.s.agents.MayPropose
	// remove takes the line away when it is next asked for.
	remove := func(name string) {
		var once sync.Once
		rig.s.agents.MayPropose = func(handle string, id store.StackID, made time.Time) (bool, error) {
			once.Do(func() { rig.people.give(t, name) })
			return real(handle, id, made)
		}
	}
	change := map[string]string{"compose.pkl": proposeRecipe(`"example.test/web:9"`)}
	for i, action := range []string{"", "check", "withdraw"} {
		name := []string{"ann", "bea", "cyn"}[i]
		p := rig.with(name, "app", auth.LevelPropose)
		rig.s.agents.MayPropose = real
		d := rig.proposed(p, "of "+name, `"example.test/web:2"`)
		form := rig.form("app", "changed", change)
		remove(name)
		w := rig.proposes(p, "app", action, form)
		if !strings.Contains(w.Body.String(), "You no longer have Propose") || w.Header().Get("HX-Redirect") != "" {
			t.Errorf("%q: %d %.200s", action, w.Code, w.Body)
		}
		kept, err := rig.s.agents.Drafts.Get(d.ID)
		if err != nil || kept.Digest() != d.Digest() {
			t.Errorf("%q changed the draft: %v", action, err)
		}
	}
	// And under an accept that was already under way.
	p := rig.with("dee", "app", auth.LevelPropose)
	rig.s.agents.MayPropose = real
	d := rig.proposed(p, "of dee", `"example.test/web:3"`)
	form := rig.accepting(d.ID)
	was, asked := rig.source("app", "compose.pkl"), 0
	rig.s.agents.MayPropose = func(handle string, id store.StackID, made time.Time) (bool, error) {
		// The page's own reading of the draft comes first.
		if asked++; asked == 2 {
			rig.people.give(t, "dee")
		}
		return real(handle, id, made)
	}
	if w := rig.page("POST", "/drafts/"+d.ID+"/accept", form); w.Code != 409 || rig.source("app", "compose.pkl") != was || asked < 2 {
		t.Fatal("accepted:", w.Code, asked)
	}
}

func TestTheDraftOfAPersonWhoLostTheLevelCanOnlyBeDiscarded(t *testing.T) {
	t.Parallel()
	for name, lose := range map[string]func(*levelRig){
		"the line removed": func(rig *levelRig) { rig.people.give(rig.t, "ola") },
		"the line lowered": func(rig *levelRig) { rig.people.give(rig.t, "ola", rig.lineOn("app", auth.LevelDeploy)) },
		"disabled": func(rig *levelRig) {
			err := auth.ErrCredentialSession
			rig.people.asPerson(rig.owner, "/settings/people/disable", url.Values{}, func(r *http.Request) {
				err = rig.authn.ChangePerson(r, "sso:ola", auth.DisablePerson, 0, "")
			})
			testutil.OK(rig.t, err)
		},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newLevelRig(t)
			ola := rig.with("ola", "app", auth.LevelPropose)
			was := rig.source("app", "compose.pkl")
			d := rig.proposed(ola, "kept", `"example.test/web:2"`)
			lose(rig)
			_, page := rig.read(rig.owner, "/drafts/"+d.ID)
			if !strings.Contains(page, "They no longer have Propose for this stack") || strings.Contains(page, "/accept") || !strings.Contains(page, "example.test/web:2") {
				t.Error("the review does not say so, offers Accept or hides the change")
			}
			if w := rig.accept(d.ID); w.Code != 409 || rig.source("app", "compose.pkl") != was {
				t.Fatal("accepted:", w.Code)
			}
			if w := rig.proposes(ola, "app", "withdraw", nil); w.Code == 200 && w.Header().Get("HX-Redirect") != "" {
				t.Fatal("they changed it")
			}
			if len(rig.open()) != 1 {
				t.Fatal("the draft went")
			}
			if w := rig.page("POST", "/drafts/"+d.ID+"/discard", url.Values{}); w.Code != 303 || len(rig.open()) != 0 {
				t.Fatal("not discarded:", w.Code)
			}
			log, err := rig.s.audit.Read("", 0, 100)
			testutil.OK(t, err)
			i := slices.IndexFunc(log.Entries, func(e audit.Entry) bool { return e.Action == "draft.discard" })
			if i < 0 || log.Entries[i].Author != "sso:ola" || log.Entries[i].Actor != "admin" {
				t.Errorf("the log does not say whose was discarded: %+v", log.Entries)
			}
		})
	}
}

// Not knowing is its own answer: nothing is changed, and nobody is told that the
// Raised to Edit they save the files and are offered Propose no more, and the
// proposal from before can still be accepted, taken back or discarded.
func TestAPersonRaisedToEditKeepsTheirProposal(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(*levelRig, principal, drafts.Draft) bool{
		"accepted": func(rig *levelRig, _ principal, d drafts.Draft) bool {
			_, page := rig.read(rig.owner, "/drafts/"+d.ID)
			w := rig.accept(d.ID)
			return !strings.Contains(page, "no longer have") && w.Code == 303 && strings.Contains(rig.source("app", "compose.pkl"), "example.test/web:2")
		},
		"taken back": func(rig *levelRig, ola principal, _ drafts.Draft) bool {
			return rig.proposes(ola, "app", "withdraw", nil).Header().Get("HX-Redirect") != ""
		},
		"discarded": func(rig *levelRig, _ principal, d drafts.Draft) bool {
			return rig.page("POST", "/drafts/"+d.ID+"/discard", url.Values{}).Code == 303
		},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newLevelRig(t)
			d := rig.proposed(rig.with("ola", "app", auth.LevelPropose), "from before", `"example.test/web:2"`)
			ola := rig.with("ola", "app", auth.LevelEdit)
			_, page := rig.read(ola, "/stacks/local/app?tab=compose")
			for _, want := range []string{`id="propose-state"`, `id="propose-withdraw"`, `href="/stacks/local/app/edit"`} {
				if !strings.Contains(page, want) {
					t.Error("the Compose tab lacks", want)
				}
			}
			for _, not := range []string{`id="propose-form"`, `id="propose-save"`, `id="propose-since"`} {
				if strings.Contains(page, not) {
					t.Error("the Compose tab has", not)
				}
			}
			form := rig.form("app", "again", map[string]string{"compose.pkl": proposeRecipe(`"example.test/web:3"`)})
			for _, action := range []string{"", "check"} {
				if w := rig.proposes(ola, "app", action, form); w.Code != http.StatusForbidden {
					t.Errorf("%q: %d %.200s", action, w.Code, w.Body)
				}
			}
			if !end(rig, ola, d) || len(rig.open()) != 0 {
				t.Error("the draft is not ended")
			}
			if _, page := rig.read(ola, "/stacks/local/app?tab=compose"); strings.Contains(page, `id="propose`) {
				t.Error("something of Propose is left")
			}
		})
	}
}

// level is gone or to discard.
func TestAccessThatCannotBeReadIsSaidToBeUnknown(t *testing.T) {
	t.Parallel()
	rig := newLevelRig(t)
	st, err := rig.stacks.Get("app")
	testutil.OK(t, err)
	group, err := rig.s.groups.Save(groups.Group{Name: "apps", Stacks: []groups.Member{member(st)}})
	testutil.OK(t, err)
	gus := rig.people.held(t, "gus", auth.Line{Group: group.ID, Level: auth.LevelPropose}, rig.lineOn("app", auth.LevelDeploy))
	was := rig.source("app", "compose.pkl")
	d := rig.proposed(gus, "by a group", `"example.test/web:2"`)
	accepting, form := rig.accepting(d.ID), rig.form("app", "again", map[string]string{"extra.conf": "a\n"})
	testutil.Write(t, filepath.Join(rig.s.Config.DataDir, "groups.json"), "not json")

	check := func(who, body string) {
		t.Helper()
		body = strings.ToLower(html.UnescapeString(body))
		if !strings.Contains(body, "access cannot be read right now") || strings.Contains(body, "no longer have") || strings.Contains(body, "discard it") {
			t.Error(who, "is not told that it cannot be read:", body)
		}
	}
	_, page := rig.read(rig.owner, "/drafts/"+d.ID)
	i := strings.Index(page, `id="draft-blocked"`)
	if i < 0 || strings.Contains(page, "/accept") {
		t.Fatal("not blocked:", page)
	}
	check("the review page", page[i:i+600])
	w := rig.page("POST", "/drafts/"+d.ID+"/accept", accepting)
	if w.Code != 503 || rig.source("app", "compose.pkl") != was {
		t.Fatal("accepted:", w.Code, w.Body)
	}
	check("the refusal of an accept", w.Body.String()[strings.Index(w.Body.String(), "Not accepted"):][:200])
	// Their own line still admits them, and not to change the draft.
	for _, action := range []string{"", "check", "withdraw"} {
		w := rig.proposes(gus, "app", action, form)
		if w.Header().Get("HX-Redirect") != "" {
			t.Fatal(action, "was done")
		}
		check("the refusal of "+action, w.Body.String())
	}
}

// Files only, under the names and sizes an agent's draft has.
func TestAProposalIsOfFilesOnly(t *testing.T) {
	t.Parallel()
	rig := newLevelRig(t)
	ola := rig.with("ola", "app", auth.LevelPropose)
	for name, form := range map[string]url.Values{
		"variables":       {"name": {"IMAGE"}, "value": {"x"}},
		"its main file":   {"filename": {"schema.pkl"}},
		"a new stack":     {"name": {"fresh"}, "filename": {"compose.pkl"}, "filecontent": {"x = 1\n"}},
		"the saved files": {"pkl_content": {"// saved\n"}, "active_file": {"compose.pkl"}},
	} {
		path := map[string]string{"variables": "/web/stacks/local/app/variables", "its main file": "/web/stacks/local/app/entrypoint",
			"a new stack": "/web/stacks", "the saved files": "/web/stacks/local/app"}[name]
		r := rig.post(ola, path, form)
		if name == "the saved files" {
			r.Method = http.MethodPut
		}
		if w := rig.send(r); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d %.200s", name, w.Code, w.Body)
		}
	}
	// A proposal says nothing of the main file or a variable, whatever is sent.
	form := rig.form("app", "", map[string]string{"extra.conf": "a\n"})
	form.Set("entrypoint", "extra.conf")
	form.Set("new", "on")
	if w := rig.proposes(ola, "app", "", form); w.Header().Get("HX-Redirect") == "" {
		t.Fatal(w.Body)
	}
	d := rig.open()[0]
	if d.New || d.Stack != "app" || len(d.Files) != 1 {
		t.Fatalf("%+v", d)
	}
	testutil.OK(t, rig.s.agents.Drafts.Discard(d.ID))

	many := map[string]string{}
	for i := range drafts.MaxFiles + 1 {
		many["f"+strings.Repeat("x", i)] = "a\n"
	}
	for name, c := range map[string]struct {
		files map[string]string
		note  string
		why   string
	}{
		"nothing":              {map[string]string{"compose.pkl": rig.source("app", "compose.pkl")}, "", "Nothing is changed"},
		"the same with CRLF":   {map[string]string{"compose.pkl": strings.ReplaceAll(rig.source("app", "compose.pkl"), "\n", "\r\n")}, "", "Nothing is changed"},
		"a PklProject":         {map[string]string{"PklProject": "x\n"}, "", "cannot be a draft's file"},
		"the image lock":       {map[string]string{"dill.lock": "x\n"}, "", "cannot be a draft's file"},
		"outside":              {map[string]string{"../x.conf": "x\n"}, "", "cannot be a draft's file"},
		"a hidden name":        {map[string]string{".env": "x\n"}, "", "cannot be a draft's file"},
		"the stack's metadata": {map[string]string{"meta.json": "{}"}, "", "cannot be a draft's file"},
		"a module below":       {map[string]string{"mod/a.pkl": "x\n"}, "", "cannot be a draft's file"},
		"not text":             {map[string]string{"a.bin": "\x00\x01"}, "", "is not text"},
		"too large":            {map[string]string{"a.conf": strings.Repeat("x", drafts.MaxBytes+1)}, "", "at most 512 KiB"},
		"too many":             {many, "", "1 to 32 files"},
		"a long note":          {map[string]string{"a.conf": "x\n"}, strings.Repeat("x", drafts.MaxNoteBytes+1), "note must be text"},
		"a note of lines":      {map[string]string{"a.conf": "x\n"}, "a\nb", "note is one line"},
	} {
		if w := rig.proposes(ola, "app", "", rig.form("app", c.note, c.files)); !strings.Contains(html.UnescapeString(w.Body.String()), c.why) || w.Header().Get("HX-Redirect") != "" {
			t.Errorf("%s: %d %.200s", name, w.Code, w.Body)
		}
		if len(rig.open()) != 0 {
			t.Fatal(name, "was kept")
		}
	}

	// Of a stack from Git there is no editor, and nothing is taken.
	testutil.Write(t, filepath.Join(testutil.Repo(t, rig.stacks, "gitapp"), "compose.pkl"), "// git\n")
	_, err := rig.stacks.CreateFromGit("gitapp", "", "gitapp", &store.GitSource{URL: "https://example.com/repo.git", Branch: "main"}, "compose.pkl")
	testutil.OK(t, err)
	gil := rig.with("gil", "gitapp", auth.LevelPropose)
	if _, page := rig.read(gil, "/stacks/local/gitapp?tab=compose"); strings.Contains(page, `id="propose`) {
		t.Error("an editor for a Git stack")
	}
	for _, action := range []string{"", "check"} {
		w := rig.proposes(gil, "gitapp", action, url.Values{"base": {"x"}, "file:compose.pkl": {"// mine\n"}})
		if !strings.Contains(html.UnescapeString(w.Body.String()), "come from Git") || len(rig.open()) != 0 {
			t.Errorf("Git %q: %d %.200s", action, w.Code, w.Body)
		}
	}
}

func TestAPersonSeesTheErrorsBeforeProposing(t *testing.T) {
	t.Parallel()
	rig := newLevelRig(t)
	ola := rig.with("ola", "app", auth.LevelPropose)
	check := func(image string) string {
		w := rig.proposes(ola, "app", "check", rig.form("app", "", map[string]string{"compose.pkl": proposeRecipe(image)}))
		body := html.UnescapeString(w.Body.String())
		for _, value := range []string{givenValue, otherValue} {
			if strings.Contains(body, value) {
				t.Error("the check says a variable's value:", body)
			}
		}
		return body
	}
	if got := check(`"example.test/web:2"`); !strings.Contains(got, "No problems") {
		t.Error(got)
	}
	if got := check(`nothing`); !strings.Contains(got, `data-file="compose.pkl"`) || !strings.Contains(got, `data-line="2"`) {
		t.Error("no place:", got)
	}
	// A variable the saved files read has a stand-in for its value, which is
	// kept out of what a failure says, and others are not given.
	if got := check(`throw(read("env:DILL_VAR_IMAGE"))`); !strings.Contains(got, "[redacted]") {
		t.Error("the message of a failure is shown:", got)
	}
	check(`throw(read("env:DILL_VAR_UNREAD"))`)
	// A file that is not Pkl names no variable to check with, as for Edit.
	testutil.OK(t, rig.stacks.WriteFile("app", "NOTES.md", `read("env:DILL_VAR_UNREAD")`+"\n"))
	if got := check(`if (read?("env:DILL_VAR_UNREAD") == null) "example.test/web:2" else throw("given")`); !strings.Contains(got, "No problems") {
		t.Error("given a variable that no Pkl file reads:", got)
	}
	if len(rig.open()) != 0 || len(rig.host.sent) != 0 {
		t.Fatal("a check kept or planned something")
	}
}

// An owner accepts while the author changes: one of the two wins, whole.
func TestAcceptingWhileTheAuthorChanges(t *testing.T) {
	t.Parallel()
	rig := newLevelRig(t)
	ola := rig.with("ola", "app", auth.LevelPropose)
	for i, other := range []string{"", "", "", "", "", "", "withdraw", "withdraw", "withdraw", "withdraw"} {
		rig.unlimited()
		one, two := `"example.test/a:`+strings.Repeat("1", i+1)+`"`, `"example.test/b:`+strings.Repeat("2", i+1)+`"`
		d := rig.proposed(ola, "one", one)
		was := rig.source("app", "compose.pkl")
		accepting := rig.post(rig.owner, "/drafts/"+d.ID+"/accept", rig.accepting(d.ID))
		var changing *http.Request
		if other == "" {
			changing = rig.post(ola, "/web/stacks/local/app/propose", rig.form("app", "two", map[string]string{"compose.pkl": proposeRecipe(two)}))
		} else {
			changing = rig.post(ola, "/web/stacks/local/app/propose/withdraw", nil)
		}
		var accepted, changed *httptest.ResponseRecorder
		var wg sync.WaitGroup
		wg.Go(func() { accepted = rig.send(accepting) })
		wg.Go(func() { changed = rig.send(changing) })
		wg.Wait()
		open, now := rig.open(), rig.source("app", "compose.pkl")
		kept := changed.Header().Get("HX-Redirect") != ""
		switch {
		case accepted.Code == 303 && !kept:
			if now != proposeRecipe(one) || len(open) != 0 {
				t.Fatal(i, "the accept won and left", now, open)
			}
		case accepted.Code != 303 && kept:
			if now != was || other == "" && (len(open) != 1 || open[0].Files["compose.pkl"] != proposeRecipe(two)) || other != "" && len(open) != 0 {
				t.Fatal(i, "the author won and left", now, open)
			}
		default:
			t.Fatal(i, "both or neither:", accepted.Code, changed.Code, changed.Body)
		}
		for _, d := range open {
			testutil.OK(t, rig.s.agents.Drafts.Discard(d.ID))
		}
	}
}

func TestThePersonWhoProposedIsNoSecondPerson(t *testing.T) {
	t.Parallel()
	rig := newLevelRig(t)
	d := rig.withTriggers()
	trigger := rig.trigger(d, webhooks.Trigger{Name: "ci", Action: "deploy", Enabled: true})
	ola := rig.with("ola", "app", auth.LevelPropose)
	draft := rig.proposed(ola, "newer", `"example.test/web:2"`)
	if w := rig.accept(draft.ID); w.Code != 303 {
		t.Fatal(w.Code, w.Body)
	}
	rig.host.existing, rig.host.outcome = nil, "succeeded"
	rig.apply(rig.plan())
	applied := rig.host.appliesNow()
	testutil.OK(t, rig.stacks.SetApproval("app", true, "zed"))
	d.Execute(t.Context(), trigger, webhooks.IncomingRequest{ID: "one", TriggerID: trigger.ID, IdempotencyKey: "one"})
	waiting, err := rig.s.deploys.Requests.Waiting("app")
	if err != nil || waiting == nil || rig.host.appliesNow() != applied {
		t.Fatal("the trigger's plan does not wait", waiting, err)
	}
	apply := func(p principal, request string) string {
		return rig.send(rig.submit(p, "/web/stacks/local/app/host/apply", url.Values{"request": {request}})).Body.String()
	}
	barred := func(p principal, who, request string) {
		t.Helper()
		if got := apply(p, request); !strings.Contains(got, "another person has to approve it") || rig.host.appliesNow() != applied {
			t.Errorf("%s approves it: %s", who, got)
		}
	}
	// An automatic plan, and a token's: who wrote the files does not approve.
	barred(ola, "who proposed", waiting.RequestID)
	barred(rig.owner, "who accepted", waiting.RequestID)
	w := rig.do(rig.ownerToken, "POST", "/api/stacks/local/app/plan", nil)
	found := regexp.MustCompile(`"request_id":"([^"]+)"`).FindStringSubmatch(w.Body.String())
	if found == nil {
		t.Fatal("no plan of a token:", w.Code, w.Body)
	}
	barred(ola, "who proposed, of a token's plan", found[1])
	// A plan that another person made: its planner does not apply it, and its
	// author may, as anyone else.
	theirs := rig.plan()
	barred(rig.owner, "who planned", theirs)
	if got := apply(ola, theirs); rig.host.appliesNow() != applied+1 {
		t.Errorf("who proposed cannot approve another's plan: %s", got)
	}
}

// The switch for agents says nothing about people, either way.
func TestTheSwitchForAgentsAndPeoplesDrafts(t *testing.T) {
	t.Parallel()
	rig := newLevelRig(t)
	ola := rig.with("ola", "app", auth.LevelPropose)
	view := rig.with("vera", "app", auth.LevelView)
	deploy := rig.with("dora", "app", auth.LevelDeploy)
	settings, err := rig.s.agents.Settings.Load()
	testutil.OK(t, err)
	if settings.On {
		t.Fatal("agents start on")
	}
	d := rig.proposed(ola, "while off", `"example.test/web:2"`)

	rig.mcpOn("list_stacks", "read_stack", "save_draft", "plan_draft")
	form := rig.form("app", "", map[string]string{"compose.pkl": "// x\n"})
	for who, p := range map[string]principal{"view": view, "deploy": deploy, "propose": ola} {
		if who != "propose" {
			if w := rig.proposes(p, "app", "", form); w.Code != 403 {
				t.Error(who, "with agents on:", w.Code)
			}
		}
		for _, path := range []string{"/api/agent/drafts", "/api/agent/drafts/" + d.ID, "/api/agent/stacks/local/app"} {
			if code, _ := rig.read(p, path); code != 403 && code != 404 {
				t.Error(who, "reaches", path, code)
			}
		}
		for _, path := range []string{"/mcp", "/api/agent/drafts"} {
			if w := rig.send(rig.post(p, path, url.Values{})); w.Code != 403 && w.Code != 404 {
				t.Error(who, "posts", path, w.Code)
			}
		}
	}
	// No token reads a person's draft, plans it or changes it.
	token := rig.agent("bot", auth.Proposal{Stacks: rig.bound("app")})
	for _, call := range [][2]string{{"GET", "/api/agent/drafts"}, {"GET", "/api/agent/stacks/local/app"}} {
		if w := rig.do(token, call[0], call[1], nil); w.Code != 200 || strings.Contains(w.Body.String(), d.ID) || strings.Contains(w.Body.String(), "while off") {
			t.Error(call, w.Code, w.Body)
		}
	}
	for _, call := range [][2]string{{"GET", ""}, {"PUT", ""}, {"DELETE", ""}, {"POST", "/plan"}} {
		if w := rig.do(token, call[0], "/api/agent/drafts/"+d.ID+call[1], draftOf("app", map[string]string{"compose.pkl": "// bot\n"})); w.Code != 404 {
			t.Error(call, w.Code, w.Body)
		}
	}
	if again := rig.proposed(ola, "while on", `"example.test/web:3"`); again.ID != d.ID {
		t.Fatal("another draft")
	}
}

func TestAPersonsTokenNeverPushes(t *testing.T) {
	t.Parallel()
	rig := newLevelRig(t)
	testutil.OK(t, rig.s.switches.Turn(switches.GitAccess, true))
	ola := rig.with("ola", "app", auth.LevelPropose)
	w := rig.send(rig.post(ola, "/settings/tokens", url.Values{"name": {"theirs"}, "role": {"deployer"}, "days": {"30"}}))
	found := regexp.MustCompile(`<code>([^<]{20,})</code>`).FindStringSubmatch(w.Body.String())
	if found == nil {
		t.Fatal(w.Code, w.Body)
	}
	for _, call := range [][2]string{{"GET", "/git/local/app.git/info/refs?service=git-receive-pack"}, {"POST", "/git/local/app.git/git-receive-pack"}} {
		if got := rig.send(withToken(found[1], call[0], call[1])); got.Code != 403 {
			t.Error(call, got.Code, got.Body)
		}
	}
}

func TestProposeOnThePersonsPage(t *testing.T) {
	t.Parallel()
	rig := newLevelRig(t)
	rig.with("ola", "app", auth.LevelView)
	_, page := rig.read(rig.owner, "/settings/people/access?handle=sso:ola")
	if !strings.Contains(page, `<option value="propose">Propose</option>`) {
		t.Error("Propose is not offered")
	}
	// For all stacks too it is a line, as no role is it.
	w := rig.send(rig.post(rig.owner, "/settings/people/access", url.Values{"handle": {"sso:ola"}, "subject": {"sub-ola"}, "target": {"all"}, "level": {"propose"}}))
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	person := rig.people.person(t, "ola")
	if person.Role != 0 || len(person.Lines) != 1 || person.Lines[0].Level != auth.LevelPropose {
		t.Fatalf("%+v", person)
	}
	ola, _ := rig.people.sso(t, "sub-ola", "ola", "")
	rig.proposed(ola, "all stacks", `"example.test/web:2"`)
	if code, _ := rig.read(ola, "/settings/general"); code != 403 {
		t.Error("more than a deployer:", code)
	}
}
