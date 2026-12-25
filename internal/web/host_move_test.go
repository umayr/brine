package web

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// A stack whose host is gone moves to another one with its recipe, after its
// name is typed; nothing else about the old host is claimed.
func TestMoveAStackOffALostHost(t *testing.T) {
	r := newDeployRig(t)
	if err := r.store.SetHost("web", "h1"); err != nil {
		t.Fatal(err)
	}
	move := func(confirm string) string {
		return r.post("/web/stacks/web/host", url.Values{"host": {"h2"}, "move": {"1"}, "confirm": {confirm}}).Body.String()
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
	unresolved := &hostdeploy.Record{RequestID: "0123456789abcdef0123456789abcdef", Stack: "web", Host: "h1",
		State: hostdeploy.StateSending, CreatedAt: time.Now().UTC()}
	if err := r.svc.Store.Save(unresolved); err != nil {
		t.Fatal(err)
	}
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
	if w := r.do("POST", "/web/stacks/web/host", nil, url.Values{"host": {"h2"}, "move": {"1"}, "confirm": {"web"}}); w.Code < 300 || bound() != "h1" {
		t.Fatalf("signed out: %d", w.Code)
	}
	if body := move("web"); bound() != "h2" || !strings.Contains(body, "Target changed") {
		t.Fatalf("move: %s", body)
	}
	if got, err := r.svc.Store.Load("web", unresolved.RequestID); err != nil || !got.HostGone || got.State != hostdeploy.StateSending || got.Outcome != "" {
		t.Fatalf("the old request: %+v %v", got, err)
	}
	if got, err := r.handler.deploys.Unresolved("web"); err != nil || got {
		t.Fatalf("still blocked: %v %v", got, err)
	}
	// The history still lists what went to the old host, so it names none.
	if body := r.do("GET", "/web/stacks/web/host/history", r.session, nil).Body.String(); !strings.Contains(body, ">Requests</h3>") {
		t.Fatalf("history: %s", body)
	}
	if content, err := r.store.ReadPkl("web"); err != nil || content == "" {
		t.Fatal("the recipe was not kept", err)
	}
}

// Git auto-deploy would send to the new host with nobody looking.
func TestMoveTurnsGitAutoDeployOff(t *testing.T) {
	r := newDeployRig(t)
	repo, err := r.store.RepoDir("app")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "compose.pkl"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.CreateFromGit("app", &store.GitSource{URL: "https://example.invalid/app.git", Branch: "main", AutoDeploy: true}, ""); err != nil {
		t.Fatal(err)
	}
	if err := r.store.SetHost("app", "gone"); err != nil {
		t.Fatal(err)
	}
	body := r.post("/web/stacks/app/host", url.Values{"host": {"h1"}, "move": {"1"}, "confirm": {"app"}}).Body.String()
	stack, err := r.store.Get("app")
	if err != nil || stack.Host != "h1" || stack.Git.AutoDeploy || !strings.Contains(body, "auto-deploy is now off") {
		t.Fatalf("%+v %v %s", stack, err, body)
	}
}
