package server

import (
	"encoding/json"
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
	"testing"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/history"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// versionsOf is what the API lists of a stack, oldest first: "how from by changed".
func (f *changeFixture) versionsOf(stack string) (all []string) {
	f.t.Helper()
	var list struct {
		Versions []struct {
			How           string
			By            string
			From          int
			Changed_Files int
		}
		More bool
	}
	if err := json.Unmarshal([]byte(f.api(http.MethodGet, "/api/stacks/local/"+stack+"/versions", "", 200)), &list); err != nil {
		f.t.Fatal(err)
	}
	for _, v := range slices.Backward(list.Versions) {
		line := v.How + " " + v.By
		if v.From > 0 {
			line += fmt.Sprintf(" from %d", v.From)
		}
		all = append(all, strings.Join(strings.Fields(fmt.Sprintf("%s %d", line, v.Changed_Files)), " "))
	}
	return all
}

func (f *changeFixture) kept(stack string, want ...string) {
	f.t.Helper()
	if got := f.versionsOf(stack); !slices.Equal(got, want) {
		f.t.Fatalf("%s: %q, want %q", stack, got, want)
	}
}

// send posts what the owner's browser does with a page's own form.
func (f *changeFixture) posts(path string, form url.Values) *httptest.ResponseRecorder {
	f.t.Helper()
	return f.send(f.post(f.owner, path, form))
}

// outside changes a file of a stack as somebody without Brine does.
func (f *changeFixture) outside(stack, file, content string) {
	f.t.Helper()
	testutil.OK(f.t, os.WriteFile(filepath.Join(f.s.Config.DataDir, "stacks", stack, file), []byte(content), 0o600))
}

func TestEverySaveKeepsAVersion(t *testing.T) {
	f := newChangeFixture(t)
	put := url.Values{"pkl_content": {"// one\n"}}
	f.web(http.MethodPut, "/web/stacks/local/own", put)
	f.kept("own", "outside 1", "browser local 1")
	f.web(http.MethodPut, "/web/stacks/local/own", put)
	f.web(http.MethodPost, "/web/stacks/local/own/files", url.Values{"filename": {"more.pkl"}})
	f.web(http.MethodPut, "/web/stacks/local/own/files/more.pkl", url.Values{"pkl_content": {"// two\n"}})
	f.web(http.MethodPost, "/web/stacks/local/own/entrypoint", url.Values{"filename": {"more.pkl"}})
	f.web(http.MethodPost, "/web/stacks/local/own/entrypoint", url.Values{"filename": {"compose.pkl"}})
	f.web(http.MethodDelete, "/web/stacks/local/own/files/more.pkl", nil)
	browser := []string{"outside 1", "browser local 1", "browser local 1", "browser local 1", "browser local 0", "browser local 0", "browser local 1"}
	f.kept("own", browser...)
	f.api(http.MethodPut, "/api/stacks/local/own", `{"pkl_content":"// three\n"}`, 200)
	f.api(http.MethodPut, "/api/stacks/local/own/files/more.pkl", `{"content":"// four\n"}`, 204)
	f.api(http.MethodPost, "/api/stacks/local/own/entrypoint", `{"filename":"more.pkl"}`, 204)
	f.api(http.MethodPost, "/api/stacks/local/own/entrypoint", `{"filename":"compose.pkl"}`, 204)
	f.api(http.MethodDelete, "/api/stacks/local/own/files/more.pkl", "", 204)
	f.kept("own", append(browser, "api local 1", "api local 1", "api local 0", "api local 0", "api local 1")...)
	// Variables are no source.
	if w := f.posts("/stacks/local/own/variables", url.Values{"action": {"save"}, "name": {"TAG"}, "value": {"1"}}); w.Code >= 400 {
		t.Fatal(w.Code, w.Body)
	}
	if got := f.versionsOf("own"); len(got) != 12 {
		t.Fatal(got)
	}

	// A new stack has its first version, however it is made.
	f.web(http.MethodPost, "/web/stacks", url.Values{"name": {"fresh"}, "filename": {"compose.pkl", "more.pkl"}, "filecontent": {"// new\n", "// more\n"}})
	f.kept("fresh", "browser local 2")
	compose := "services:\n  app:\n    image: nginx:1.27\n"
	f.web(http.MethodPost, "/web/compose/stacks", url.Values{"name": {"shop"}, "compose": {compose}, "filecontent": {"// from compose\n"}})
	f.kept("shop", "browser local 1")
	f.api(http.MethodPost, "/api/stacks", `{"name":"shop2","compose":{"compose":"services:\n  app:\n    image: nginx:1.27\n"}}`, 201)
	f.kept("shop2", "api local 1")
	f.api(http.MethodPost, "/api/stacks", `{"name":"plain","pkl_content":"// plain\n"}`, 201)
	f.kept("plain", "api local 1")
	f.api(http.MethodPost, "/api/catalog/stacks", `{"source":"brine","app":"uptime-kuma","name":"kuma","values":{"port":"3999"}}`, 201)
	f.kept("kuma", "api local 1")
}

func TestReadAVersion(t *testing.T) {
	f := newChangeFixture(t)
	f.api(http.MethodPut, "/api/stacks/local/own/files/app.env", `{"content":"KEY=1"}`, 204)
	r := withToken(f.ownerToken, http.MethodPut, "/api/stacks/local/own/files/logo.bin")
	r.Header.Set("Content-Type", "application/octet-stream")
	r.Body = http.NoBody
	if w := f.send(r); w.Code != 204 {
		t.Fatal(w.Code, w.Body)
	}
	f.outside("own", "logo.bin", "\x00\xff")
	f.api(http.MethodPut, "/api/stacks/local/own/files/app.env", `{"content":"KEY=2"}`, 204)
	f.api(http.MethodGet, "/api/stacks/local/own/versions/2", "", 200, `"number":2`, `"how":"api"`, `"by":"local"`, `"entrypoint":"compose.pkl"`, `{"filename":"app.env","content":"KEY=1"}`)
	f.api(http.MethodGet, "/api/stacks/local/own/versions/5", "", 200, `{"filename":"logo.bin","content_base64":"AP8="}`, "KEY=2")
	f.api(http.MethodGet, "/api/stacks/local/own/versions?limit=1&skip=1", "", 200, `"number":4`, `"more":true`)
	f.api(http.MethodGet, "/api/stacks/local/own/versions?skip=4", "", 200, `"number":1`, `"more":false`)
	for _, path := range []string{"own/versions/6", "own/versions/0", "own/versions/x", "none/versions", "none/versions/1"} {
		f.api(http.MethodGet, "/api/stacks/local/"+path, "", 404)
	}
	f.api(http.MethodGet, "/api/stacks/local/web/versions", "", 409, "Git")
}

// saves are who and what made a stack's versions, oldest first.
func saves(t *testing.T, s *Server, stack string) (all []string) {
	t.Helper()
	st, err := s.Stacks.Get(store.StackID(stack))
	testutil.OK(t, err)
	versions, err := s.versions.List(t.Context(), st, 0, -1)
	testutil.OK(t, err)
	for _, v := range slices.Backward(versions) {
		all = append(all, strings.TrimSpace(string(v.How)+" "+v.By))
	}
	return all
}

var seenField = regexp.MustCompile(`name="seen" value="([0-9a-f]+)"`)

// review opens the review of a restore and returns the form it would send.
func (f *changeFixture) review(stack, version string, words ...string) url.Values {
	f.t.Helper()
	body := f.web(http.MethodGet, "/stacks/local/"+stack+"/restore?version="+version, nil, words...).Body.String()
	seen := seenField.FindStringSubmatch(body)
	if seen == nil {
		f.t.Fatalf("nothing to restore in: %s", body)
	}
	return url.Values{"version": {version}, "seen": {seen[1]}}
}

func TestRestoreAVersion(t *testing.T) {
	f := newChangeFixture(t)
	f.web(http.MethodPost, "/web/stacks/local/own/files", url.Values{"filename": {"more.pkl"}})
	f.web(http.MethodPost, "/web/stacks/local/own/entrypoint", url.Values{"filename": {"more.pkl"}})
	f.outside("own", "more.pkl", "// theirs\n")
	f.outside("own", "data.db", "a container's")
	form := f.review("own", "1", "They are kept as one first", "<code>more.pkl</code> → <code>compose.pkl</code>", "// theirs", "Nothing is deployed")
	w := f.posts("/stacks/local/own/restore", form)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/stacks/local/own?tab=history" {
		t.Fatal(w.Code, w.Body)
	}
	f.kept("own", "outside 1", "browser local 1", "browser local 0", "outside 1", "restore local from 1 1")
	files, err := f.s.Stacks.Source("own")
	st, _ := f.s.Stacks.Get("own")
	if err != nil || len(files) != 1 || files["compose.pkl"] != changeRecipe || st.EffectiveEntrypoint() != "compose.pkl" {
		t.Fatalf("%q, %q, %v", files, st.EffectiveEntrypoint(), err)
	}
	if b, _ := os.ReadFile(filepath.Join(f.s.Config.DataDir, "stacks", "own", "data.db")); string(b) != "a container's" {
		t.Fatalf("%q", b)
	}
	// Nothing deploys it on its own, the page offers Plan, and it is the person's change.
	if held := f.s.deploys.Requests.AgentSourceHeld("own"); held == nil || !strings.Contains(held.Error(), "was restored") {
		t.Fatal(held)
	}
	f.web(http.MethodGet, "/stacks/local/own", nil, `id="stack-restored-source"`)
	if who, err := f.s.Stacks.Changers("own"); err != nil || !slices.Contains(who, "local") {
		t.Fatal(who, err)
	}
	if records, err := f.s.deploys.Records("own"); err != nil || len(records) != 0 {
		t.Fatalf("a restore sent %d requests, %v", len(records), err)
	}
	// Version 4 has what was not a version before.
	f.api(http.MethodGet, "/api/stacks/local/own/versions/4", "", 200, "// theirs")

	// The same files again are nothing to restore.
	f.web(http.MethodGet, "/stacks/local/own/restore?version=1", nil, "already as they were")
	page, err := f.s.audit.Read("stack.restore", 0, 10)
	if err != nil || len(page.Entries) != 1 || page.Entries[0].Stack != "own" {
		t.Fatalf("%+v, %v", page, err)
	}
}

// Whatever changed since the review, nothing is restored.
func TestRestoreIsOfWhatWasReviewed(t *testing.T) {
	f := newChangeFixture(t)
	f.web(http.MethodPut, "/web/stacks/local/own", url.Values{"pkl_content": {"// one\n"}})
	for what, change := range map[string]func(form url.Values){
		"a file outside":    func(url.Values) { f.outside("own", "compose.pkl", "// theirs\n") },
		"a new file":        func(url.Values) { f.outside("own", "x.pkl", "") },
		"another version":   func(form url.Values) { form.Set("version", "2") },
		"no review":         func(form url.Values) { form.Del("seen") },
		"a file of its own": func(url.Values) { f.api(http.MethodPut, "/api/stacks/local/own", `{"pkl_content":"// saved\n"}`, 200) },
	} {
		form := f.review("own", "1")
		change(form)
		before, _ := f.s.Stacks.SourceDigest("own")
		w := f.posts("/stacks/local/own/restore", form)
		after, _ := f.s.Stacks.SourceDigest("own")
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "Nothing was restored") || before != after {
			t.Errorf("%s: %d, changed %v: %s", what, w.Code, before != after, w.Body)
		}
	}
	// A file that is not the stack's own is not written over.
	f.web(http.MethodPost, "/web/stacks/local/own/files", url.Values{"filename": {"app.env"}})
	f.web(http.MethodDelete, "/web/stacks/local/own/files/app.env", nil)
	versions := f.versionsOf("own")
	f.outside("own", "app.env", "a container's")
	before, _ := f.s.Stacks.SourceDigest("own")
	w := f.posts("/stacks/local/own/restore", f.review("own", string(rune('0'+len(versions)-1))))
	after, _ := f.s.Stacks.SourceDigest("own")
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "they are as they were") || before != after {
		t.Fatal(w.Code, w.Body)
	}
	f.kept("own", versions...)
}

func TestClearHistory(t *testing.T) {
	f := newChangeFixture(t)
	for _, content := range []string{"// one\n", "// two\n"} {
		f.web(http.MethodPut, "/web/stacks/local/own", url.Values{"pkl_content": {content}})
	}
	f.outside("own", "compose.pkl", "// theirs\n")
	w := f.web(http.MethodPost, "/web/stacks/local/own/versions/clear", nil, "History cleared")
	if w.Header().Get("HX-Trigger") != "load-history" {
		t.Fatal(w.Header())
	}
	f.kept("own", "outside 1")
	f.api(http.MethodGet, "/api/stacks/local/own/versions/4", "", 200, "// theirs")
	page, err := f.s.audit.Read("stack.history.clear", 0, 10)
	if err != nil || len(page.Entries) != 1 {
		t.Fatalf("%+v, %v", page, err)
	}
}

func TestWhoMayReadRestoreAndClear(t *testing.T) {
	f := newChangeFixture(t)
	f.web(http.MethodPut, "/web/stacks/local/own", url.Values{"pkl_content": {"// one\n"}})
	form := f.review("own", "1")
	viewer, deployer := f.session(t, "sso:vera", auth.RoleViewer), f.session(t, "sso:dan", auth.RoleDeployer)
	post := func(p principal, csrf bool, path string) *http.Request {
		r := f.post(p, path, form)
		if !csrf {
			r.Header.Del("X-CSRF-Token")
		}
		return r
	}
	reads := []string{"/api/stacks/local/own/versions", "/api/stacks/local/own/versions/1", "/web/stacks/local/own/versions/1", "/web/stacks/local/own/versions/1?against=now"}
	changes := []string{"/stacks/local/own/restore", "/web/stacks/local/own/versions/clear"}
	code := func(what string, r *http.Request, want ...int) {
		t.Helper()
		if w := f.send(r); !slices.Contains(want, w.Code) || strings.Contains(w.Body.String(), "// one") && w.Code >= 300 {
			t.Errorf("%s %s %s: %d %s", what, r.Method, r.URL, w.Code, w.Body)
		}
	}
	for _, path := range reads {
		code("signed out", fixtureRequest(http.MethodGet, path, ""), 401, 303, 302)
		code("a viewer", f.as(viewer, false, http.MethodGet, path), 403)
		code("a deployer", f.as(deployer, false, http.MethodGet, path), 200)
		code("a token", withToken(f.ownerToken, http.MethodGet, path), 200)
		code("another stack", f.as(f.owner, false, http.MethodGet, strings.Replace(path, "/own/", "/none/", 1)), 404)
	}
	review := "/stacks/local/own/restore?version=1"
	code("signed out", fixtureRequest(http.MethodGet, review, ""), 401, 303, 302)
	for _, p := range []principal{viewer, deployer} {
		code("not an owner", f.as(p, false, http.MethodGet, review), 403)
	}
	code("a token", withToken(f.ownerToken, http.MethodGet, review), 403)
	code("a stack from Git", f.as(f.owner, false, http.MethodGet, "/stacks/local/web/restore?version=1"), 409)
	for _, path := range changes {
		code("signed out", fixtureRequest(http.MethodPost, path, form.Encode()), 401, 303, 302, 403)
		code("a viewer", post(viewer, true, path), 403)
		code("a deployer", post(deployer, true, path), 403)
		code("no CSRF token", post(f.owner, false, path), 403)
		token := withToken(f.ownerToken, http.MethodPost, path)
		code("a token", token, 403)
		code("another stack", post(f.owner, true, strings.Replace(path, "/own/", "/none/", 1)), 404)
		code("a stack from Git", post(f.owner, true, strings.Replace(path, "/own/", "/web/", 1)), 409)
	}
	f.kept("own", "outside 1", "browser local 1")
}

func TestHistoryGoesWithItsStack(t *testing.T) {
	f := newChangeFixture(t)
	folders := func() []string {
		all, _ := filepath.Glob(filepath.Join(f.s.Config.DataDir, "history", "own-*"))
		return all
	}
	f.web(http.MethodPut, "/web/stacks/local/own", url.Values{"pkl_content": {"// one\n"}})
	f.web(http.MethodGet, "/stacks/local/own", nil, "The history of its files is deleted too.")
	if body := f.web(http.MethodGet, "/stacks/local/web", nil).Body.String(); strings.Contains(body, "history of its files") || strings.Contains(body, `id="stack-restore-button"`) {
		t.Error("a stack from Git speaks of a history")
	}
	if len(folders()) != 1 {
		t.Fatal(folders())
	}
	f.api(http.MethodDelete, "/api/stacks/local/own", "", 204)
	if len(folders()) != 0 {
		t.Fatal(folders())
	}
	// Also where the stack can no longer be read.
	f.api(http.MethodPost, "/api/stacks", `{"name":"own","pkl_content":"// again\n"}`, 201)
	f.kept("own", "api local 1")
	testutil.OK(t, os.Remove(filepath.Join(f.s.Config.DataDir, "stacks", "own", "meta.json")))
	f.api(http.MethodDelete, "/api/stacks/local/own", `{"confirm":"own"}`, 204)
	if len(folders()) != 0 {
		t.Fatal(folders())
	}
}

// Without a history, or with one that cannot be read, saves go on.
func TestHistoryThatIsOffOrUnreadable(t *testing.T) {
	f := newChangeFixture(t)
	save := func(content string) {
		t.Helper()
		f.web(http.MethodPut, "/web/stacks/local/own", url.Values{"pkl_content": {content}})
	}
	save("// one\n")
	heads, _ := filepath.Glob(filepath.Join(f.s.Config.DataDir, "history", "own-*", "1", "HEAD"))
	testutil.OK(t, os.Rename(heads[0], heads[0]+".away"))
	save("// two\n")
	f.api(http.MethodGet, "/api/stacks/local/own/versions", "", 500, "history_unreadable")
	form := url.Values{"version": {"1"}, "seen": {"x"}}
	if w := f.posts("/stacks/local/own/restore", form); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "cannot be read") {
		t.Fatal(w.Code, w.Body)
	}
	testutil.OK(t, os.Rename(heads[0]+".away", heads[0]))
	save("// three\n")
	f.kept("own", "outside 1", "browser local 1", "outside 1", "browser local 1")

	old := filepath.Join(t.TempDir(), "git")
	testutil.OK(t, os.WriteFile(old, []byte("#!/bin/sh\necho 'git version 2.30.1'\n"), 0o700))
	f.s.Git.Binary = old
	*f.s.versions = *history.Open(t.Context(), f.s.Config.DataDir, f.s.Stacks, f.s.Git)
	save("// four\n")
	f.api(http.MethodGet, "/api/stacks/local/own/versions", "", 503, "history_off")
	if err := f.s.versions.Available(t.Context()); !errors.Is(err, history.ErrOff) {
		t.Fatal(err)
	}
}
