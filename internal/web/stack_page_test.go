package web

import (
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
)

// A host that stops answering leaves its last report, marked old. Every action
// stays in view and none of them can send anything.
func TestStackPageOfASilentHost(t *testing.T) {
	rig, st := quietRig(t)
	far := hosttest.NewEngine("far", stackContainer("far", "web", "running", "Up 2 hours"))
	id, agentHandle := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, far)
	addStack(t, st, "far", id)
	enableDeploys(t, rig.handler, hostdeploy.New(alphaHost{}, hostdeploy.NewStore(t.TempDir()), nil), false)
	// Read while it answers, so there is a last report to keep.
	if body := rig.get("/web/stacks/far/containers").Body.String(); !strings.Contains(body, "ui-mark-ok") {
		t.Fatalf("a host that answers: %s", body)
	}
	agentHandle.Stop()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if h, _ := rig.lab.Manager().Get(id); !h.Connected {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	page := rig.get("/stacks/far").Body.String()
	for _, want := range []string{`id="stack-host-silent"`, "does not answer", "ui-mark-unknown"} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	for _, action := range []string{"host-plan-button", "host-update-button", "host-restart-button", "host-stop-button", "host-start-button", "host-down-button", "host-teardown-button"} {
		if b := button(t, page, action); !strings.Contains(b, `aria-disabled="true"`) || !strings.Contains(b, "data-off") || strings.Contains(b, "hx-") {
			t.Errorf("%s can still send: %s", action, b)
		}
	}
	rows := rig.get("/web/stacks/far/containers").Body.String()
	if !strings.Contains(rows, "last reported") || !strings.Contains(rows, "Up 2 hours") {
		t.Errorf("the last report is not kept and marked old: %s", rows)
	}
	for _, never := range []string{"data-stack-container-action", "ui-mark-ok"} {
		if strings.Contains(rows, never) {
			t.Errorf("a silent host's rows have %q: %s", never, rows)
		}
	}
}

// A stack that was never deployed says so and has nothing to update, until it
// is deployed. A host that was not read says neither.
func TestStackPageBeforeTheFirstDeploy(t *testing.T) {
	r := deployedRig(t)
	r.host.Actions = []string{"up", "update"}
	if _, err := r.store.Create("fresh", "amends \"x\"\n"); err != nil {
		t.Fatal(err)
	}
	const line, off = `id="stack-not-deployed"`, "Nothing to update: this stack was never deployed."
	if page := r.page("/stacks/fresh"); strings.Contains(page, line) || strings.Contains(page, off) {
		t.Error("a stack whose containers were not read is called never deployed")
	}
	if err := r.store.SetHost("fresh", "h1"); err != nil {
		t.Fatal(err)
	}
	if page := r.page("/stacks/fresh"); !strings.Contains(page, line) || !strings.Contains(button(t, page, "host-update-button"), off) {
		t.Errorf("before the first deploy: %s", page)
	}
	if page := r.page("/stacks/web"); strings.Contains(page, line) || strings.Contains(page, off) {
		t.Error("a deployed stack is called never deployed")
	}
}

// A request that did not succeed has the same words, and the host's own
// sentence, in the alert, the queue and the record; only the record has the code.
func TestAFailedDeployReadsTheSameEverywhere(t *testing.T) {
	resources := func(states ...string) (out []*agentapi.ResourceResult) {
		for _, state := range states {
			out = append(out, result("container", "web-"+state, state))
		}
		return out
	}
	for _, tc := range []struct {
		outcome   hostdeploy.Outcome
		resources []*agentapi.ResourceResult
		words     string
	}{
		{hostdeploy.OutcomeDeclined, nil, "Deploy declined"},
		{hostdeploy.OutcomeFailed, resources("failed", "not_attempted"), "Deploy failed"},
		{hostdeploy.OutcomeFailed, resources("done", "failed"), "Deploy failed, partly done"},
	} {
		t.Run(tc.words, func(t *testing.T) {
			r, _ := newLocalDeployRig(t)
			r.host.Outcome, r.host.Reason, r.host.Detail, r.host.Resources = tc.outcome, "engine_error", "the port 80 is taken", tc.resources
			r.apply(t, r.plan(nil))
			const why = "The port 80 is taken."
			_, news, _ := strings.Cut(r.page("/stacks/web"), `id="stack-news"`)
			news, _, _ = strings.Cut(news, `id="stack-service-news"`)
			if !strings.Contains(news, "<span>"+tc.words+". "+why+"</span>") || strings.Contains(news, "engine_error") {
				t.Errorf("stack page: %s", news)
			}
			if queue := r.page("/attention"); !strings.Contains(queue, "<span>"+tc.words+"</span>") || !strings.Contains(queue, why) || strings.Contains(queue, "engine_error") {
				t.Errorf("attention: %s", queue)
			}
			if history := r.history(); strings.Count(history, tc.words) != 1 || strings.Count(history, "port 80") != 1 || !strings.Contains(history, "engine_error") {
				t.Errorf("record: %s", history)
			}
		})
	}
}

// A request with no final answer is told once, and a running one as running.
func TestStackPageTellsAnUnresolvedRequestOnce(t *testing.T) {
	for _, tc := range []struct {
		outcome     hostdeploy.Outcome
		want, never string
		age         time.Duration
	}{
		{hostdeploy.OutcomeUnknown, "has no final answer</span>", "Last deploy", time.Minute},
		{hostdeploy.OutcomeRunning, "Deploy running</span>", "has no final answer</span>", time.Minute},
	} {
		r, _ := newLocalDeployRig(t)
		rec := hosttest.Record(hostdeploy.LocalHost, "up", tc.outcome, "workspace", "", -tc.age, "")
		rec.Stack = "web"
		if err := r.svc.Store.Save(rec); err != nil {
			t.Fatal(err)
		}
		page := r.do("GET", "/stacks/web", r.session, nil).Body.String()
		_, news, _ := strings.Cut(page, `id="stack-news"`)
		news, _, _ = strings.Cut(news, `id="stack-service-news"`)
		if n := strings.Count(news, "data-stack-news"); n != 1 || !strings.Contains(news, tc.want) || strings.Contains(news, tc.never) || strings.Contains(news, "Open History") || !strings.Contains(news, "data-relative") {
			t.Errorf("%s: %d alerts: %s", tc.outcome, n, news)
		}
	}
}
