package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

const heldRun = "11111111111111111111111111111111"

// mayDeploy is a person who may.
type mayDeploy struct{}

func (mayDeploy) Grant(context.Context) (auth.Grant, bool) {
	return auth.Grant{Method: "cookie", User: "admin"}, true
}

func (mayDeploy) Resume(ctx context.Context, _ auth.Grant, _ store.StackID, _ time.Time) (context.Context, bool) {
	return ctx, true
}

// jobRig is a stack "demo" whose job "backup" runs.
func jobRig(t *testing.T) (*store.FSStore, *deployRig, stackHandler, func(http.HandlerFunc, string) *httptest.ResponseRecorder) {
	t.Helper()
	st := testutil.Stacks(t, "")
	testutil.Create(t, st, "demo", "x")
	host := newDeployRig(t, st, func(d *deploys.Deps) {
		d.Standing, d.WaitFile = mayDeploy{}, filepath.Join(t.TempDir(), "waits.json")
	})
	host.PlanRuns = []*agentapi.PlannedRun{{Run: heldRun, Job: "backup", Named: "backup", OnDeploy: agentapi.JobOnDeploy_JOB_ON_DEPLOY_ASK,
		State: agentapi.JobRunState_JOB_RUN_STATE_RUNNING}}
	host.Jobs = &agentapi.Jobs{Known: true, Items: []*agentapi.JobStatus{{Name: "backup", OnDeploy: agentapi.JobOnDeploy_JOB_ON_DEPLOY_ASK,
		Current: &agentapi.JobRun{Id: heldRun, Job: "backup"}}}}
	h := stackHandler{whole(t, Deps{Stacks: st, Agent: agent.NewLocalAgent(nil, dill.New()), DeployTimeout: time.Second, Deploys: host.service})}
	do := func(handler http.HandlerFunc, body string) *httptest.ResponseRecorder {
		route := chi.NewRouteContext()
		route.URLParams.Add("host", "local")
		route.URLParams.Add("name", "demo")
		r := httptest.NewRequest("POST", "/", strings.NewReader(body)).WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, route))
		w := httptest.NewRecorder()
		handler(w, r)
		return w
	}
	return st, host, h, do
}

func TestACallAJobIsInTheWayOfNamesItsRuns(t *testing.T) {
	t.Parallel()
	_, host, h, do := jobRig(t)
	for name, handler := range map[string]http.HandlerFunc{"up": h.up, "stop": h.stop, "restart": h.restart, "down": h.down} {
		for _, body := range []string{"", `{"stop_runs":[]}`} {
			w := do(handler, body)
			var answer struct {
				Error, Code string
				Runs        []HeldRun
			}
			if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil || w.Code != http.StatusConflict || answer.Code != "job_running" ||
				len(answer.Runs) != 1 || answer.Runs[0].ID != heldRun || answer.Runs[0].Job != "backup" || !answer.Runs[0].CanStop ||
				!strings.Contains(answer.Error, "Job backup is running.") {
				t.Errorf("%s %q: %d %s", name, body, w.Code, w.Body)
			}
		}
		if len(host.calls) != 0 {
			t.Fatalf("%s: sent %v", name, host.calls)
		}
		if w := do(handler, `{"stop_runs":["`+heldRun+`"]}`); w.Code != http.StatusOK || !slices.Equal(host.Applied.GetStopRuns(), []string{heldRun}) {
			t.Errorf("%s with consent: %d %s, %v", name, w.Code, w.Body, host.Applied.GetStopRuns())
		}
		host.calls = nil
	}
	const confirm = `"confirm":"demo"`
	if w := do(h.teardown, "{"+confirm+"}"); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), heldRun) || len(host.calls) != 0 {
		t.Errorf("teardown: %d %s", w.Code, w.Body)
	}
	if w := do(h.teardown, "{"+confirm+`,"stop_runs":["`+heldRun+`"]}`); w.Code != http.StatusOK || !slices.Equal(host.Applied.GetStopRuns(), []string{heldRun}) {
		t.Errorf("teardown with consent: %d %s", w.Code, w.Body)
	}
}

func TestWhatWaitsIsReadAndCancelled(t *testing.T) {
	t.Parallel()
	st, host, h, do := jobRig(t)
	if w := do(h.waiting, ""); w.Code != http.StatusOK || w.Body.String() != "{}\n" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := do(h.cancelWaiting, ""); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "nothing_waits") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	stack := mustGet(t, st, "demo")
	rec, err := host.service.Review(t.Context(), stack, hostdeploy.PlanInput{Stack: stack.ID, Actor: "admin", Action: hostdeploy.ActionUp}, nil)
	testutil.OK(t, err)
	_, err = host.service.WaitForJobs(t.Context(), stack, hostdeploy.ApplyInput{RequestID: rec.RequestID, Actor: "admin"}, false)
	testutil.OK(t, err)
	var answer waitingAnswer
	w := do(h.waiting, "")
	if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil || answer.Review == nil || answer.Review.Request != rec.RequestID ||
		answer.Review.Action != "up" || len(answer.Review.Runs) != 1 || answer.Review.Runs[0].Job != "backup" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := do(h.cancelWaiting, ""); w.Code != http.StatusNoContent {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	answer = waitingAnswer{}
	w = do(h.waiting, "")
	if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil || answer.Review != nil || answer.Ended == nil || answer.Ended.Reason != hostdeploy.WaitCancelled {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if len(host.calls) != 0 {
		t.Fatal("sent", host.calls)
	}
}

// A "not now" is a 409 that says what was said, and only stop_anyway naming who
// said it goes ahead.
func TestACallToldNotNowNamesWhoSaidIt(t *testing.T) {
	t.Parallel()
	_, host, h, do := jobRig(t)
	host.PlanRuns, host.Jobs = nil, &agentapi.Jobs{Known: true}
	for name, handler := range map[string]http.HandlerFunc{"up": h.up, "stop": h.stop, "restart": h.restart, "down": h.down} {
		host.calls = nil
		host.Outcome, host.Reason = hostdeploy.OutcomeDeclined, "not_now"
		host.NotNow = []*agentapi.NotNow{{Service: "game", Job: "idle", Said: "2 are playing"}}
		w := do(handler, "")
		var answer struct {
			Error, Code string
			Asked       []hostdeploy.NotNow
		}
		if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil || w.Code != http.StatusConflict || answer.Code != "not_now" ||
			len(answer.Asked) != 1 || answer.Asked[0].Service != "game" || answer.Asked[0].Said != "2 are playing" || strings.Contains(answer.Error, "playing") {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
		sent := len(host.calls)
		if w := do(handler, `{"stop_anyway":["web"]}`); w.Code != http.StatusConflict || len(host.calls) != sent {
			t.Errorf("%s, of one that did not say no: %d %s, %v", name, w.Code, w.Body, host.calls)
		}
		host.Outcome, host.Reason, host.NotNow = "", "", nil
		if w := do(handler, `{"stop_anyway":["game"]}`); w.Code != http.StatusOK || !slices.Equal(host.Applied.GetStopAnyway(), []string{"game"}) {
			t.Errorf("%s anyway: %d %s, %v", name, w.Code, w.Body, host.Applied.GetStopAnyway())
		}
		// Gone ahead, it still has not said yes; a yes to what is asked next ends it.
	}
}
