//go:build linux || darwin

package server

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/umayr/brine/internal/agents"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/drafts"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// saveDraft leaves a draft with the token and answers its id.
func (rig *proposeRig) saveDraft(token string, draft map[string]any) string {
	rig.t.Helper()
	return rig.ok(token, "POST", "/api/agent/drafts", draft)["id"].(string)
}

func newDraftOf(stack string, files map[string]string) map[string]any {
	d := draftOf(stack, files)
	d["new"] = true
	return d
}

func (rig *proposeRig) digest(id string) string {
	rig.t.Helper()
	d, err := rig.s.agents.Drafts.Get(id)
	if err != nil {
		rig.t.Fatal(err)
	}
	return d.Digest()
}

// page is a request of the owner's browser.
func (rig *proposeRig) page(method, path string, form url.Values) *httptest.ResponseRecorder {
	rig.t.Helper()
	if method == "GET" {
		return rig.send(rig.as(rig.owner, false, method, path))
	}
	return rig.send(rig.submit(rig.owner, path, form))
}

func (rig *proposeRig) source(stack, name string) string {
	rig.t.Helper()
	text, err := rig.stacks.ReadSourceFile(store.StackID(stack), name)
	if err != nil {
		return "error: " + err.Error()
	}
	return text
}

func TestAPersonAcceptsADraft(t *testing.T) {
	t.Parallel()
	rig := newProposeRig(t)
	token := rig.agent("bot", auth.Proposal{Stacks: rig.bound("app"), New: true})
	changed := proposeRecipe(`"example.test/web:2"`)
	id := rig.saveDraft(token, draftOf("app", map[string]string{"compose.pkl": changed, "extra.pkl": "extra = 1\n"}))

	w := rig.page("GET", "/drafts/"+id, nil)
	body := w.Body.String()
	for _, want := range []string{"Draft for app", "bot", "example.test/web:2", "extra.pkl", rig.digest(id), `id="draft-accept-note"`} {
		if w.Code != 200 || !strings.Contains(body, want) {
			t.Fatalf("%d without %q", w.Code, want)
		}
	}
	w = rig.page("POST", "/drafts/"+id+"/review", url.Values{"digest": {rig.digest(id)}})
	for _, want := range []string{"example.test/web:2", "app-web", "recreate", "Secrets not on the host yet", "Value hidden by the host"} {
		if w.Code != 200 || !strings.Contains(w.Body.String(), want) {
			t.Fatalf("%d without %q: %s", w.Code, want, w.Body)
		}
	}

	w = rig.page("POST", "/drafts/"+id+"/accept", rig.accepting(id))
	if w.Code != 303 || !strings.HasPrefix(w.Header().Get("Location"), "/stacks/local/app") {
		t.Fatal(w.Code, w.Header(), w.Body)
	}
	if rig.source("app", "compose.pkl") != changed || rig.source("app", "extra.pkl") != "extra = 1\n" || rig.source("app", "schema.pkl") != proposeSchema {
		t.Fatal("the source is not the draft's")
	}
	if by, err := rig.stacks.Changers("app"); err != nil || len(by) != 1 || strings.Contains(fmt.Sprint(by), "bot") {
		t.Fatal("whoever accepted it is not named as its author:", by, err)
	}
	if got := saves(t, rig.s, "app"); !slices.Equal(got, []string{"outside", "agent local"}) {
		t.Fatal(got)
	}
	if w := rig.page("GET", "/drafts/"+id, nil); w.Code != 404 {
		t.Fatal(w.Code)
	}

	// A new stack.
	id = rig.saveDraft(token, newDraftOf("fresh", map[string]string{"compose.pkl": changed, "schema.pkl": proposeSchema}))
	if body := rig.page("GET", "/drafts/"+id, nil).Body.String(); !strings.Contains(body, "Draft of a new stack: fresh") {
		t.Fatal(body)
	}
	// The stack's name was written into it when it was saved, so it is reviewed.
	reviewed, err := rig.s.agents.Drafts.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if w := rig.page("POST", "/drafts/"+id+"/accept", rig.accepting(id)); w.Code != 303 {
		t.Fatal(w.Code, w.Body)
	}
	if rig.source("fresh", "compose.pkl") != reviewed.Files["compose.pkl"] || !strings.Contains(reviewed.Files["compose.pkl"], `name = "fresh"`) {
		t.Fatal(rig.source("fresh", "compose.pkl"))
	}
	if got := saves(t, rig.s, "fresh"); !slices.Equal(got, []string{"agent local"}) {
		t.Fatal(got)
	}
	// The token was never bound to the stack it proposed.
	if w := rig.do(token, "GET", "/api/agent/stacks/local/fresh", nil); w.Code != 403 && w.Code != 404 {
		t.Fatal(w.Code)
	}
	if n := rig.host.syntheticHost.sent(); n != 0 {
		t.Fatal("accepting sent something to the host", n)
	}
}

func TestNoDraftIsAcceptedForAMovingStack(t *testing.T) {
	t.Parallel()
	rig := newProposeRig(t)
	token := rig.agent("bot", auth.Proposal{Stacks: rig.bound("app")})
	changed := proposeRecipe(`"example.test/web:2"`)
	id := rig.saveDraft(token, draftOf("app", map[string]string{"compose.pkl": changed}))
	rig.page("POST", "/drafts/"+id+"/review", url.Values{"digest": {rig.digest(id)}})
	rig.s.deploys.Requests.Moving = func(store.StackID) error { return hostdeploy.ErrStackMoving }
	if w := rig.page("POST", "/drafts/"+id+"/accept", rig.accepting(id)); w.Code == 303 || !strings.Contains(w.Body.String(), "being moved") {
		t.Fatal(w.Code, w.Body)
	}
	if rig.source("app", "compose.pkl") == changed {
		t.Fatal("the draft was applied to the source")
	}
	rig.s.deploys.Requests.Moving = hosttest.NotMoving
	if w := rig.page("POST", "/drafts/"+id+"/accept", rig.accepting(id)); w.Code != 303 {
		t.Fatal("the draft was lost:", w.Code, w.Body)
	}
}

func TestADraftIsAcceptedOnlyAsReviewed(t *testing.T) {
	t.Parallel()
	rig := newProposeRig(t)
	token := rig.agent("bot", auth.Proposal{Stacks: rig.bound("app"), New: true})
	id := rig.saveDraft(token, draftOf("app", map[string]string{"compose.pkl": "// one\n", "schema.pkl": "// two\n"}))
	was := rig.source("app", "compose.pkl")
	seen := rig.digest(id)
	refused := func(digest string, status int, why string) {
		t.Helper()
		w := rig.page("POST", "/drafts/"+id+"/accept", url.Values{"digest": {digest}, "reviewed": {digest}})
		if w.Code != status || !strings.Contains(w.Body.String(), why) {
			t.Fatalf("%d, want %d %q", w.Code, status, why)
		}
		if _, err := rig.s.agents.Drafts.Get(id); err != nil {
			t.Fatal("the draft went", err)
		}
	}
	refused("", 409, "Not accepted")
	// The agent saved it again after the page was opened.
	rig.ok(token, "PUT", "/api/agent/drafts/"+id, draftOf("app", map[string]string{"compose.pkl": "// three\n"}))
	refused(seen, 409, "Not accepted")
	if rig.source("app", "compose.pkl") != was {
		t.Fatal("a refused draft was saved")
	}
	// A person changed the source.
	testutil.OK(t, rig.stacks.WriteFile("app", "compose.pkl", "// typed\n"))
	if body := rig.page("GET", "/drafts/"+id, nil).Body.String(); !strings.Contains(body, "Cannot be accepted") || strings.Contains(body, "/accept") {
		t.Fatal("the page offers it")
	}
	refused(rig.digest(id), 409, "changed")
	if rig.source("app", "compose.pkl") != "// typed\n" {
		t.Fatal("the change was lost")
	}

	// A name taken since.
	id = rig.saveDraft(token, newDraftOf("fresh", map[string]string{"compose.pkl": "// draft\n"}))
	testutil.Create(t, rig.stacks, "fresh", "// typed\n")
	refused(rig.digest(id), 409, "Not accepted")
	if rig.source("fresh", "compose.pkl") != "// typed\n" {
		t.Fatal("the other stack was changed")
	}
}

// Two drafts for one source, and one draft twice: one wins each time.
func TestTwoPeopleAcceptingAtOnce(t *testing.T) {
	t.Parallel()
	rig := newProposeRig(t)
	token := rig.agent("bot", auth.Proposal{Stacks: rig.bound("app", "other")})
	race := func(ids []string) (won int) {
		codes := make([]int, len(ids))
		requests := make([]*http.Request, len(ids))
		for i, id := range ids {
			requests[i] = rig.submit(rig.owner, "/drafts/"+id+"/accept", rig.accepting(id))
		}
		var wg sync.WaitGroup
		for i, r := range requests {
			wg.Go(func() { codes[i] = rig.send(r).Code })
		}
		wg.Wait()
		for _, c := range codes {
			switch c {
			case 303:
				won++
			case 404, 409:
			default:
				t.Error(codes)
			}
		}
		return won
	}
	one := rig.saveDraft(token, draftOf("app", map[string]string{"compose.pkl": "// one\n"}))
	if won := race([]string{one, one, one, one}); won != 1 {
		t.Fatal(won)
	}
	a := rig.saveDraft(token, draftOf("other", map[string]string{"compose.pkl": "// a\n", "a.pkl": "// a\n"}))
	b := rig.saveDraft(token, draftOf("other", map[string]string{"compose.pkl": "// b\n", "b.pkl": "// b\n"}))
	if won := race([]string{a, b}); won != 1 {
		t.Fatal(won)
	}
	_, hasA := os.Stat(filepath.Join(rig.dir, "stacks", "other", "a.pkl"))
	_, hasB := os.Stat(filepath.Join(rig.dir, "stacks", "other", "b.pkl"))
	if (hasA == nil) == (hasB == nil) || (hasA == nil) != (rig.source("other", "compose.pkl") == "// a\n") {
		t.Fatal("the drafts were mixed", hasA, hasB)
	}
}

// Every page and act on a draft, and the switches, are an owner's in a browser.
func TestOnlyAnOwnerInABrowserReviewsDrafts(t *testing.T) {
	t.Parallel()
	rig := newProposeRig(t)
	token := rig.agent("bot", auth.Proposal{Stacks: rig.bound("app"), Logs: true, New: true})
	id := rig.saveDraft(token, draftOf("app", map[string]string{"compose.pkl": "// " + draftText}))
	digest := rig.digest(id)
	was := rig.source("app", "compose.pkl")
	settings, _ := os.ReadFile(filepath.Join(rig.dir, "agents.json"))
	routes := []struct {
		method, path string
		form         url.Values
	}{
		{"GET", "/drafts/" + id, nil},
		{"POST", "/drafts/" + id + "/review", url.Values{"digest": {digest}}},
		{"POST", "/drafts/" + id + "/accept", url.Values{"digest": {digest}, "reviewed": {digest}}},
		{"POST", "/drafts/" + id + "/discard", url.Values{}},
		{"POST", "/settings/agents", url.Values{"on": {"on"}, "tool": {"list_stacks"}, "password": {rig.password}}},
	}
	refused := func(who string, w *httptest.ResponseRecorder) {
		t.Helper()
		if w.Code/100 == 2 || (w.Code == 303 && !strings.HasPrefix(w.Header().Get("Location"), "/login")) || strings.Contains(w.Body.String(), draftText) {
			t.Fatalf("%s got %d", who, w.Code)
		}
	}
	people := map[string]principal{"viewer": rig.session(t, "vera", auth.RoleViewer), "deployer": rig.session(t, "dan", auth.RoleDeployer)}
	tokens := map[string]string{"agent": token, "owner token": rig.ownerToken, "viewer token": rig.token(t, "v", auth.RoleViewer), "deployer token": rig.token(t, "d", auth.RoleDeployer), "metrics key": rig.metricsKey, "nobody": ""}
	for _, route := range routes {
		for who, p := range people {
			r := rig.as(p, false, route.method, route.path)
			if route.method == "POST" {
				r = rig.submit(p, route.path, route.form)
			}
			refused(who+" "+route.path, rig.send(r))
		}
		for who, secret := range tokens {
			r := fixtureRequest(route.method, route.path, route.form.Encode())
			if secret != "" {
				r.Header.Set("Authorization", "Bearer "+secret)
			}
			refused(who+" "+route.path, rig.send(r))
		}
		if route.method == "POST" {
			r := fixtureRequest("POST", route.path, route.form.Encode())
			r.AddCookie(rig.owner.cookie)
			refused("no CSRF token "+route.path, rig.send(r))
		}
	}
	if _, err := rig.s.agents.Drafts.Get(id); err != nil || rig.source("app", "compose.pkl") != was {
		t.Fatal("a refused request changed something", err)
	}
	if now, _ := os.ReadFile(filepath.Join(rig.dir, "agents.json")); string(now) != string(settings) {
		t.Fatal("a refused request switched something on")
	}
	// Those who cannot review are not told of a draft either.
	for who, p := range people {
		for _, path := range []string{"/stacks/local/app", "/attention"} {
			if body := rig.send(rig.as(p, false, "GET", path)).Body.String(); strings.Contains(body, id) {
				t.Errorf("%s sees the draft at %s", who, path)
			}
		}
	}
	for _, path := range []string{"/stacks/local/app", "/attention"} {
		if body := rig.page("GET", path, nil).Body.String(); !strings.Contains(body, `href="/drafts/`+id+`"`) {
			t.Errorf("%s does not name the draft", path)
		}
	}
	if body := rig.page("GET", "/stacks/local/other", nil).Body.String(); strings.Contains(body, "/drafts/") {
		t.Error("another stack names the draft")
	}

	if w := rig.page("POST", "/drafts/"+id+"/discard", url.Values{}); w.Code != 303 || w.Header().Get("Location") != "/stacks/local/app" {
		t.Fatal(w.Code, w.Header())
	}
	if _, err := rig.s.agents.Drafts.Get(id); !errors.Is(err, drafts.ErrNotFound) {
		t.Fatal(err)
	}
	if body := rig.page("GET", "/stacks/local/app", nil).Body.String(); strings.Contains(body, "/drafts/") {
		t.Error("a discarded draft is still named")
	}
}

// All of a draft is shown, and what does not show is said.
func TestTheReviewHidesNothing(t *testing.T) {
	t.Parallel()
	rig := newProposeRig(t)
	token := rig.agent("bot", auth.Proposal{Stacks: rig.bound("app")})
	long := strings.Repeat("// line\n", 9000) + "// the-last-line <script>x</script>\n"
	d := draftOf("app", map[string]string{"compose.pkl": "// a\u202eb\n", "long.pkl": long})
	d["note"] = "<b>trust me</b>"
	id := rig.saveDraft(token, d)
	body := rig.page("GET", "/drafts/"+id, nil).Body.String()
	if !strings.Contains(body, "holds characters that do not show") || !strings.Contains(body, "the-last-line") {
		t.Fatal("part of the draft is not shown")
	}
	if strings.Contains(body, "<script>x") || strings.Contains(body, "<b>trust me") {
		t.Fatal("the draft's text is markup")
	}
	// Damaged ones are only discarded.
	if err := filepath.WalkDir(filepath.Join(rig.dir, "drafts"), func(path string, e os.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() && e.Name() != "" && strings.HasSuffix(path, ".json") {
			return os.WriteFile(path, []byte("{"), 0600)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if body := rig.page("GET", "/drafts/"+id, nil).Body.String(); !strings.Contains(body, "This draft cannot be read") || strings.Contains(body, "/accept") {
		t.Fatal(body)
	}
	if w := rig.page("POST", "/drafts/"+id+"/accept", url.Values{"digest": {""}}); w.Code/100 != 4 && w.Code/100 != 5 {
		t.Fatal(w.Code)
	}
	if w := rig.page("POST", "/drafts/"+id+"/discard", url.Values{}); w.Code != 303 {
		t.Fatal(w.Code, w.Body)
	}
}

func TestSwitchingAgentsOnNeedsThePassword(t *testing.T) {
	t.Parallel()
	rig := newProposeRig(t)
	store := agents.SettingsStore{Dir: rig.dir}
	post := func(status int, on bool, password string, tools ...string) string {
		t.Helper()
		form := url.Values{"tool": tools, "password": {password}}
		if on {
			form.Set("on", "on")
		}
		w := rig.page("POST", "/settings/agents", form)
		if w.Code != status {
			t.Fatalf("%d, want %d: %s", w.Code, status, w.Body)
		}
		return w.Body.String()
	}
	state := func(on bool, tools ...string) {
		t.Helper()
		got, err := store.Load()
		if err != nil || got.On != on || slices.ContainsFunc(tools, func(n string) bool { return !got.Has(n) }) {
			t.Fatal(got, err)
		}
	}
	body := rig.page("GET", "/settings/agents", nil).Body.String()
	for _, tool := range agents.Tools() {
		if !strings.Contains(body, `value="`+tool.Name+`"`) {
			t.Error("no switch for", tool.Name)
		}
	}
	if strings.Contains(body, "YOUR_TOKEN") || regexp.MustCompile(`name="on" checked`).MatchString(body) {
		t.Error("the page is not as it is at first")
	}
	post(403, true, "")
	post(403, true, "wrong")
	state(false)
	// A name that is no tool's, or one given twice, is wrong use.
	for _, tools := range [][]string{{"nothing"}, {"list_stacks", "list_stacks"}} {
		if body := post(400, true, rig.password, tools...); !strings.Contains(body, "There is no such tool. Nothing was changed.") {
			t.Error(body)
		}
	}
	state(false)
	if !strings.Contains(post(200, true, rig.password, "list_stacks"), "YOUR_TOKEN") {
		t.Error("the page does not say how to connect")
	}
	state(true, "list_stacks")
	if body := post(403, true, "", "list_stacks", "read_logs"); strings.Contains(body, rig.password) {
		t.Error("the password is on the page")
	}
	if got, _ := store.Load(); got.Has("read_logs") {
		t.Fatal("a tool was switched on without the password")
	}
	post(400, true, rig.password, "deploy")
	state(true, "list_stacks")
	post(200, true, "") // fewer tools
	post(200, false, "")
	state(false)

	// A file that cannot be read is off, and replacing it needs the password.
	testutil.Write(t, filepath.Join(rig.dir, "agents.json"), `{"on":true`)
	post(403, false, "")
	post(200, false, rig.password)
	state(false)
}

func TestTheTokenFormMakesAnAgentsToken(t *testing.T) {
	t.Parallel()
	rig := newProposeRig(t)
	create := func(form url.Values) *httptest.ResponseRecorder {
		form.Set("role", "propose")
		form.Set("days", "30")
		return rig.page("POST", "/settings/tokens", form)
	}
	for _, form := range []url.Values{
		{"name": {"a"}, "password": {rig.password}},
		{"name": {"a"}, "password": {rig.password}, "stack": {"local/missing"}},
		{"name": {"a"}, "password": {"wrong"}, "stack": {"local/app"}},
	} {
		if w := create(form); w.Code/100 != 4 {
			t.Fatal(w.Code, form)
		}
	}
	w := create(url.Values{"name": {"a"}, "password": {rig.password}, "stack": {"local/app"}})
	secret := regexp.MustCompile(`<code>([^<]{20,})</code>`).FindStringSubmatch(w.Body.String())
	if w.Code != 200 || secret == nil {
		t.Fatal(w.Code, w.Body)
	}
	if got := rig.ok(secret[1], "GET", "/api/agent/stacks", nil)["stacks"].([]any); len(got) != 1 {
		t.Fatal(got)
	}
	if w := rig.do(secret[1], http.MethodGet, "/api/agent/stacks/local/other", nil); w.Code != 403 && w.Code != 404 {
		t.Fatal(w.Code)
	}
	if w := rig.do(secret[1], http.MethodGet, "/api/agent/stacks/local/app/logs?container=id-app", nil); w.Code/100 != 4 {
		t.Fatal("reads logs without the choice", w.Code)
	}
	if got := rig.ok(secret[1], "GET", "/api/agent/stacks", nil); got["may_read_values_of_variables"] != false {
		t.Fatal("reads variables' values without the choice", got)
	}
	w = create(url.Values{"name": {"v"}, "password": {rig.password}, "stack": {"local/app"}, "values": {"on"}})
	secret = regexp.MustCompile(`<code>([^<]{20,})</code>`).FindStringSubmatch(w.Body.String())
	if secret == nil || !strings.Contains(w.Body.String(), "app; reads variables&#39; values") {
		t.Fatal(w.Code, w.Body)
	}
	if got := rig.ok(secret[1], "GET", "/api/agent/stacks", nil); got["may_read_values_of_variables"] != true {
		t.Fatal(got)
	}
	// A deployer cannot make one.
	p := rig.session(t, "dan", auth.RoleDeployer)
	if w := rig.send(rig.submit(p, "/settings/tokens", url.Values{"name": {"b"}, "role": {"propose"}, "days": {"30"}, "stack": {"local/app"}, "password": {rig.password}})); w.Code/100 != 4 {
		t.Fatal(w.Code)
	}
	if body := rig.send(rig.as(p, false, "GET", "/settings/tokens")).Body.String(); strings.Contains(body, `value="propose"`) {
		t.Error("a deployer is offered it")
	}
}
