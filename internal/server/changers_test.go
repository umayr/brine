package server

import (
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/store"
)

// Every change a person makes to a stack's source, from a page or the API, is
// recorded as theirs: an automatic plan of it is not theirs to approve.
func TestSourceChangesAreRecordedAsThePersons(t *testing.T) {
	f := withStack(t)
	send := func(method, path, contentType, body string) {
		t.Helper()
		// What was recorded until now counts as deployed.
		if err := f.s.Stacks.ChangesDeployed("web", time.Now()); err != nil {
			t.Fatal(err)
		}
		r := fixtureRequest(method, path, body)
		r.Body = io.NopCloser(strings.NewReader(body))
		r.ContentLength = int64(len(body))
		r.Header.Set("Content-Type", contentType)
		r.AddCookie(f.owner.cookie)
		r.Header.Set("X-CSRF-Token", f.owner.csrf)
		w := f.send(r)
		who, err := f.s.Stacks.Changers("web")
		if err != nil {
			t.Fatal(err)
		}
		if w.Code >= 300 || !slices.Equal(who, []string{"local"}) {
			t.Errorf("%s %s: %d, recorded %q: %s", method, path, w.Code, who, w.Body)
		}
	}
	form := func(method, path string, v url.Values) {
		t.Helper()
		send(method, path, "application/x-www-form-urlencoded", v.Encode())
	}
	json := func(method, path, body string) {
		t.Helper()
		send(method, path, "application/json", body)
	}
	form(http.MethodPut, "/web/stacks/web", url.Values{"pkl_content": {"// one\n"}})
	form(http.MethodPost, "/web/stacks/web/files", url.Values{"filename": {"more.pkl"}})
	form(http.MethodPut, "/web/stacks/web/files/more.pkl", url.Values{"pkl_content": {"// two\n"}})
	form(http.MethodPost, "/web/stacks/web/entrypoint", url.Values{"filename": {"more.pkl"}})
	form(http.MethodPost, "/web/stacks/web/entrypoint", url.Values{"filename": {"compose.pkl"}})
	form(http.MethodDelete, "/web/stacks/web/files/more.pkl", nil)
	json(http.MethodPut, "/api/stacks/web", `{"pkl_content":"// three\n"}`)
	json(http.MethodPut, "/api/stacks/web/files/more.pkl", `{"content":"// four\n"}`)
	json(http.MethodPost, "/api/stacks/web/entrypoint", `{"filename":"more.pkl"}`)
	json(http.MethodPost, "/api/stacks/web/entrypoint", `{"filename":"compose.pkl"}`)
	json(http.MethodDelete, "/api/stacks/web/files/more.pkl", "")

	// A new stack, from text or from a Compose file.
	made := func(name string) {
		t.Helper()
		if who, err := f.s.Stacks.Changers(name); err != nil || !slices.Contains(who, "local") {
			t.Errorf("%s: %q %v", name, who, err)
		}
	}
	r := f.post(f.owner, "/web/stacks", url.Values{"name": {"fresh"}, "filename": {"compose.pkl"}, "filecontent": {"// new\n"}, "pkl_content": {"// new\n"}})
	if w := f.send(r); w.Code >= 300 {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	made("fresh")
	compose := "services:\n  app:\n    image: nginx:1.27\n"
	r = f.post(f.owner, "/web/compose/stacks", url.Values{"name": {"shop"}, "compose": {compose}, "filecontent": {"// from compose\n"}})
	if w := f.send(r); w.Code >= 300 {
		t.Fatalf("compose: %d %s", w.Code, w.Body)
	}
	made("shop")
	r = f.post(f.owner, "/api/stacks", nil)
	r.Body = io.NopCloser(strings.NewReader(`{"name":"shop2","compose":{"compose":"services:\n  app:\n    image: nginx:1.27\n"}}`))
	r.ContentLength = -1
	r.Header.Set("Content-Type", "application/json")
	if w := f.send(r); w.Code >= 300 {
		t.Fatalf("api compose: %d %s", w.Code, w.Body)
	}
	made("shop2")
}

// Variables are part of what a plan reads: whoever changes one, of a stack or of
// all of them, is among its changers, and so is whoever saved the files before.
func TestEveryoneWhoChangedWhatAPlanReadsIsKept(t *testing.T) {
	for _, path := range []string{"/stacks/web/variables", "/variables"} {
		f := withStack(t)
		if err := f.s.Stacks.RecordChange("web", "sso:bob"); err != nil {
			t.Fatal(err)
		}
		r := f.post(f.owner, path, url.Values{"action": {"save"}, "name": {"IMAGE_TAG"}, "value": {"attacker"}})
		if w := f.send(r); w.Code >= 400 {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		if who, err := f.s.Stacks.Changers("web"); err != nil || !slices.Equal(who, []string{"local", "sso:bob"}) {
			t.Errorf("%s: %q %v", path, who, err)
		}
	}
}

// A global variable counts on a stack made after it too, until a deploy of that
// stack is approved; and a set that cannot be read is an error, not nobody.
func TestChangersOfAGlobalVariable(t *testing.T) {
	dir := t.TempDir()
	stacks, err := store.NewFSStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := stacks.RecordGlobalChange("sso:alice"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"one", "two"} {
		if _, err := stacks.Create(name, "// x\n"); err != nil {
			t.Fatal(err)
		}
	}
	if err := stacks.ChangesDeployed("one", time.Now()); err != nil {
		t.Fatal(err)
	}
	one, err1 := stacks.Changers("one")
	two, err2 := stacks.Changers("two")
	if err1 != nil || err2 != nil || len(one) != 0 || !slices.Equal(two, []string{"sso:alice"}) {
		t.Fatalf("%q %v %q %v", one, err1, two, err2)
	}
	if err := os.WriteFile(filepath.Join(dir, "global-changes.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if who, err := stacks.Changers("two"); err == nil {
		t.Fatalf("a set that cannot be read answered %q", who)
	}
}

// What an account's failing requests leave behind is limited, so that they push
// out nothing anyone did, its own included; past the limit it starts nothing.
func TestAFloodOfFailuresPushesNothingOut(t *testing.T) {
	f := withStack(t)
	f.s = remake(t, f.s, func(d *Deps) { d.Config.AuditMaxBytes = audit.MinMaxBytes })
	dir := f.s.Config.EffectiveAuditDir()
	f.send(withToken(f.token(t, "ci", auth.RoleDeployer), http.MethodPost, "/api/stacks/web/restart"))
	all := func() string {
		var b strings.Builder
		files, _ := filepath.Glob(filepath.Join(dir, "audit*"))
		for _, name := range files {
			raw, _ := os.ReadFile(name)
			b.Write(raw)
		}
		return b.String()
	}
	if !strings.Contains(all(), `"action":"stack.restart"`) {
		t.Fatal("the restart was not recorded: this test would prove nothing")
	}
	other := f.token(t, "other", auth.RoleDeployer)
	held := 0
	for range 2000 {
		if w := f.send(withToken(other, http.MethodPost, "/api/stacks/nope/stop")); w.Code == http.StatusTooManyRequests {
			held++
		}
	}
	if !strings.Contains(all(), `"action":"stack.restart"`) {
		t.Error("the restart is in no audit file")
	}
	if status := f.s.audit.Status(); held < 1900 || status.Throttled < 1900 {
		t.Errorf("held %d, left out %d", held, status.Throttled)
	}
}

// Whoever makes a stack from a recipe is among those who changed it.
func TestAStackFromARecipeRecordsItsMaker(t *testing.T) {
	f := withStack(t)
	r := f.post(f.owner, "/web/recipe-stacks/postgres", url.Values{"stack": {"pg"}, "port": {"5433"}, "dataVolume": {"pgdata"}, "password": {"pg-password"}})
	if w := f.send(r); w.Code >= 300 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if _, err := f.s.Stacks.Get("pg"); err != nil {
		t.Fatal(err)
	}
	who, err := f.s.Stacks.Changers("pg")
	if err != nil {
		t.Fatal(err)
	}
	if len(who) == 0 {
		t.Error("the local owner made the stack from a recipe and nobody is recorded as having changed it")
	}
}

func journals(dir string) string {
	var b strings.Builder
	files, _ := filepath.Glob(filepath.Join(dir, "audit*"))
	for _, name := range files {
		raw, _ := os.ReadFile(name)
		b.Write(raw)
	}
	return b.String()
}

// Failures are limited, not successes: none of the cheap requests that succeed
// pushes a deploy out of the audit log.
func TestADeployersSuccessesDoNotPushADeployOut(t *testing.T) {
	for _, c := range []struct{ name, path string }{
		{"validate the saved entrypoint", "/web/stacks/web/validate/saved"},
		{"discard a review", "/web/stacks/web/host/discard"},
		{"cancel", "/web/stacks/web/host/cancel"},
		{"check for updates", "/web/stacks/web/updates"},
		{"back up now", "/web/stacks/web/backups/run"},
		{"pull", "/web/stacks/web/git/pull"},
	} {
		f := withRealPkl(t)
		f.s = remake(t, f.s, func(d *Deps) { d.Config.AuditMaxBytes = audit.MinMaxBytes })
		dir := f.s.Config.EffectiveAuditDir()
		f.send(withToken(f.token(t, "ci", auth.RoleDeployer), http.MethodPost, "/api/stacks/web/restart"))
		if !strings.Contains(journals(dir), `"action":"stack.restart"`) {
			t.Fatal("the restart was not recorded: this test would prove nothing")
		}
		dee := f.session(t, "sso:dee", auth.RoleDeployer)
		sent, held, last := 0, 0, 0
		for ; sent < 1500 && strings.Contains(journals(dir), `"action":"stack.restart"`); sent++ {
			w := f.send(f.submit(dee, c.path, url.Values{}))
			if last = w.Code; last == http.StatusTooManyRequests {
				held++
			}
		}
		t.Logf("%s: sent %d, held %d, last answer %d", c.name, sent, held, last)
		if !strings.Contains(journals(dir), `"action":"stack.restart"`) {
			t.Errorf("%s: after %d requests of a deployer that were not held, the restart is in no audit file", c.name, sent)
		}
	}
}
