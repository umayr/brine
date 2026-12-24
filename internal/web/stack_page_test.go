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
	rig.handler.EnableHostDeploys(hostdeploy.New(alphaHost{}, hostdeploy.NewStore(t.TempDir()), nil))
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

// A request with no final answer is told once, and a running one as running.
func TestStackPageTellsAnUnresolvedRequestOnce(t *testing.T) {
	for _, tc := range []struct {
		outcome, want, never string
		age                  time.Duration
	}{
		{hostdeploy.OutcomeUnknown, "has no final answer</span>", "Last deploy", time.Minute},
		{hostdeploy.OutcomeRunning, "Deploy running</span>", "has no final answer</span>", time.Minute},
	} {
		r, _ := newLocalDeployRig(t)
		rec := hostRecord(hostdeploy.LocalHost, "up", tc.outcome, "workspace", "", -tc.age, "")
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
