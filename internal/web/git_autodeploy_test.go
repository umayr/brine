package web

import (
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/testutil"
)

// The stack page and the stack list show the last auto-deploy pass: what it came
// to, the commit, the reason word and when; and nothing from before it ran.
func TestGitAutoDeployStatusShowsOnTheStackPages(t *testing.T) {
	r, _ := newLocalDeployRig(t)
	gitAutoDeployStack(t, r)
	page := func() string { return r.do("GET", "/stacks/g", r.session, nil).Body.String() }
	list := func() string { return r.do("GET", "/web/stacks", r.session, nil).Body.String() }
	if body := page(); !strings.Contains(body, `id="git-auto-deploy-last"`) || !strings.Contains(body, "None since Brine started") {
		t.Fatalf("before a pass: %s", body)
	}
	at := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	r.handler.Deploys.NoteAutoDeploy("g", deploys.AutoDeployStatus{Commit: "abc1234", State: "refused", Reason: "plan_refused", At: at})
	body := page()
	for _, want := range []string{">Refused<", "abc1234", `data-git-auto-reason>plan_refused<`, `<time data-relative datetime="2026-12-19T10:00:00Z"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q: %s", want, body)
		}
	}
	if body = list(); !strings.Contains(body, ">auto-deploy refused<") || !strings.Contains(body, "Last auto-deploy: abc1234 Refused (plan_refused), 2026-12-19 10:00:00 UTC") {
		t.Fatalf("list: %s", body)
	}
	if !strings.Contains(body, `data-level="waiting"`) || strings.Contains(body, `data-level="wrong"`) {
		t.Fatalf("refused tone: %s", body)
	}
	// A failure has the error tone, as on the stack page.
	r.handler.Deploys.NoteAutoDeploy("g", deploys.AutoDeployStatus{Commit: "abc1234", State: "failed", Reason: "engine_error", At: at})
	if body = list(); !strings.Contains(body, "Last auto-deploy: abc1234 Failed (engine_error), 2026-12-19 10:00:00 UTC") || !strings.Contains(body, `data-level="wrong"`) || !strings.Contains(body, ">auto-deploy failed<") {
		t.Fatalf("failed: %s", body)
	}
	r.handler.Deploys.NoteAutoDeploy("g", deploys.AutoDeployStatus{Commit: "def5678", State: "succeeded", At: at})
	if body = list(); !strings.Contains(body, "Last auto-deploy: def5678 Succeeded") || strings.Contains(body, "auto-deploy refused") || strings.Contains(body, "auto-deploy failed") {
		t.Fatalf("succeeded: %s", body)
	}
	// With auto-deploy off, an earlier pass is not shown.
	st, _ := r.store.Get("g")
	src := *st.Git
	src.AutoDeploy = false
	testutil.OK(t, r.store.UpdateGitSource("g", &src))
	if body = page(); strings.Contains(body, "git-auto-deploy-last") || strings.Contains(body, "def5678") {
		t.Fatalf("off: %s", body)
	}
}

func gitAutoDeployStack(t *testing.T, r *deployRig) (push func(body string)) {
	t.Helper()
	// A new stack rolls back, so the agent must be able to.
	if r.host.Actions == nil {
		r.host.Actions = []string{"up", "recover"}
	}
	return hosttest.GitStack(t, r.store)
}
