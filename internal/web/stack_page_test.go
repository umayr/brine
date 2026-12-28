package web

import (
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/testutil"
)

// A host that stops answering leaves its last report, marked old. Every action
// stays in view and none of them can send anything.
func TestStackPageOfASilentHost(t *testing.T) {
	t.Parallel()
	rig, st := quietRig(t)
	far := hosttest.NewEngine("far", stackContainer("far", "web", "running", "Up 2 hours"))
	id, agentHandle := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, far)
	addStack(t, st, "far", id)
	enableDeploys(t, rig.handler, hosttest.Requests(alphaHost{}, hostdeploy.NewStore(t.TempDir())), false)
	// Read while it answers, so there is a last report to keep.
	if body := rig.get("/web/stacks/" + id + "/far/containers").Body.String(); !strings.Contains(body, "ui-mark-ok") {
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
	page := rig.get("/stacks/" + id + "/far").Body.String()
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
	rows := rig.get("/web/stacks/" + id + "/far/containers").Body.String()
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
	t.Parallel()
	r := deployedRig(t)
	testutil.Create(t, r.store, "fresh", "amends \"x\"\n")
	const line, off = `id="stack-not-deployed"`, "Nothing to update: this stack was never deployed."
	if page := r.page("/stacks/local/fresh"); strings.Contains(page, line) || strings.Contains(page, off) {
		t.Error("a stack whose containers were not read is called never deployed")
	}
	testutil.OK(t, r.store.SetHost("fresh", "h1"))
	if page := r.page("/stacks/local/fresh"); !strings.Contains(page, line) || !strings.Contains(button(t, page, "host-update-button"), off) {
		t.Errorf("before the first deploy: %s", page)
	}
	if page := r.page("/stacks/local/web"); strings.Contains(page, line) || strings.Contains(page, off) {
		t.Error("a deployed stack is called never deployed")
	}
}

// A request that did not succeed has the same words, and the host's own
// sentence, in the alert, the queue and the record; only the record has the code.
func TestAFailedDeployReadsTheSameEverywhere(t *testing.T) {
	t.Parallel()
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
		{hostdeploy.OutcomeDeclined, nil, "Deploy failed, nothing changed"},
		{hostdeploy.OutcomeFailed, resources("failed", "not_attempted"), "Deploy failed"},
		{hostdeploy.OutcomeFailed, resources("done", "failed"), "Deploy failed, partly done"},
	} {
		t.Run(tc.words, func(t *testing.T) {
			r, _ := newLocalDeployRig(t)
			r.host.Outcome, r.host.Reason, r.host.Detail, r.host.Resources = tc.outcome, "engine_error", "the port 80 is taken", tc.resources
			r.apply(t, r.plan(nil))
			const why = "The port 80 is taken."
			page := r.page("/stacks/local/web")
			line := deployLine(t, page)
			if strings.Count(page, ">"+tc.words+"<") != 1 || !strings.Contains(line, `data-host-outcome>`+tc.words+"</b>") || !strings.Contains(line, "data-host-why>"+why) || !strings.Contains(line, `data-level="wrong"`) {
				t.Errorf("stack page: %s", line)
			}
			if queue := r.page("/attention"); !strings.Contains(queue, "<span>"+tc.words+"</span>") || !strings.Contains(queue, why) || strings.Contains(queue, "engine_error") {
				t.Errorf("attention: %s", queue)
			}
			if history := r.history(); strings.Count(history, ">"+tc.words+"<") != 1 || strings.Count(history, "port 80") != 1 || !strings.Contains(history, "engine_error") {
				t.Errorf("record: %s", history)
			}
		})
	}
}

// deployLine is the stack page's own line about its last request.
func deployLine(t *testing.T, page string) string {
	t.Helper()
	_, line, ok := strings.Cut(page, `id="stack-deploy"`)
	line, _, end := strings.Cut(line, "</section>")
	if !ok || !end {
		t.Fatalf("no line about the deploy: %s", page)
	}
	return line
}

// A request with no final answer is told once, and a running one as running.
func TestStackPageTellsAnUnresolvedRequestOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		outcome     hostdeploy.Outcome
		want, never string
		age         time.Duration
	}{
		{hostdeploy.OutcomeUnknown, "Deploy outcome unknown", `data-level="wrong"`, time.Minute},
		{hostdeploy.OutcomeRunning, `data-level="running"`, "outcome unknown", time.Minute},
	} {
		r, _ := newLocalDeployRig(t)
		rec := hosttest.Record(hostdeploy.LocalHost, "up", tc.outcome, "workspace", "", -tc.age, "")
		rec.Stack, rec.StackID = "web", "web"
		testutil.OK(t, r.svc.Store.Save(rec))
		page := r.do("GET", "/stacks/local/web", r.session, nil).Body.String()
		line := deployLine(t, page)
		if n := strings.Count(page, "data-host-outcome"); n != 1 || !strings.Contains(line, tc.want) || strings.Contains(line, tc.never) || !strings.Contains(line, "data-blocks=") {
			t.Errorf("%s: %d lines: %s", tc.outcome, n, line)
		}
	}
}
