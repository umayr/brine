package web

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/findings"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/testutil"
)

// A failed container's last lines are read when its request is opened, escaped,
// and never saved in the record.
func TestRecordShowsTheOutputOfWhatFailed(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	sent := time.Now()
	app := &agentapi.DeployResource{Kind: "container", Name: "web-app"}
	r.host.Failed = []*agentapi.FailedOutput{{Resource: app, Lines: []string{"boot", "<script>alert(1)</script>"}}}
	rec := &hostdeploy.Record{Version: 1, RequestID: strings.Repeat("a", 32), Stack: "web", StackID: "web", Host: "h1", State: hostdeploy.StateRecorded, Outcome: "failed", Action: "up", SentAt: &sent}
	rec.Result, _ = protojson.Marshal(&agentapi.DeployResult{Outcome: "failed", Reason: "exited",
		Steps: []*agentapi.DeployStep{hosttest.FailedStep("waiting", "container", "web-app", 3)}})
	testutil.OK(t, r.svc.Store.Save(rec))
	path := "/web/stacks/local/web/host/status?request=" + rec.RequestID
	w := r.do("GET", path, r.session, nil)
	body := w.Body.String()
	// The reason is said once, and not that there is none.
	if strings.Count(withoutBrief(body), "Web-app ended with exit code 3.") != 1 || strings.Contains(body, "No reason") {
		t.Fatalf("reason: %s", body)
	}
	if w.Code != 200 || !strings.Contains(body, `aria-label="Last output of container web-app"`) || !strings.Contains(body, "boot\n&lt;script&gt;") || r.host.OutputReads != 1 {
		t.Fatalf("%d reads=%d %s", w.Code, r.host.OutputReads, body)
	}
	saved, err := r.svc.Store.Load("web", rec.RequestID)
	if err != nil || strings.Contains(string(saved.Result), "boot") {
		t.Fatalf("saved: %v %s", err, saved.Result)
	}
	if w := r.do("GET", path, nil, nil); strings.Contains(w.Body.String(), "boot") || w.Code == 200 || r.host.OutputReads != 1 {
		t.Fatalf("signed out: %d reads=%d", w.Code, r.host.OutputReads)
	}
	// Another stack's address does not reach it either.
	if w := r.do("GET", strings.Replace(path, "/web/host", "/other/host", 1), r.session, nil); strings.Contains(w.Body.String(), "boot") || r.host.OutputReads != 1 {
		t.Fatalf("another stack: %d reads=%d", w.Code, r.host.OutputReads)
	}
	r.host.OutputErr = errors.New("away")
	if body := r.do("GET", path, r.session, nil).Body.String(); !strings.Contains(body, "The output of container web-app could not be read") {
		t.Fatalf("unreadable: %s", body)
	}
	// Nor is output that the host no longer has shown as none.
	r.host.OutputErr, r.host.Failed = nil, nil
	if body := r.do("GET", path, r.session, nil).Body.String(); !strings.Contains(body, "The output of container web-app could not be read") {
		t.Fatalf("gone: %s", body)
	}
}

// A host that cannot be asked while a deploy runs is a lost connection and not
// an unknown outcome: the page keeps asking, and shows what it knew last.
func TestRecordOfALostConnectionKeepsAsking(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	now := time.Now()
	rec := &hostdeploy.Record{Version: 1, RequestID: strings.Repeat("a", 32), Stack: "web", StackID: "web", Host: "h1", State: hostdeploy.StateSending, Action: "up", SentAt: &now}
	testutil.OK(t, r.svc.Store.Save(rec))
	running := &agentapi.DeployResult{RequestId: rec.RequestID, Outcome: "running", Steps: []*agentapi.DeployStep{
		{Kind: "replacing", State: "running", Resource: &agentapi.DeployResource{Kind: "container", Name: "app-web", Service: "web"}, Start: timestamppb.New(now)}}}
	r.host.Answered = &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Result{Result: running}}
	path := "/web/stacks/local/web/host/status?request=" + rec.RequestID
	read := func() string { return r.do("GET", path, r.session, nil).Body.String() }
	if body := read(); !strings.Contains(body, "<span>Replacing web</span>") || strings.Contains(body, "Connection lost") || !strings.Contains(body, `every 3s"`) {
		t.Fatalf("running: %s", body)
	}
	r.host.StatusErr = errors.New("away")
	body := read()
	for _, want := range []string{`data-words="Connection lost, checking"`, `data-level="unknown"`, `data-deploy-steps="checking"`, "Replacing web, outcome unknown", `every 3s"`} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q in %s", want, body)
		}
	}
	// Then the host's own answer.
	r.host.StatusErr, running.Outcome, running.Steps[0].State = nil, "unknown", "unknown"
	if body := read(); strings.Contains(body, "Connection lost") || !strings.Contains(body, `data-deploy-steps="unknown"`) {
		t.Fatalf("unknown: %s", body)
	}
}

// said is a course as "words state at".
func said(c deployCourse) (out []string) {
	for _, s := range c.Steps {
		out = append(out, strings.TrimSpace(s.Words+" ["+s.State+"] "+s.At))
	}
	return out
}

func TestCourseOfARequest(t *testing.T) {
	t.Parallel()
	sent := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	hosts := sent.Add(-time.Hour) // its clock is an hour behind
	web := &agentapi.DeployResource{Kind: "container", Name: "app-web", Service: "web"}
	step := func(kind, state string, from, to int) *agentapi.DeployStep {
		s := &agentapi.DeployStep{Kind: kind, State: state, Start: timestamppb.New(hosts.Add(time.Duration(from) * time.Second))}
		if to >= 0 {
			s.End = timestamppb.New(hosts.Add(time.Duration(to) * time.Second))
		}
		if kind != "checking" {
			s.Resource = web
		}
		return s
	}
	course := func(outcome string, steps ...*agentapi.DeployStep) deployCourse {
		rec := &hostdeploy.Record{State: hostdeploy.StateRecorded, Outcome: hostdeploy.Outcome(outcome), SentAt: &sent}
		rec.Result, _ = protojson.Marshal(&agentapi.DeployResult{Outcome: outcome, Steps: steps})
		return courseOf(rec)
	}
	check := func(name string, c deployCourse, state, took, now string, want ...string) {
		t.Helper()
		present := ""
		if s := c.Now(); s != nil {
			present = s.Words
		}
		if c.State != state || c.Took != took || present != now || !slices.Equal(said(c), want) {
			t.Errorf("%s: %s %q now %q\n%q", name, c.State, c.Took, present, said(c))
		}
	}

	running := course("running", step("checking", "done", 0, 2), step("replacing", "running", 2, -1))
	check("running", running, "running", "", "Replacing web", "Sent [done] 0:00", "Checked [done] 0:02", "Replacing web [running]")
	if at := running.Now().Start; !at.Equal(sent.Add(2 * time.Second)) {
		t.Errorf("the step began at %s", at)
	}
	// A host that cannot be asked: the step may be over, and nothing says so.
	running.lose()
	check("lost", running, "checking", "", "Replacing web, outcome unknown", "Sent [done] 0:00", "Checked [done] 0:02", "Replacing web, outcome unknown [unknown]")

	check("done", course("succeeded", step("checking", "done", 0, 2), step("health", "done", 2, 61)), "done", "1:01", "",
		"Sent [done] 0:00", "Checked [done] 0:02", "Web healthy [done] 1:01")
	failing := step("waiting", "failed", 2, 5)
	failing.Cause, failing.ExitCode = "exited", new(int32)
	*failing.ExitCode = 3
	failed := course("failed", step("checking", "done", 0, 2), failing, step("returning", "done", 5, 6))
	check("failed", failed, "failed", "0:06", "", "Sent [done] 0:00", "Checked [done] 0:02", "Web did not stay up [failed] 0:05", "Put web back [done] 0:06")
	if failed.Reason != "Web ended with exit code 3." || failed.Cause != "exited" {
		t.Errorf("reason %q, cause %q", failed.Reason, failed.Cause)
	}
	// The end of an unknown step is not known, so neither is how long it took.
	check("unknown", course("unknown", step("checking", "done", 0, 2), step("starting", "unknown", 2, -1)), "unknown", "", "",
		"Sent [done] 0:00", "Checked [done] 0:02", "Starting web, outcome unknown [unknown]")

	fenced := &hostdeploy.Record{State: hostdeploy.StateRecorded, Outcome: hostdeploy.OutcomeDeclined, Fenced: true, SentAt: &sent}
	check("fenced", courseOf(fenced), "declined", "", "", "Never arrived [failed]")
	check("sending", courseOf(&hostdeploy.Record{State: hostdeploy.StateSending, SentAt: &sent}), "sending", "", "Sending", "Sending [running]")
	if c := courseOf(&hostdeploy.Record{State: hostdeploy.StateReviewed}); c.State != "" || c.Now() != nil {
		t.Errorf("a plan that was not sent has a course: %+v", c)
	}
}

func TestWhyAStepFailed(t *testing.T) {
	t.Parallel()
	code := int32(137)
	for want, step := range map[string]*agentapi.DeployStep{
		"Web ran out of memory and was killed.": {Kind: "waiting", Cause: "out_of_memory", ExitCode: &code},
		"Web was killed (exit code 137).":       {Kind: "waiting", Cause: "exited", ExitCode: &code},
		"Web ended by itself.":                  {Kind: "waiting", Cause: "exited"},
		"The health check of web failed.":       {Kind: "health", Cause: "unhealthy"},
		"Web was not healthy in time.":          {Kind: "health", Cause: "timeout"},
		"Web was not up in time.":               {Kind: "waiting", Cause: "timeout"},
		"The image web could not be pulled.":    {Kind: "pulling", Cause: "image_unavailable"},
		"":                                      {Kind: "starting", Cause: "a_new_reason"},
	} {
		if got := findings.FailedWords(step, "web"); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}
