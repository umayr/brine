//go:build integration

package integration

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
)

// checkedApp has web serve $K, and a check that asks for it by name over the
// stack's network: "ok" passes, "hang" never ends, and anything else fails.
func checkedApp(f *applyFixture) {
	jobs := "jobs {\n" + jobLine("health",
		`"sh"; "-c"; "for i in 1 2 3 4 5 6 7 8 9 10; do page=$(wget -q -T 2 -O - http://web/) && break; sleep 1; done; echo \"the page says $page\"; [ \"$page\" = hang ] && exec sleep 300; [ \"$page\" = ok ]"`, "") + "\n}"
	f.recipeWith(jobs, map[string]string{"web": `image = "` + applyImage + `"; pullPolicy = "missing"; ` +
		`command { "sh"; "-c"; "mkdir -p /www; echo \"$K\" > /www/index.html; trap 'exit 0' TERM; httpd -f -p 80 -h /www & wait" }; ` +
		`environment { ["K"] = read("env:VALUE") }; hooks { check { "health" } }`})
}

func (f *applyFixture) checked(value string, rollback bool) host.Request {
	r := f.request()
	r.Recipe.Variables = map[string]string{"VALUE": value}
	r.Rollback = rollback
	r.Timeout = time.Minute
	return r
}

// running is the ID of web's container, which has to run.
func (f *applyFixture) running(t *testing.T) string {
	t.Helper()
	id, state, _ := strings.Cut(runEngine(t, f.env, "inspect", "--format", "{{.Id}} {{.State.Running}}", f.stack+"_web"), " ")
	if strings.TrimSpace(state) != "true" {
		t.Fatal("web does not run:", state)
	}
	return id
}

func TestHostCheck(t *testing.T) {
	f := newApplyFixture(t)
	checkedApp(f)
	apply := func(r host.Request) (host.Result, error) { return f.apply(r, f.plan(r)) }

	res, err := apply(f.checked("ok", true))
	if err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal(err, failureDetail(err), res)
	}
	if got := resultOf(res, host.JobRun, "health"); got == nil || got.State != host.ResourceDone {
		t.Fatal("check:", got)
	}
	old := f.running(t)

	// One that fails undoes the update.
	res, err = apply(f.checked("broken", true))
	if err == nil || res.Outcome != host.OutcomeFailed || res.Reason != host.ReasonJobFailed || !strings.Contains(failureDetail(err), `check "health" failed`) {
		t.Fatal(res.Outcome, res.Reason, err, failureDetail(err))
	}
	if got := serviceResult(res, "web"); got.State != host.ResourceRestored {
		t.Fatalf("%+v", *got)
	}
	if now := f.running(t); now != old || f.names() != f.stack+"_web" {
		t.Fatal("not put back:", now, f.names())
	}
	// What the check printed is kept, without the value of the variable.
	if out := f.h.FailedOutput(res.RequestID); len(out) != 1 || !strings.Contains(strings.Join(out[0].Lines, "\n"), "the page says [redacted]") {
		t.Fatalf("output: %+v", out)
	}

	// One that still runs when the request is cancelled is stopped, and the
	// update undone.
	r := f.checked("hang", true)
	p := f.plan(r)
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	var waiting sync.Once
	res, err = f.h.Apply(ctx, host.ApplyRequest{RequestID: f.id(), Request: r, Digest: p.Digest}, func(e host.Event) {
		if e.Resource != nil && e.Resource.Kind == host.JobRun && e.Kind == host.EventResourceStarted {
			waiting.Do(func() { time.AfterFunc(15*time.Second, cancel) })
		}
	})
	if err == nil || res.Outcome != host.OutcomeCancelled {
		t.Fatal(res.Outcome, res.Reason, err, failureDetail(err))
	}
	if now := f.running(t); now != old {
		t.Fatal("not put back:", now)
	}

	// Without rollback the new container stays.
	res, err = apply(f.checked("broken", false))
	if err == nil || res.Outcome != host.OutcomeFailed || res.Reason != host.ReasonJobFailed {
		t.Fatal(res.Outcome, res.Reason, err, failureDetail(err))
	}
	if now := f.running(t); now == old || !strings.Contains(failureDetail(err), "left in place") {
		t.Fatal(now, failureDetail(err))
	}
}

func TestHostCheckTakeOverGoesBack(t *testing.T) {
	f := newApplyFixture(t)
	app := startOldApp(f)
	app.jobs = jobLine("health", `"false"`, "")
	app.recipe(serve + `; hooks { check { "health" } }`)
	r, p, ids := app.request()
	result, err := f.apply(r, p)
	if reasonOf(t, err) != host.ReasonJobFailed || result.Outcome != host.OutcomeFailed {
		t.Fatal(result.Outcome, err, failureDetail(err))
	}
	app.restored(ids)
}
