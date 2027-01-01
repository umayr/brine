package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

const (
	heldRunID  = "11111111111111111111111111111111"
	otherRunID = "22222222222222222222222222222222"
)

// signedIn is a person who may deploy when a wait ends.
type signedIn struct{}

func (signedIn) Grant(context.Context) (auth.Grant, bool) {
	return auth.Grant{Method: "cookie", User: "admin"}, true
}
func (signedIn) Resume(ctx context.Context, _ auth.Grant, _ store.StackID, _ time.Time) (context.Context, bool) {
	return ctx, true
}

// newHeldRig is a Brine whose local stack "web" has a job "sync" running, which
// asks before a deploy stops it.
func newHeldRig(t *testing.T, standing deploys.Standing) *deployRig {
	t.Helper()
	r := newDeployRig(t)
	r.handler.fleet = nil
	dir := &localDir{host: r.host}
	r.svc = enableDeploys(t, r.handler, hosttest.Requests(dir, hostdeploy.NewStore(t.TempDir())), true, func(d *deploys.Deps) { d.Standing = standing })
	jobRuns(r, agentapi.JobOnDeploy_JOB_ON_DEPLOY_ASK)
	return r
}

func jobRuns(r *deployRig, on agentapi.JobOnDeploy) {
	started := timestamppb.New(time.Now().Add(-4 * time.Minute))
	r.host.PlanRuns = []*agentapi.PlannedRun{{Run: heldRunID, Job: "sync", Named: "sync", OnDeploy: on, Started: started, State: agentapi.JobRunState_JOB_RUN_STATE_RUNNING}}
	r.host.Jobs = &agentapi.Jobs{Known: true, Items: []*agentapi.JobStatus{{Name: "sync", OnDeploy: on, Current: &agentapi.JobRun{Id: heldRunID, Job: "sync", Started: started}}}}
}

func planWeb(t *testing.T, r *deployRig) string {
	t.Helper()
	return requestID(t, r.post("/web/stacks/local/web/host/plan", nil).Body.String())
}

const applyWeb = "/web/stacks/local/web/host/apply"

func (r *deployRig) waits(t *testing.T, query string) string {
	t.Helper()
	w := r.do("GET", "/web/stacks/local/web/host/waits"+query, r.session, nil)
	if w.Code != 200 {
		t.Fatalf("waits: %d %s", w.Code, w.Body.String())
	}
	return w.Body.String()
}

func TestAnApplyThatARunHoldsUpAsks(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t, signedIn{})
	id := planWeb(t, r)
	w := r.post(applyWeb, url.Values{"request": {id}})
	body := w.Body.String()
	if w.Code != 409 || w.Header().Get("X-Brine-Host-Apply") != "jobs" || r.host.Applies != 0 {
		t.Fatalf("apply: %d %v %s", w.Code, w.Header(), body)
	}
	for _, want := range []string{`id="job-dialog"`, ">sync is running</h2>", `data-job-runs="` + heldRunID + `"`, ">Restart job<", ">Wait for it<"} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q in %s", want, body)
		}
	}
	// The review is as it was, so the same send asks again.
	if w = r.post(applyWeb, url.Values{"request": {id}}); w.Header().Get("X-Brine-Host-Apply") != "jobs" {
		t.Fatalf("again: %d %s", w.Code, w.Body.String())
	}
}

func TestAChoiceOfTheJobDialogIsDenied(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t, signedIn{})
	id := planWeb(t, r)
	for name, form := range map[string]url.Values{
		"wait":    {"request": {id}, "wait": {"on"}},
		"restart": {"request": {id}, "stop_runs": {heldRunID}},
	} {
		for who, header := range map[string]map[string]string{"no CSRF": {"Cookie": r.session["Cookie"]}, "a token": hostsBearer()} {
			if w := r.do("POST", applyWeb, header, form); w.Code != 403 {
				t.Errorf("%s with %s: %d %s", name, who, w.Code, w.Body.String())
			}
		}
	}
	// A run of another stack, or of no plan at all, is not stopped or waited past.
	for _, form := range []url.Values{
		{"request": {id}, "stop_runs": {otherRunID}},
		{"request": {id}, "wait": {"on"}, "stop_runs": {otherRunID}},
	} {
		w := r.post(applyWeb, form)
		if w.Code != 409 || w.Header().Get("X-Brine-Host-Apply") != "not-sent" || !strings.Contains(w.Body.String(), "not in this plan") {
			t.Errorf("%v: %d %v %s", form, w.Code, w.Header(), w.Body.String())
		}
	}
	if r.host.Applies != 0 || strings.Contains(r.waits(t, ""), "data-stack-waiting") {
		t.Fatalf("something was sent or waits: %d", r.host.Applies)
	}
}

func TestAWaitThatCannotBeMarked(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t, nil)
	w := r.post(applyWeb, url.Values{"request": {planWeb(t, r)}, "wait": {"on"}})
	if w.Header().Get("X-Brine-Host-Apply") != "not-sent" || !strings.Contains(w.Body.String(), "Only a signed-in person can wait") {
		t.Fatalf("no standing: %d %s", w.Code, w.Body.String())
	}
	r = newHeldRig(t, signedIn{})
	// Stopping the only run leaves nothing to wait for.
	w = r.post(applyWeb, url.Values{"request": {planWeb(t, r)}, "wait": {"on"}, "stop_runs": {heldRunID}})
	if w.Header().Get("X-Brine-Host-Apply") != "not-sent" || !strings.Contains(w.Body.String(), "No job holds this up") || r.host.Applies != 0 {
		t.Fatalf("nothing to wait for: %d %s", w.Code, w.Body.String())
	}
}

func TestWaitingIsSaidAndCancelled(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t, signedIn{})
	if body := r.waits(t, ""); strings.Contains(body, "data-stack-waiting") || !strings.Contains(body, `data-since=""`) {
		t.Fatalf("nothing waits: %s", body)
	}
	w := r.post(applyWeb, url.Values{"request": {planWeb(t, r)}, "wait": {"on"}})
	if w.Code != 200 || w.Header().Get("X-Brine-Host-Apply") != "waiting" || r.host.Applies != 0 {
		t.Fatalf("wait: %d %s", w.Code, w.Body.String())
	}
	body := r.waits(t, "")
	for _, want := range []string{"data-stack-waiting", ">Waits for job sync<", "the local owner, since ", ">Cancel</button>"} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q in %s", want, body)
		}
	}
	since := regexp.MustCompile(`data-since="([^"]+)"`).FindStringSubmatch(body)
	if since == nil {
		t.Fatalf("no since: %s", body)
	}
	if page := r.do("GET", "/stacks/local/web", r.session, nil).Body.String(); !strings.Contains(page, "data-stack-waiting") {
		t.Error("the stack's page does not say what waits")
	}
	stack, err := r.handler.Stacks.Get("web")
	testutil.OK(t, err)
	if v := r.handler.waitsOf(t.Context(), may{belowDeployer: true, belowOwner: true}, stack); v.Button != "" || !v.Waiting() {
		t.Errorf("who may not deploy: %+v", v)
	}

	// A newer review says what it would replace, which waits on beside it.
	review := r.post("/web/stacks/local/web/host/plan", nil).Body.String()
	if !strings.Contains(review, "Replaces the deploy that the local owner has waiting") {
		t.Errorf("the review does not say what it replaces: %s", review)
	}
	if body = r.waits(t, ""); !strings.Contains(body, "data-stack-waiting") || strings.Contains(body, "data-waits-ended") {
		t.Errorf("beside a new plan: %s", body)
	}

	testutil.OK(t, errorsOnly(r.post(applyWeb, url.Values{"request": {requestID(t, review)}, "wait": {"on"}}).Header().Get("X-Brine-Host-Apply"), "waiting"))
	testutil.OK(t, r.handler.Deploys.CancelWait(t.Context(), stack, "admin"))
	body = r.waits(t, "?since="+url.QueryEscape(since[1]))
	if strings.Contains(body, "data-waits-ended") || strings.Contains(body, "data-stack-waiting") || strings.Contains(body, "data-waits-record") {
		t.Errorf("cancelled: %s", body)
	}

	// What is sent since the wait the page knew of comes with the answer, and
	// takes the place of why it ended.
	w = r.post(applyWeb, url.Values{"request": {planWeb(t, r)}, "stop_runs": {heldRunID}})
	if w.Header().Get("X-Brine-Host-Apply") != "sent" || r.host.Applies != 1 || strings.Join(r.host.Applied.GetStopRuns(), " ") != heldRunID {
		t.Fatalf("restart: %d %s %v", w.Code, w.Body.String(), r.host.Applied.GetStopRuns())
	}
	body = r.waits(t, "?since="+url.QueryEscape(since[1]))
	if !strings.Contains(body, "data-waits-record") || strings.Contains(body, "cancelled") {
		t.Errorf("after a send: %s", body)
	}
}

// A request the host declined over a run that came after its plan is spent: its
// line names the job and offers a new plan.
func TestADeclineOverAJobOffersToPlanAgain(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t, signedIn{})
	r.host.PlanRuns = nil
	id := planWeb(t, r)
	r.host.Outcome, r.host.Reason = "declined", "job_running"
	if w := r.post(applyWeb, url.Values{"request": {id}}); w.Header().Get("X-Brine-Host-Apply") != "sent" {
		t.Fatalf("apply: %d %s", w.Code, w.Body.String())
	}
	body := r.do("GET", "/web/stacks/local/web/host/status?request="+id, r.session, nil).Body.String()
	for _, want := range []string{"Job sync is running.", ">Plan again</button>", `hx-vals='{&#34;action&#34;:&#34;up&#34;}'`} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q in %s", want, body)
		}
	}
}

func TestAWaitingCommitIsSkipped(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t, signedIn{})
	st := r.handler.Stacks
	repo, err := st.RepoDir("auto")
	testutil.OK(t, err)
	testutil.OK(t, os.MkdirAll(repo, 0o700))
	testutil.OK(t, os.WriteFile(filepath.Join(repo, "compose.pkl"), []byte("amends \"x\"\n"), 0o600))
	stack, err := st.CreateFromGit("auto", "", "auto", &store.GitSource{URL: "https://example.invalid/auto.git", Branch: "main", AutoDeploy: true}, "compose.pkl")
	testutil.OK(t, err)
	testutil.OK(t, r.handler.Deploys.HoldWork(t.Context(), stack, deploys.Held{Kind: deploys.HeldGit, Host: hostdeploy.LocalHost, Action: "deploy",
		Commit: "0123456789abcdef", Runs: []hostdeploy.HeldRun{{ID: heldRunID, Job: "sync", OnDeploy: "ask"}, {ID: otherRunID, Job: "scan", OnDeploy: "ask"}}}))
	body := r.do("GET", "/web/stacks/local/auto/host/waits", r.session, nil).Body.String()
	for _, want := range []string{">Waits for jobs sync, scan<", "Git commit 0123456, since ", ">Skip this commit</button>"} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q in %s", want, body)
		}
	}
}

func TestEveryReasonOfAWaitHasWords(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{"cannot_wait", "nothing_to_wait_for", "nothing_waits", "replaced", "cancelled", "may_no_longer_deploy", "job_running"} {
		if _, ok := waitReasons[reason]; !ok {
			t.Errorf("%s has no words", reason)
		}
	}
}

func TestAJobNotStartedAgainIsNoted(t *testing.T) {
	t.Parallel()
	row := newJobRow(StackJob{}, nil, false, time.Now())
	row.Name = "sync"
	row.notStarted("image_unavailable")
	w := renderPartial(t, "job-row", row)
	for _, want := range []string{"data-job-note>not started again<", "<dt>Not started again</dt><dd>image not pulled</dd>"} {
		if !strings.Contains(w, want) {
			t.Errorf("no %q in %s", want, w)
		}
	}
	running := jobRow{Current: heldRunID}
	if running.notStarted("job_running"); running.Note != "" {
		t.Errorf("a job that runs: %+v", running)
	}
}

// A start, stop or restart of one service that a job is in the way of names it
// and leads to the Jobs tab.
func TestAServiceActionAJobHoldsUp(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t, signedIn{})
	pages := &containerPages{r.handler}
	req := httpRequest(t)
	rec, refusal, jobs, _ := pages.serviceRun(t.Context(), req, hostdeploy.LocalHost, "web", "web", hostdeploy.ActionRestart)
	if rec != nil || refusal != "Job sync is running. Nothing was changed." || jobs != "/stacks/synthetic/web?tab=jobs" || r.host.Applies != 0 {
		t.Fatalf("%v %q %q", rec, refusal, jobs)
	}
}

func errorsOnly(got, want string) error {
	if got != want {
		return fmt.Errorf("answered %q, not %q", got, want)
	}
	return nil
}

func renderPartial(t *testing.T, name string, data any) string {
	t.Helper()
	w := httptest.NewRecorder()
	(&Handler{}).render(w, name, data)
	return w.Body.String()
}

func httpRequest(t *testing.T) *http.Request {
	return httptest.NewRequest("POST", "/", nil).WithContext(t.Context())
}
