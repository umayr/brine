package server

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/testutil"
)

// The job routes through the whole server: a job is started as last deployed,
// its run read and stopped, its log answered as plain text that nothing keeps,
// and the audit log names what was asked.
func TestAPIJobRoutes(t *testing.T) {
	t.Parallel()
	s, st, _, _ := dispatcherServer(t)
	lab, err := hosttest.NewLab(t.TempDir())
	testutil.OK(t, err)
	t.Cleanup(lab.Close)
	host := &hosttest.DeployHost{}
	s = remake(t, s, pairedWith(&hosttest.DeployDir{Host: host, Listed: []hosts.Host{{ID: "h1", Name: "edge", Connected: true}}}, lab.Manager()))
	testutil.OK(t, st.SetHost("example", "h1"))
	const base = "/api/stacks/h1/example"
	send := func(method, path, body string, status int, says ...string) *httptest.ResponseRecorder {
		t.Helper()
		r := fixtureRequest(method, base+path, body)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer fixture-token")
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
		for _, want := range says {
			if !strings.Contains(w.Body.String(), want) {
				t.Fatalf("%s %s: %s, want %q", method, path, w.Body, want)
			}
		}
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s may be cached", method, path)
		}
		return w
	}

	send("POST", "/jobs/report/run", "", 409, "never_deployed")
	if host.Applies != 0 {
		t.Fatal("something was sent")
	}
	send("POST", "/up", "", 200, "[brine:done]")
	deployed := records(t, s)[0]
	host.Snapshots = []*agentapi.Snapshot{{SnapshotId: deployed.SnapshotID, Stack: "example", Digest: deployed.ArchiveDigest}}

	send("POST", "/jobs/report/run", "", 200, `"state":"running"`)
	run := host.Applied.GetRequestId()
	if host.Applied.GetRequest().GetAction() != agentapi.DeployAction_DEPLOY_ACTION_JOB_START || !strings.HasPrefix(host.Applied.GetActor(), "api: ") {
		t.Fatalf("sent: %v", host.Applied)
	}
	send("GET", "/requests/"+run, "", 200, `"action":"job_start"`)

	host.Jobs = &agentapi.Jobs{Known: true, Items: []*agentapi.JobStatus{{Name: "report", Manual: true, Current: host.Runs[0]}}}
	send("GET", "/jobs", "", 200, `"known":true`, `"name":"report"`, `"id":"`+run+`"`)
	send("GET", "/jobs/report/runs", "", 200, `"id":"`+run+`"`, `"cause":"person"`, `"state":"running"`)

	log := "/jobs/report/runs/" + run + "/log"
	send("GET", log, "", 404, "no_log")
	const wrote = "what-the-job-wrote"
	host.Log = &agentapi.JobLog{Text: wrote + "\n", State: agentapi.JobLogState_JOB_LOG_STATE_CUT}
	w := send("GET", log, "", 200)
	if w.Body.String() != wrote+"\n" || w.Header().Get("Content-Type") != "text/plain; charset=utf-8" || w.Header().Get("Brine-Log") != "cut" {
		t.Fatalf("log: %v %q", w.Header(), w.Body)
	}

	// A run is stopped only under its own job's name.
	send("POST", "/jobs/other/runs/"+run+"/stop", "", 404, "no_such_run")
	if len(host.Stopped) != 0 {
		t.Fatal("stopped under another job's name")
	}
	send("POST", "/jobs/report/runs/"+run+"/stop", "", 200, `"run":"`+run+`"`)
	if len(host.Stopped) != 1 || host.Stopped[0].GetRunId() != run || !strings.HasPrefix(host.Stopped[0].GetBy(), "api: ") {
		t.Fatalf("stop: %v", host.Stopped)
	}

	host.Refusal = &agentapi.Refusal{Reason: "job_running"}
	send("POST", "/jobs/report/run", "", 409, "job_running", "runs or waits")
	send("POST", "/job", `{"job":"report"}`, 409, "job_running")
	host.Refusal = nil
	host.JobsRefusal = &agentapi.Refusal{Reason: "busy"}
	send("GET", "/jobs", "", 409, "busy")
	host.JobsRefusal, host.JobsErr = nil, errors.New("synthetic")
	for _, path := range []string{"/jobs", "/jobs/report/runs", log} {
		send("GET", path, "", 502, "host_no_answer")
	}

	s.audit.Flush()
	for action, object := range map[string]string{"stack.job": "example/report", "stack.job.stop": "example/report/" + run} {
		page, err := s.audit.Read(action, 0, 20)
		testutil.OK(t, err)
		found := false
		for _, e := range page.Entries {
			found = found || e.Object == object
		}
		if !found {
			t.Errorf("%s does not name %s: %+v", action, object, page.Entries)
		}
	}
	trail, err := os.ReadFile(s.audit.Path())
	testutil.OK(t, err)
	if strings.Contains(string(trail), wrote) {
		t.Error("the audit log holds what a job wrote")
	}
}

// Nobody who may not do it reaches a job route, and nothing is asked of the
// host for them.
func TestAPIJobRoutesDenied(t *testing.T) {
	t.Parallel()
	rig := newLimitedRig(t)
	viewer, deployer := rig.session(t, "sso:viewer", auth.RoleViewer), rig.session(t, "sso:deployer", auth.RoleDeployer)
	run := strings.Repeat("a", 32)
	reads := []string{"/waiting", "/jobs", "/jobs/report/runs", "/jobs/report/runs/" + run + "/log"}
	changes := [][2]string{{http.MethodDelete, "/waiting"},
		{http.MethodPost, "/jobs/report/run"}, {http.MethodPost, "/jobs/report/runs/" + run + "/stop"},
		{http.MethodPost, "/jobs/report/pause"}, {http.MethodPost, "/jobs/report/resume"},
		{http.MethodPost, "/saves/db/pause"}, {http.MethodPost, "/saves/db/resume"}}
	const app, other = "/api/stacks/local/app", "/api/stacks/local/other"
	status := func(r *http.Request) int {
		w := httptest.NewRecorder()
		rig.s.router.ServeHTTP(w, r)
		return w.Code
	}
	denied := func(why string, r *http.Request, want int) {
		t.Helper()
		if rig.admits(r.Clone(r.Context())) {
			t.Errorf("%s: %s %s is admitted", why, r.Method, r.URL.Path)
		}
		if got := status(r); got != want {
			t.Errorf("%s: %s %s is answered %d", why, r.Method, r.URL.Path, got)
		}
	}
	elsewhere := rig.limited("elsewhere", auth.RightDeploy, "other")
	reading, planning := rig.limited("reading", auth.RightRead, "app"), rig.limited("planning", auth.RightPlan, "app")
	for _, path := range reads {
		denied("no session", fixtureRequest(http.MethodGet, app+path, ""), http.StatusUnauthorized)
		denied("a stack not visible", withToken(elsewhere, http.MethodGet, app+path), http.StatusNotFound)
		for _, r := range []*http.Request{rig.as(viewer, false, http.MethodGet, app+path), withToken(reading, http.MethodGet, app+path)} {
			if !rig.admits(r) {
				t.Errorf("GET %s is refused to who may read", path)
			}
		}
	}
	for _, change := range changes {
		method, path := change[0], change[1]
		denied("no session", fixtureRequest(method, app+path, ""), http.StatusUnauthorized)
		denied("a role too low", rig.as(viewer, true, method, app+path), http.StatusForbidden)
		denied("no CSRF token", rig.as(deployer, false, method, app+path), http.StatusForbidden)
		denied("a token that reads", withToken(reading, method, app+path), http.StatusForbidden)
		denied("a token that plans", withToken(planning, method, app+path), http.StatusForbidden)
		denied("a stack not visible", withToken(elsewhere, method, app+path), http.StatusNotFound)
		if !rig.admits(rig.as(deployer, true, method, app+path)) {
			t.Errorf("%s %s is refused to a deployer", method, path)
		}
	}
	// The time zone is the owner's alone.
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		const zone = "/api/time-zone"
		denied("no session", fixtureRequest(method, zone, ""), http.StatusUnauthorized)
		denied("not the owner", rig.as(deployer, true, method, zone), http.StatusForbidden)
		denied("a limited token", withToken(rig.limited("zone-"+strings.ToLower(method), auth.RightDeploy), method, zone), http.StatusForbidden)
	}
	// A token for one stack reaches that one only.
	denied("another stack", withToken(reading, http.MethodGet, other+"/jobs"), http.StatusNotFound)
	if rig.host.syntheticHost.sent() != 0 {
		t.Error("the host was asked")
	}
}

// A job with a schedule is listed with its next time, paused and resumed, and
// the owner chooses the time zone of a schedule that names none.
func TestAPIScheduledJobs(t *testing.T) {
	t.Setenv("TZ", "Asia/Tokyo")
	s, st, _, _ := dispatcherServer(t)
	lab, err := hosttest.NewLab(t.TempDir())
	testutil.OK(t, err)
	t.Cleanup(lab.Close)
	host := &hosttest.DeployHost{Images: []*agentapi.PlannedImage{{Services: []string{"web"}, Jobs: []string{"report"}, Snapshots: []string{"web"}}}}
	s = remake(t, s, pairedWith(&hosttest.DeployDir{Host: host, Listed: []hosts.Host{{ID: "h1", Name: "edge", Connected: true}}}, lab.Manager()))
	testutil.OK(t, st.SetHost("example", "h1"))
	const job = "/api/stacks/h1/example/jobs"
	send := func(method, path, body string, status int, says ...string) string {
		t.Helper()
		r := fixtureRequest(method, path, body)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer fixture-token")
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
		for _, want := range says {
			if !strings.Contains(w.Body.String(), want) {
				t.Fatalf("%s %s: %s, want %q", method, path, w.Body, want)
			}
		}
		return w.Body.String()
	}
	send("POST", "/api/stacks/h1/example/up", "", 200, "[brine:done]")
	host.Jobs = &agentapi.Jobs{Known: true, Items: []*agentapi.JobStatus{{Name: "report", Manual: true, Schedule: &agentapi.JobSchedule{At: "07:40"}}, {Name: "seed", Manual: true}}}

	listed := send("GET", job, "", 200, `"schedule":{"at":"07:40","zone":"Asia/Tokyo"}`, `"next":"`)
	if strings.Count(listed, `"schedule"`) != 1 || strings.Contains(listed, `"paused"`) {
		t.Fatal(listed)
	}
	send("POST", job+"/report/pause", "", 204)
	if listed = send("GET", job, "", 200, `"paused":{"at":"`, `"by":"api: `); strings.Contains(listed, `"next"`) {
		t.Fatal(listed)
	}
	send("POST", job+"/report/resume", "", 204)
	if listed = send("GET", job, "", 200, `"next":"`); strings.Contains(listed, `"paused"`) {
		t.Fatal(listed)
	}
	send("POST", job+"/seed/pause", "", 404, "no_schedule")
	send("POST", job+"/seed/resume", "", 404, "no_schedule")

	// A save with a schedule is listed beside the jobs, and paused and resumed
	// by its service.
	const save = "/api/stacks/h1/example/saves"
	send("POST", save+"/web/pause", "", 404, "no_schedule")
	host.Jobs.Saves = []*agentapi.DeployedSave{{Service: "web", Schedule: &agentapi.JobSchedule{At: "03:00"}}}
	send("GET", job, "", 200, `"saves":[{"service":"web"`, `"schedule":{"at":"03:00","zone":"Asia/Tokyo"}`)
	send("POST", save+"/web/pause", "", 204)
	if listed = send("GET", job, "", 200, `"saves":[{"service":"web"`); strings.Count(listed, `"paused"`) != 1 || strings.Count(listed, `"next"`) != 1 {
		t.Fatal("the save is paused and the job is not", listed)
	}
	send("POST", save+"/web/resume", "", 204)
	if listed = send("GET", job, "", 200); strings.Contains(listed, `"paused"`) || strings.Count(listed, `"next"`) != 2 {
		t.Fatal(listed)
	}
	send("POST", save+"/report/pause", "", 404, "no_schedule")

	const zone = "/api/time-zone"
	send("GET", zone, "", 200, `{"zone":"Asia/Tokyo","from":"container"}`)
	send("PUT", zone, `{"zone":"Europe/London"}`, 200, `{"zone":"Europe/London","from":"set"}`)
	send("GET", job, "", 200, `"zone":"Europe/London"`)
	for _, bad := range []string{"", "{}", `{"zone":"Mars/Olympus"}`, `{"zone":"Local"}`, `{"zone":"../x"}`, `{"name":"UTC"}`} {
		send("PUT", zone, bad, 400)
	}
	send("GET", zone, "", 200, `"zone":"Europe/London"`)
	send("DELETE", zone, "", 200, `{"zone":"Asia/Tokyo","from":"container"}`)

	s.audit.Flush()
	for action, object := range map[string]string{"stack.job.pause": "example/report", "stack.job.resume": "example/report", "stack.save.pause": "example/web", "stack.save.resume": "example/web", "time-zone.set": "", "time-zone.clear": ""} {
		page, err := s.audit.Read(action, 0, 20)
		testutil.OK(t, err)
		if len(page.Entries) == 0 || object != "" && page.Entries[len(page.Entries)-1].Object != object {
			t.Errorf("%s does not name %q: %+v", action, object, page.Entries)
		}
	}
}
