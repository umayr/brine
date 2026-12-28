package web

import (
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/testutil"
)

func forgetPage(t *testing.T, r *deployRig) string {
	t.Helper()
	w := r.do("GET", "/stacks/local/web", r.session, nil)
	if w.Code != 200 {
		t.Fatalf("page: %d %s", w.Code, w.Body)
	}
	return w.Body.String()
}

// Forget replaces Delete only while the stack's host cannot answer one.
func TestStackPageOffersForgetOnlyWithoutItsHost(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	testutil.OK(t, r.store.SetHost("web", "h1"))
	offered := func() bool { return strings.Contains(forgetPage(t, r), "<span>Forget this stack</span>") }
	if offered() {
		t.Fatal("offered for a connected host")
	}
	unresolved := &hostdeploy.Record{RequestID: "0123456789abcdef0123456789abcdef", Stack: "web", StackID: "web", Host: "h1",
		State: hostdeploy.StateSending, CreatedAt: time.Now().UTC()}

	r.dir.Listed[0].Connected = false
	if !offered() {
		t.Fatal("not offered for a disconnected host")
	}
	r.dir.Listed[0].Connected, r.dir.Listed[0].Refused = true, "synthetic refusal"
	if !offered() {
		t.Fatal("not offered for a refused host")
	}
	testutil.OK(t, r.svc.Store.Save(unresolved))
	if offered() {
		t.Fatal("offered over an unresolved request while the host is paired")
	}
	r.dir.Listed = r.dir.Listed[1:]
	body := forgetPage(t, r)
	if !strings.Contains(body, "<span>Forget this stack</span>") || !strings.Contains(body, "A request for this stack has no final answer") ||
		!strings.Contains(body, "Brine cannot tell what is running there") {
		t.Fatalf("removed host with an unresolved request: %s", body)
	}
}

// A forgotten stack's request does not block a new stack of the same name.
func TestAForgottenStacksRequestDoesNotBlockItsName(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	if err := r.svc.Store.Save(&hostdeploy.Record{RequestID: "0123456789abcdef0123456789abcdef", Stack: "web", StackID: "web", Host: "h1",
		State: hostdeploy.StateSending, CreatedAt: time.Now().Add(-time.Hour).UTC()}); err != nil {
		t.Fatal(err)
	}
	if got, err := r.handler.Deploys.Unresolved("web"); err != nil || got {
		t.Fatalf("unresolved=%v err=%v", got, err)
	}
}
