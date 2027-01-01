package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/catalog"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/secrets"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

// crossed is a Brine with two stacks whose names and IDs are crossed: the stack
// a is in the folder b, and b in a.
func crossed(t *testing.T) *classFixture {
	t.Helper()
	f := newClassFixture(t)
	made := time.Now().UTC()
	testutil.Stacks(t, f.s.Config.DataDir, &store.Stack{ID: "b", Name: "a", CreatedAt: made}, &store.Stack{ID: "a", Name: "b", CreatedAt: made})
	return f
}

// answered sends what the signed-in owner asks, which must be done.
func answered(t *testing.T, f *classFixture, method, path, contentType, body string) string {
	t.Helper()
	r := f.post(f.owner, path, nil)
	r.Method, r.Body, r.ContentLength = method, io.NopCloser(strings.NewReader(body)), int64(len(body))
	r.Header.Set("Content-Type", contentType)
	w := f.send(r)
	if w.Code >= 400 || strings.Contains(w.Body.String(), "ui-alert-wrong") {
		t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
	}
	return w.Body.String()
}

const asForm, asJSON = "application/x-www-form-urlencoded", "application/json"

func TestWhatIsAskedByNameActsOnThatStackOnly(t *testing.T) {
	t.Parallel()
	f := crossed(t)
	ctx := context.Background()
	stacks := f.s.Stacks
	variables := f.s.Agent.Dill().Variables
	read := func(id store.StackID) string {
		t.Helper()
		text, err := stacks.ReadPkl(id)
		testutil.OK(t, err)
		return text
	}
	own := func(id store.StackID) map[string]string {
		t.Helper()
		_, values, err := variables.Snapshot(id)
		testutil.OK(t, err)
		return values
	}
	versions := func(id store.StackID) int {
		t.Helper()
		st, err := stacks.Get(id)
		testutil.OK(t, err)
		list, err := f.s.versions.List(ctx, st, 0, 10)
		testutil.OK(t, err)
		return len(list)
	}

	answered(t, f, http.MethodPut, "/web/stacks/local/a", asForm, url.Values{"pkl_content": {"// of a\n"}}.Encode())
	if read("b") != "// of a\n" || read("a") != "name = \"b\"\n" {
		t.Fatalf("saved: %q %q", read("b"), read("a"))
	}
	if versions("b") == 0 || versions("a") != 0 {
		t.Fatalf("versions: %d %d", versions("b"), versions("a"))
	}
	answered(t, f, http.MethodPost, "/stacks/local/a/variables", asForm, url.Values{"name": {"PORT"}, "value": {"1"}, "action": {"save"}}.Encode())
	if own("b")["PORT"] != "1" || len(own("a")) != 0 {
		t.Fatalf("variables: %v %v", own("b"), own("a"))
	}
	got := answered(t, f, http.MethodGet, "/api/stacks/local/a", asJSON, "")
	if !strings.Contains(got, `"name":"a"`) || !strings.Contains(got, "// of a") {
		t.Fatal(got)
	}

	answered(t, f, http.MethodPost, "/api/groups", asJSON, `{"name":"g","stacks":["local/a"]}`)
	groups, err := f.s.groups.List()
	testutil.OK(t, err)
	if len(groups) != 1 || len(groups[0].Stacks) != 1 || groups[0].Stacks[0].Stack != "b" || groups[0].Stacks[0].Name != "a" {
		t.Fatalf("group: %+v", groups)
	}

	answered(t, f, http.MethodPost, "/api/routines", asJSON, `{"name":"r","steps":[{"action":"start","on":["local/a"]}]}`)
	saved, err := f.s.routines.List()
	testutil.OK(t, err)
	if len(saved) != 1 || len(saved[0].Routine.Steps[0].On) != 1 || saved[0].Routine.Steps[0].On[0].Stack != "b" {
		t.Fatalf("routine: %+v", saved)
	}

	created := time.Unix(2, 0)
	if got := webhookStackID(&store.Stack{ID: "b", Name: "a", CreatedAt: created}); got != webhooks.StackID("b", created) || got == webhooks.StackID("a", created) {
		t.Fatal("a stack's triggers are not those of its ID")
	}

	// Records kept by ID are each their own stack's.
	unlock := f.s.Agent.Dill().LockStack("b")
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	other, err := f.s.Agent.Dill().LockStackContext(short, "a")
	testutil.OK(t, err)
	other()
	if _, err := f.s.Agent.Dill().LockStackContext(short, "b"); err == nil {
		t.Fatal("a held stack was locked again")
	}
	unlock()
	testutil.OK(t, f.s.catalogs.SaveTie("b", catalog.Tie{App: "of-a"}))
	testutil.OK(t, f.s.catalogs.SaveTie("a", catalog.Tie{App: "of-b"}))
	testutil.OK(t, f.s.catalogs.DropTie("b"))
	if tie, ok, err := f.s.catalogs.Tie("a", time.Time{}); err != nil || !ok || tie.App != "of-b" {
		t.Fatalf("tie: %+v %v %v", tie, ok, err)
	}
	since := time.Unix(1, 0)
	token := auth.Proposal{Stacks: []auth.BoundStack{{ID: "b", Name: "a", Made: since}}}
	if !token.Covers("b", since) || token.Covers("a", since) {
		t.Fatal("a token's stack is not the one of its ID")
	}
	bound := f.s.secrets.Store
	testutil.OK(t, bound.Set("b", "db", 0, "admin", &secretfiles.Binding{Connection: "vault", Kind: secrets.KindVault, Path: "app/db", Key: "password"}))
	if other, err := bound.Load("a"); err != nil || len(other.Bindings) != 0 {
		t.Fatalf("bindings of b: %+v %v", other, err)
	}
	records := f.s.deploys.Requests.Store
	for id, name := range map[store.StackID]string{"a": "b", "b": "a"} {
		rec := &hostdeploy.Record{Version: 1, RequestID: strings.Repeat(string(id), 32), Stack: name, StackID: id, Host: hostdeploy.LocalHost,
			Action: hostdeploy.ActionUp, State: hostdeploy.StateReviewed}
		testutil.OK(t, records.Save(rec))
	}
	for id, name := range map[store.StackID]string{"a": "b", "b": "a"} {
		if list, err := records.List(id); err != nil || len(list) != 1 || list[0].Stack != name {
			t.Fatalf("records of %s: %+v %v", id, list, err)
		}
	}

	answered(t, f, http.MethodDelete, "/api/stacks/local/a", asJSON, "")
	if _, err := stacks.Find("", "a"); !errors.Is(err, store.ErrStackNotFound) {
		t.Fatal(err)
	}
	if st, err := stacks.Find("", "b"); err != nil || st.ID != "a" || read("a") != "name = \"b\"\n" {
		t.Fatal("the other stack was touched", err)
	}
	if list, err := records.List("a"); err != nil || len(list) != 1 {
		t.Fatalf("records of the other stack: %v %v", list, err)
	}

	// Made again, it starts clean.
	stacks.SetNewID(func(string) store.StackID { return "again" })
	made, err := stacks.Create("a", "// new\n")
	testutil.OK(t, err)
	if made.ID == "a" || made.ID == "b" || len(own(made.ID)) != 0 || versions(made.ID) != 0 {
		t.Fatalf("made again as %s: %v, %d versions", made.ID, own(made.ID), versions(made.ID))
	}
}

// A new stack's ID is inside Brine only: no page or answer carries it, apart
// from the audit log's, which records it beside the name.
func TestNoAnswerShowsAStacksID(t *testing.T) {
	t.Parallel()
	f := newClassFixture(t)
	// The server of a test names a stack's folder after it; this one is given an
	// ID as Brine makes them, which no page shows by chance.
	f.s.Stacks.SetNewID(func(string) store.StackID { return "_0123456789abcdef0123456789abcdef" })
	answered(t, f, http.MethodPost, "/api/stacks", asJSON, `{"name":"web","pkl_content":"// web\n"}`)
	st, err := f.s.Stacks.Find("", "web")
	testutil.OK(t, err)
	id := string(st.ID)
	answered(t, f, http.MethodPut, "/web/stacks/local/web", asForm, url.Values{"pkl_content": {"// two\n"}}.Encode())
	answered(t, f, http.MethodPost, "/stacks/local/web/variables", asForm, url.Values{"name": {"PORT"}, "value": {"1"}, "action": {"save"}}.Encode())
	answered(t, f, http.MethodPost, "/api/groups", asJSON, `{"name":"g","stacks":["local/web"]}`)

	var paths []string
	testutil.OK(t, chi.Walk(f.s.mux, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if method == http.MethodGet && !strings.HasPrefix(route, "/static/") && !strings.Contains(route, "audit") {
			path := strings.NewReplacer("{name}", "web", "{n}", "1", "{id}", "1", "{number}", "1", "{version}", "1", "*", "compose.pkl").Replace(route)
			if !strings.Contains(path, "{") {
				paths = append(paths, path)
			}
		}
		return nil
	}))
	for _, path := range paths {
		w := f.send(f.as(f.owner, true, http.MethodGet, path))
		// The API's pkl_path is the file's real place, in the folder of the ID.
		body := strings.ReplaceAll(w.Body.String(), filepath.Dir(st.PklPath), "")
		if strings.Contains(body, id) || strings.Contains(w.Header().Get("Location"), id) {
			t.Errorf("GET %s shows the ID", path)
		}
	}
	if len(paths) < 40 {
		t.Fatalf("only %d pages were asked for", len(paths))
	}
}
