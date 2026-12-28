package web

import (
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// A stack whose host is gone moves to another one with its recipe, after its
// name is typed; nothing else about the old host is claimed.
func TestMoveAStackOffALostHost(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	testutil.OK(t, r.store.SetHost("web", "h1"))
	move := func(confirm string) string {
		return r.post("/web/stacks/local/web/host", url.Values{"host": {"h2"}, "move": {"1"}, "confirm": {confirm}}).Body.String()
	}
	bound := func() string {
		stack, err := r.store.Get("web")
		if err != nil {
			t.Fatal(err)
		}
		return stack.Host
	}
	offered := func() bool { return strings.Contains(forgetPage(t, r), "<span>Move to another host</span>") }
	if body := move("web"); offered() || bound() != "h1" || !strings.Contains(body, "is connected") {
		t.Fatalf("connected host: %s", body)
	}
	unresolved := &hostdeploy.Record{RequestID: "0123456789abcdef0123456789abcdef", Stack: "web", StackID: "web", Host: "h1",
		State: hostdeploy.StateSending, CreatedAt: time.Now().UTC()}
	testutil.OK(t, r.svc.Store.Save(unresolved))
	// While the host is paired it may still answer.
	r.dir.Listed[0].Connected = false
	if move("web"); offered() || bound() != "h1" {
		t.Fatal("moved over a request the paired host may answer")
	}
	r.dir.Listed = r.dir.Listed[1:]
	if !offered() {
		t.Fatal("not offered for a removed host")
	}
	if move("wrong"); bound() != "h1" {
		t.Fatal("moved without the typed name")
	}
	// Only the owner with a browser session and its CSRF token.
	if w := r.do("POST", "/web/stacks/local/web/host", nil, url.Values{"host": {"h2"}, "move": {"1"}, "confirm": {"web"}}); w.Code < 300 || bound() != "h1" {
		t.Fatalf("signed out: %d", w.Code)
	}
	if body := move("web"); bound() != "h2" || !strings.Contains(body, "Target changed") {
		t.Fatalf("move: %s", body)
	}
	if got, err := r.svc.Store.Load("web", unresolved.RequestID); err != nil || !got.HostGone || got.State != hostdeploy.StateSending || got.Outcome != "" {
		t.Fatalf("the old request: %+v %v", got, err)
	}
	if got, err := r.handler.Deploys.Unresolved("web"); err != nil || got {
		t.Fatalf("still blocked: %v %v", got, err)
	}
	// The history still lists what went to the old host, which holds up nothing.
	if body := r.do("GET", "/web/stacks/local/web/host/history", r.session, nil).Body.String(); !strings.Contains(body, `data-host-record="`+unresolved.RequestID) || !strings.Contains(body, "stays unknown") || strings.Contains(body, stillBlocked) || strings.Contains(body, "data-blocks") {
		t.Fatalf("history: %s", body)
	}
	if content, err := r.store.ReadPkl("web"); err != nil || content == "" {
		t.Fatal("the recipe was not kept", err)
	}
}

// Git auto-deploy would send to the new host with nobody looking.
func TestMoveTurnsGitAutoDeployOff(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	repo := testutil.Repo(t, r.store, "app")
	testutil.Write(t, filepath.Join(repo, "compose.pkl"), "x")
	if _, err := r.store.CreateFromGit("app", "", "app", &store.GitSource{URL: "https://example.invalid/app.git", Branch: "main", AutoDeploy: true}, ""); err != nil {
		t.Fatal(err)
	}
	testutil.OK(t, r.store.SetHost("app", "gone"))
	body := r.post("/web/stacks/local/app/host", url.Values{"host": {"h1"}, "move": {"1"}, "confirm": {"app"}}).Body.String()
	stack, err := r.store.Get("app")
	if err != nil || stack.Host != "h1" || stack.Git.AutoDeploy || !strings.Contains(body, "auto-deploy is now off") {
		t.Fatalf("%+v %v %s", stack, err, body)
	}
}
