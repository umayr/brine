package web

import (
	"bytes"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// reliabilityRig is a stack on a paired host whose agent checks storage.
func reliabilityRig(t *testing.T) (*deployRig, *webhooks.Service) {
	t.Helper()
	r := rollbackRig(t, "paired")
	r.host.Actions = []string{"up", "start", "stop", "restart", "recover"}
	r.host.Features = []agentapi.Feature{agentapi.Feature_FEATURE_STORAGE}
	r.dir.Listed[0].Description = &agentapi.DescribeResponse{Features: r.host.Features}
	svc, err := webhooks.Open(webhooks.Config{Directory: t.TempDir() + "/hooks", EncryptionKey: bytes.Repeat([]byte("k"), 32)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	r.handler.EnableWebhooks(svc, &backupFixtureDispatcher{})
	return r, svc
}

func (r *deployRig) stack(t *testing.T) *store.Stack {
	t.Helper()
	st, err := r.store.Get("web")
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestReliabilitySettings(t *testing.T) {
	r, svc := reliabilityRig(t)
	const all, own = "/settings/reliability", "/web/stacks/web/reliability"
	ctx := t.Context()
	st := r.stack(t)
	id := webhooks.StackID(st.Name, st.CreatedAt)
	form := url.Values{"start_held": {"on"}, "alert_minutes": {"20"}, "restart": {"on"}, "minutes": {"7"}, "tries": {"2"}}
	mine := url.Values{"start_held": {"off"}, "restart": {""}, "minutes": {"9"}}
	defaults := webhooks.Reliability{StartHeld: true, AlertMinutes: 10, Minutes: 5, Tries: 3}

	noCSRF := map[string]string{"Cookie": r.session["Cookie"]}
	for who, headers := range map[string]map[string]string{"signed out": nil, "token": hostsBearer(), "no CSRF": noCSRF} {
		if w := r.do("POST", all, headers, form); w.Code < 300 {
			t.Errorf("%s, all stacks: %d", who, w.Code)
		}
		if w := r.do("POST", own, headers, mine); w.Code < 300 {
			t.Errorf("%s, one stack: %d", who, w.Code)
		}
	}
	if w := r.do("GET", all, nil, nil); w.Code < 300 {
		t.Errorf("signed out read: %d", w.Code)
	}
	if w := r.post("/web/stacks/other/reliability", mine); w.Code != 404 {
		t.Errorf("another stack: %d", w.Code)
	}
	for name, value := range map[string]string{"minutes": "0", "tries": "11", "alert_minutes": "many"} {
		bad := url.Values{}
		for k, v := range form {
			bad[k] = v
		}
		bad.Set(name, value)
		if w := r.post(all, bad); !strings.Contains(w.Body.String(), "Nothing was changed") {
			t.Errorf("%s %s: %s", name, value, w.Body.String())
		}
	}
	for _, bad := range []url.Values{{"restart": {"maybe"}}, {"minutes": {"-1"}}, {"tries": {"x"}}} {
		if w := r.post(own, bad); !strings.Contains(w.Body.String(), "Nothing was changed") {
			t.Errorf("%v: %s", bad, w.Body.String())
		}
	}
	if got, err := svc.Reliability(ctx); err != nil || got != defaults {
		t.Fatalf("a refused request saved %+v: %v", got, err)
	}
	if got, err := svc.StackReliability(ctx, id); err != nil || got != (webhooks.StackReliability{}) {
		t.Fatalf("a refused request saved %+v: %v", got, err)
	}

	if w := r.post(all, form); w.Code != 200 || !strings.Contains(w.Body.String(), "Saved") {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	if w := r.post(own, mine); w.Code != 200 {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	base, _ := svc.Reliability(ctx)
	over, _ := svc.StackReliability(ctx, id)
	if got := base.Over(over); got != (webhooks.Reliability{AlertMinutes: 20, Restart: true, Minutes: 9, Tries: 2}) {
		t.Fatalf("the stack follows %+v", got)
	}
	if body := r.do("GET", all, r.session, nil).Body.String(); !strings.Contains(body, `value="20"`) {
		t.Errorf("page: %s", body)
	}
}

func TestReliabilityNeedsWebhooks(t *testing.T) {
	r := newDeployRig(t)
	if w := r.post("/settings/reliability", url.Values{"minutes": {"5"}}); w.Code < 300 {
		t.Errorf("all stacks: %d", w.Code)
	}
	if w := r.post("/web/stacks/web/reliability", nil); !strings.Contains(w.Body.String(), "not started with --webhooks-enabled") {
		t.Errorf("one stack: %s", w.Body.String())
	}
}

// Brine starts and restarts by itself only what a person deployed, did not stop
// and could restart now.
func TestMayKeep(t *testing.T) {
	r, _ := reliabilityRig(t)
	deploy := func(action string) { t.Helper(); r.apply(t, r.plan(url.Values{"action": {action}})) }
	may := func() error { _, err := r.handler.MayKeep(t.Context(), r.stack(t)); return err }
	if err := may(); !errors.Is(err, errNeverDeployed) {
		t.Fatal("never deployed:", err)
	}
	deploy("up")
	if err := may(); err != nil {
		t.Fatal("deployed:", err)
	}
	applies := r.host.Applies
	if err := r.handler.Keep(t.Context(), "web", hostdeploy.ActionRestart, []string{"web"}); err != nil || r.host.Applies != applies+1 {
		t.Fatal("restart:", err)
	}
	if err := may(); err != nil {
		t.Fatal("after its own restart:", err)
	}

	r.host.Features = nil
	if err := may(); !errors.Is(err, errNoStorageCheck) {
		t.Error("an older agent:", err)
	}
	r.host.Features = []agentapi.Feature{agentapi.Feature_FEATURE_STORAGE}
	r.svc.Moving = func(string) error { return hostdeploy.ErrStackMoving }
	if err := may(); !errors.Is(err, hostdeploy.ErrStackMoving) {
		t.Error("moving:", err)
	}
	r.svc.Moving = nil

	deploy("stop")
	if err := may(); !errors.Is(err, ErrStoppedByPerson) {
		t.Error("stopped:", err)
	}
	deploy("up")
	r.host.Outcome = "unknown"
	deploy("restart")
	if err := may(); !errors.Is(err, errUnresolved) {
		t.Error("unknown outcome:", err)
	}
}

func TestAgentSourceIsNotKept(t *testing.T) {
	r, _ := reliabilityRig(t)
	r.apply(t, r.plan(url.Values{"action": {"up"}}))
	if err := r.store.MarkAgentSource("web", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := r.handler.MayKeep(t.Context(), r.stack(t)); err == nil {
		t.Error("an unreviewed source may be started")
	}
}

// Only a person's review of a whole deploy recreates what did not change.
func TestRecreateIsReviewed(t *testing.T) {
	r, _ := reliabilityRig(t)
	if body := r.plan(url.Values{"action": {"up"}}); strings.Contains(body, "data-host-recreates") || r.lastPlanned().GetForceRecreate() {
		t.Fatal("recreating was on by default")
	}
	body := r.plan(url.Values{"action": {"up"}, "recreate": {"on"}})
	if !strings.Contains(body, "data-host-recreates") || !r.lastPlanned().GetForceRecreate() {
		t.Fatalf("review: %s", body)
	}
	if r.apply(t, body); !r.host.Applied.GetRequest().GetForceRecreate() {
		t.Fatal("the deploy recreates nothing")
	}
	plans := len(r.host.PlanReqs)
	if _, err := r.svc.Automate(t.Context(), hostdeploy.PlanInput{Stack: "web", Host: "h1", DeployOptions: hostdeploy.DeployOptions{Recreate: true}}, nil); !errors.Is(err, hostdeploy.ErrRecreateRequest) {
		t.Error("automate:", err)
	}
	r.plan(url.Values{"action": {"restart"}, "recreate": {"on"}})
	if _, err := r.svc.Plan(t.Context(), hostdeploy.PlanInput{Stack: "web", Host: "h1", DeployOptions: hostdeploy.DeployOptions{Recreate: true, Restore: map[string]string{"web": "x"}}}); !errors.Is(err, hostdeploy.ErrRecreateRequest) {
		t.Error("with a restore:", err)
	}
	if len(r.host.PlanReqs) != plans {
		t.Error("planned a recreate that is not of the whole stack")
	}
}

func TestStackPageSaysWhatWaits(t *testing.T) {
	r, _ := reliabilityRig(t)
	r.host.Existing = []*agentapi.Container{{Id: "c1", Name: "web_web", Stack: "web", State: "exited", HoldsStorage: true, Labels: map[string]string{"dill.managed": "true", "dill.stack": "web", "dill.service": "web"}}}
	since := time.Now().Add(-3 * time.Minute)
	waits := []string{"web"}
	r.remake(t, func(d *deploys.Deps) {
		d.Waits = func(*store.Stack) ([]string, time.Time) { return waits, since }
	})
	page := func() string { return r.do("GET", "/stacks/web", r.session, nil).Body.String() }
	hasAll(t, "waiting", page(), "waits for its storage", "Waiting for storage: web")
	waits = nil
	hasNone(t, "only stopped", page(), "waits for its storage", "Waiting for storage")
}
