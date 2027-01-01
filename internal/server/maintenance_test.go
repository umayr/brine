//go:build linux || darwin

package server

// Stop all and Bring back of a host.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/routines"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

var maintenanceRoutes = []string{
	"GET /web/hosts/h1/stop-all", "POST /web/hosts/h1/stop-all", "POST /web/hosts/h1/bring-back",
	"POST /web/hosts/h1/maintenance/stop", "POST /web/hosts/h1/maintenance/dismiss",
	"POST /api/hosts/h1/stop-all", "POST /api/hosts/h1/bring-back",
}

// Nobody below a deployer, and no session without its CSRF token, stops a
// host's stacks or brings them back.
func TestWhoMayNotStopAll(t *testing.T) {
	t.Parallel()
	f := withStack(t)
	viewer := f.session(t, "sso:viewer", auth.RoleViewer)
	deployer := f.session(t, "sso:deployer", auth.RoleDeployer)
	token := f.token(t, "ci", auth.RoleViewer)
	for _, route := range maintenanceRoutes {
		method, path, _ := strings.Cut(route, " ")
		refused := map[string]*http.Request{
			"signed out":     fixtureRequest(method, path, ""),
			"a viewer":       f.as(viewer, true, method, path),
			"viewer's token": withToken(token, method, path),
		}
		if method == http.MethodPost {
			refused["no CSRF"] = f.as(deployer, false, method, path)
		}
		for who, r := range refused {
			if code := f.send(r).Code; code != http.StatusUnauthorized && code != http.StatusForbidden && code != http.StatusFound && code != http.StatusSeeOther {
				t.Errorf("%s, %s: %d", who, route, code)
			}
		}
		// A deployer gets as far as the host, which is not there.
		if code := f.send(f.as(deployer, true, method, path)).Code; code != http.StatusNotFound {
			t.Errorf("a deployer, %s: %d", route, code)
		}
	}
}

// A person or a token with chosen stacks, or with all stacks in a limited
// token, neither reads nor presses it.
func TestChosenStacksDoNotReachMaintenance(t *testing.T) {
	t.Parallel()
	f := newHeldFixture(t)
	mine := f.pairHosts(t)
	held := f.held(t, "dora", stackLine(mine, auth.LevelDeploy))
	for _, route := range append(slices.Clone(maintenanceRoutes), "GET /api/hosts/h1", "GET /web/hosts/h1/maintenance") {
		method, path, _ := strings.Cut(strings.Replace(route, "h1", mine.Host, 1), " ")
		if code := f.send(f.as(held, true, method, path)).Code; code != http.StatusForbidden && code != http.StatusNotFound {
			t.Errorf("a held person, %s: %d", route, code)
		}
	}
	if m, err := f.s.routines.Maintenance(mine.Host); err != nil || m.Run != nil {
		t.Errorf("something was started: %+v %v", m, err)
	}

	c := newLimitedRig(t)
	var token string
	err := errors.New("not admitted")
	c.asOwner(func(r *http.Request) {
		token, err = c.authn.CreateLimitedToken(r, c.password, "all", auth.Limit{Right: auth.RightDeploy, All: true}, time.Hour)
	})
	testutil.OK(t, err)
	for _, route := range append(slices.Clone(maintenanceRoutes), "GET /api/hosts/h1") {
		method, path, _ := strings.Cut(route, " ")
		if code := c.send(withToken(token, method, path)).Code; code != http.StatusForbidden && code != http.StatusSeeOther {
			t.Errorf("a limited token, %s: %d", route, code)
		}
	}
}

// maintenanceRig is the automation rig's host with the stack "example", a
// second one, one that is stopped and one that Brine runs in.
func maintenanceRig(t *testing.T) (*Server, *syntheticHost) {
	t.Helper()
	s, _, host, _ := hostAutomationRig(t)
	for _, name := range []string{"db", "idle", "brine"} {
		st, err := s.Stacks.Create(name, "engine = \"docker\"\n")
		testutil.OK(t, err)
		testutil.OK(t, s.Stacks.SetHost(st.ID, "h1"))
	}
	own := stackContainer("brine", "web", "running")
	own.Self = true
	host.existing = []*agentapi.Container{stackContainer("example", "web", "running"), stackContainer("db", "db", "running"),
		stackContainer("db", "admin", "exited"), stackContainer("idle", "web", "exited"), own}
	return s, host
}

func stackContainer(stack, service, state string) *agentapi.Container {
	status := "Up 1 hour"
	if state == "exited" {
		status = "Exited (0) 1 second ago"
	}
	return &agentapi.Container{Id: stack + "-" + service, Name: stack + "-" + service, Stack: stack, State: state, Status: status,
		Labels: map[string]string{"dill.stack": stack, "dill.service": service}}
}

// stopAllContainers is the host once its stacks are stopped.
func stopAllContainers(host *syntheticHost) {
	for _, c := range host.existing {
		if !c.Self {
			c.State, c.Status = "exited", "Exited (0) 1 second ago"
		}
	}
}

// asOwner is a request of the rig's owner's token.
func asOwner(s *Server, method, path string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	r.Host = "localhost"
	r.Header.Set("Authorization", "Bearer fixture-token")
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, r)
	return w
}

func maintenanceCall(t *testing.T, s *Server, method, path string, into any) int {
	t.Helper()
	w := asOwner(s, method, path)
	s.routines.Wait()
	if into != nil {
		if err := json.Unmarshal(w.Body.Bytes(), into); err != nil {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
	}
	return w.Code
}

// onEdge is the stack of that name on the rig's host.
func onEdge(t *testing.T, s *Server, name string) *store.Stack {
	t.Helper()
	st, err := s.Stacks.Find("h1", name)
	testutil.OK(t, err)
	return st
}

type maintenanceAnswer struct {
	Maintenance struct {
		Stopped []string
		Run     routines.Run
	}
}

func keptOn(t *testing.T, s *Server) maintenanceAnswer {
	t.Helper()
	var out maintenanceAnswer
	if code := maintenanceCall(t, s, http.MethodGet, "/api/hosts/edge", &out); code != http.StatusOK {
		t.Fatal(code)
	}
	slices.Sort(out.Maintenance.Stopped)
	return out
}

func asked(host *syntheticHost) (out []string) {
	for _, r := range host.asked {
		verb := strings.ToLower(strings.TrimPrefix(r.GetAction().String(), "DEPLOY_ACTION_"))
		words := append([]string{verb, r.GetStack()}, r.GetServices()...)
		if r.GetNoDeps() {
			words = append(words, "alone")
		}
		out = append(out, strings.Join(words, " "))
	}
	host.asked = nil
	return out
}

func TestStopAllAndBringBackAreTheStacksOwnRequests(t *testing.T) {
	t.Parallel()
	s, host := maintenanceRig(t)
	running := host.existing
	host.existing = nil
	for _, name := range []string{"example", "db"} {
		_, err := s.deploys.Run(t.Context(), onEdge(t, s, name).ID, "admin", hostdeploy.ActionUp, "", nil)
		testutil.OK(t, err)
	}
	asked(host)
	host.existing = running
	// The confirmation lists it all, and sends nothing.
	review := asOwner(s, http.MethodGet, "/web/hosts/h1/stop-all").Body.String()
	at := func(text string) int { return strings.Index(review, text) }
	if !(at("data-stops") < at("<bdi>example</bdi>") && at("<bdi>example</bdi>") < at("<bdi>db</bdi>") && at("<bdi>db</bdi>") < at("data-leaves") &&
		at("data-leaves") < at("runs Brine")) || !strings.Contains(review, "<small>db</small>") || len(asked(host)) != 0 {
		t.Fatal(review)
	}
	var stopped struct {
		Stops  []string
		Leaves []struct{ Stack, Why string }
	}
	if code := maintenanceCall(t, s, http.MethodPost, "/api/hosts/edge/stop-all", &stopped); code != http.StatusAccepted {
		t.Fatal(code)
	}
	// In the reverse of the order to start them.
	if want := "example,db"; strings.Join(stopped.Stops, ",") != want {
		t.Fatalf("stops %v", stopped.Stops)
	}
	if got := stopped.Leaves; len(got) != 2 || got[0].Stack != "idle" || got[0].Why != "stopped" || got[1].Stack != "brine" || got[1].Why != "runs Brine" {
		t.Fatalf("leaves %+v", got)
	}
	if got := asked(host); strings.Join(got, ",") != "stop example,stop db" {
		t.Fatalf("asked %v", got)
	}
	if got := keptOn(t, s); strings.Join(got.Maintenance.Stopped, ",") != "edge/db,edge/example" || got.Maintenance.Run.State != routines.Done {
		t.Fatalf("%+v", got)
	}
	log, err := os.ReadFile(s.audit.Path())
	testutil.OK(t, err)
	for _, want := range []string{`"action":"host.stop-all"`, `"action":"stack.stop"`} {
		if !strings.Contains(string(log), want) {
			t.Errorf("the audit log has no %s", want)
		}
	}
	stopAllContainers(host)

	// Neither the start of apps whose storage is back nor the restart of
	// unhealthy ones touches what is stopped.
	for _, name := range []string{"example", "db"} {
		st := onEdge(t, s, name)
		if _, err := s.deploys.MayKeep(t.Context(), st); !errors.Is(err, deploys.ErrStoppedByPerson) {
			t.Errorf("the keeper may start %s: %v", name, err)
		}
		if !s.deploys.Stops(st).Stopped() || !s.maintained(st) {
			t.Errorf("%s is not left as stopped", name)
		}
		if why, _ := s.deploys.UpdateState(t.Context(), st); why != deploys.StackStopped {
			t.Errorf("an update of %s would not pass it over: %q", name, why)
		}
	}

	if code := maintenanceCall(t, s, http.MethodPost, "/api/hosts/edge/bring-back", nil); code != http.StatusAccepted {
		t.Fatal(code)
	}
	// db ran only in part: what ran is started, and nothing with it.
	if got := asked(host); strings.Join(got, ",") != "start db db alone,start example" {
		t.Fatalf("asked %v", got)
	}
	if got := keptOn(t, s); len(got.Maintenance.Stopped) != 0 || got.Maintenance.Run.State != routines.Done {
		t.Fatalf("%+v", got)
	}
	if s.maintained(onEdge(t, s, "example")) {
		t.Error("a stack that is back is still held")
	}
}

// A no and a failure do not stop the rest and are told with their reason. What
// was not stopped is not brought back.
func TestStopAllGoesOnPastANo(t *testing.T) {
	t.Parallel()
	s, host := maintenanceRig(t)
	host.declines = map[string]string{"example": "someone is watching"}
	maintenanceCall(t, s, http.MethodPost, "/api/hosts/h1/stop-all", nil)
	got := keptOn(t, s)
	items := got.Maintenance.Run.Items
	if strings.Join(got.Maintenance.Stopped, ",") != "edge/db" || items[0].State != routines.Refused || items[0].Words != "web: someone is watching" || items[1].State != routines.Succeeded {
		t.Fatalf("%+v", got)
	}
	// The page says so, with the reason.
	page := asOwner(s, http.MethodGet, "/web/hosts/h1/maintenance")
	for _, want := range []string{"Stopped for maintenance", "1 stack", "web: someone is watching", `id="host-bring-back"`} {
		if !strings.Contains(page.Body.String(), want) {
			t.Errorf("the notice lacks %q: %s", want, page.Body)
		}
	}
	// A failed start stays.
	stopAllContainers(host)
	host.declines, host.outcome, host.reason = nil, "failed", "unhealthy"
	maintenanceCall(t, s, http.MethodPost, "/api/hosts/h1/bring-back", nil)
	if got = keptOn(t, s); strings.Join(got.Maintenance.Stopped, ",") != "edge/db" || got.Maintenance.Run.Items[0].State != routines.Failed {
		t.Fatalf("%+v", got)
	}
}

// A host that is slow to answer, as one may be just after it started, is asked
// again, and is sent each request once.
func TestBringBackAsksASlowHostAgain(t *testing.T) {
	t.Parallel()
	s, host := maintenanceRig(t)
	maintenanceCall(t, s, http.MethodPost, "/api/hosts/h1/stop-all", nil)
	stopAllContainers(host)
	asked(host)
	host.notReady = 1
	maintenanceCall(t, s, http.MethodPost, "/api/hosts/h1/bring-back", nil)
	got := keptOn(t, s)
	if host.notReady != 0 || len(got.Maintenance.Stopped) != 0 || got.Maintenance.Run.State != routines.Done {
		t.Fatalf("%d not ready, %+v", host.notReady, got)
	}
	if got := asked(host); strings.Join(got, ",") != "start db db alone,start example" {
		t.Fatalf("asked %v", got)
	}
}

// What a person started or stopped since is left alone, and a host whose
// containers cannot be read is not touched.
func TestBringBackLeavesWhatAPersonTouched(t *testing.T) {
	t.Parallel()
	s, host := maintenanceRig(t)
	maintenanceCall(t, s, http.MethodPost, "/api/hosts/h1/stop-all", nil)
	stopAllContainers(host)
	asked(host)
	id := onEdge(t, s, "example").ID
	// A person starts it and stops it again.
	for _, action := range []hostdeploy.Action{hostdeploy.ActionStart, hostdeploy.ActionStop} {
		_, err := s.deploys.RunServices(context.WithoutCancel(t.Context()), id, "admin", action, nil)
		testutil.OK(t, err)
	}
	asked(host)

	host.unlisted = true
	maintenanceCall(t, s, http.MethodPost, "/api/hosts/h1/bring-back", nil)
	if got := keptOn(t, s); len(asked(host)) != 0 || strings.Join(got.Maintenance.Stopped, ",") != "edge/db" {
		t.Fatalf("with a host that cannot be read: %+v", got)
	}
	if code := maintenanceCall(t, s, http.MethodPost, "/api/hosts/h1/stop-all", nil); code < 400 {
		t.Errorf("stop all of a host that cannot be read: %d", code)
	}
	host.unlisted = false
	maintenanceCall(t, s, http.MethodPost, "/api/hosts/h1/bring-back", nil)
	if got := asked(host); strings.Join(got, ",") != "start db db alone" {
		t.Fatalf("asked %v", got)
	}
	if got := keptOn(t, s); len(got.Maintenance.Stopped) != 0 {
		t.Fatalf("%+v", got)
	}
	if code := maintenanceCall(t, s, http.MethodPost, "/api/hosts/h1/bring-back", nil); code != http.StatusConflict {
		t.Errorf("bring back with nothing left: %d", code)
	}
}

// A routine that acts by itself takes no step on a stack stopped for
// maintenance, not even one that stops it.
func TestScheduledRoutineLeavesAMaintainedStack(t *testing.T) {
	t.Parallel()
	s, host := maintenanceRig(t)
	maintenanceCall(t, s, http.MethodPost, "/api/hosts/h1/stop-all", nil)
	stopAllContainers(host)
	asked(host)
	st := onEdge(t, s, "example")
	m := routines.Target{Stack: st.ID, Name: st.Name, Identity: webhookStackID(st), TargetID: hostTargetID("h1")}
	for _, action := range []string{routines.Backup, routines.Job, routines.Update, routines.Restart, routines.Stop} {
		m.Job = "copy"
		got := routineDoes{s}.Schedule(t.Context(), routines.Routine{Name: "nightly"}, m, routines.Item{Action: action, ID: st.ID},
			routines.Before{Stopped: true}, func(routines.Item) bool { return true })
		if got.State != routines.Skipped || got.Reason != webhooks.ReasonMaintenance {
			t.Errorf("%s: %+v", action, got)
		}
	}
	if got := asked(host); len(got) != 0 {
		t.Errorf("sent %v", got)
	}
}

// A stack's schedules, webhooks and update rules all come as triggers. None
// starts a stack stopped for maintenance, and none raises an alert. A person's
// own Start takes it out.
func TestNoTriggerStartsAMaintainedStack(t *testing.T) {
	t.Parallel()
	s, host := maintenanceRig(t)
	var kinds []string
	for _, kind := range webhooks.AlertKinds() {
		kinds = append(kinds, kind.ID)
	}
	_, err := s.webhooks.SaveAlertDestination(t.Context(), webhooks.AlertInput{Kind: webhooks.AlertNtfy, Address: "https://ntfy.example.invalid/a", Kinds: kinds})
	testutil.OK(t, err)
	maintenanceCall(t, s, http.MethodPost, "/api/hosts/h1/stop-all", nil)
	stopAllContainers(host)
	asked(host)
	st := onEdge(t, s, "example")
	d := s.webhookDispatcher.(*webhookDispatcher)
	n := 0
	trigger := func(action string, schedule *webhooks.DailySchedule) webhooks.TriggerResult {
		n++
		return run(d, webhooks.Trigger{Name: "nightly", StackID: webhookStackID(st), TargetID: hostTargetID("h1"), Action: action,
			Schedule: schedule, Enabled: true}, fmt.Sprint("maintained", n))
	}
	for _, action := range []string{"deploy", webhooks.ActionUpdate, webhooks.ActionAutoUpdate, "start", "restart", "stop"} {
		for _, schedule := range []*webhooks.DailySchedule{nil, {At: "03:00", Zone: "UTC"}} {
			if got := trigger(action, schedule); got.Status != webhooks.StatusRejected || got.Reason != webhooks.ReasonMaintenance {
				t.Errorf("%s, schedule %t: %+v", action, schedule != nil, got)
			}
		}
	}
	if got := asked(host); len(got) != 0 {
		t.Errorf("sent %v", got)
	}
	destinations, err := s.webhooks.AlertDestinations(t.Context())
	testutil.OK(t, err)
	if destinations[0].Waiting != 0 {
		t.Errorf("%d alerts", destinations[0].Waiting)
	}

	// A person starts it and stops it again: that is their own stop, and no
	// longer maintenance.
	for _, action := range []hostdeploy.Action{hostdeploy.ActionStart, hostdeploy.ActionStop} {
		_, err := s.deploys.Run(t.Context(), st.ID, "admin", action, "", nil)
		testutil.OK(t, err)
	}
	asked(host)
	if s.maintained(st) {
		t.Error("still maintained")
	}
	if got := trigger("start", nil); got.Reason == webhooks.ReasonMaintenance || len(asked(host)) != 1 {
		t.Errorf("a start after a person's own: %+v", got)
	}
}

// What the confirmation listed is stopped, and nothing that started after it.
// What is outside the stacks is counted and left.
func TestOnlyWhatWasConfirmedIsStopped(t *testing.T) {
	t.Parallel()
	s, host := maintenanceRig(t)
	loose := &agentapi.Container{Id: "loose", Name: "loose", State: "running", Status: "Up 1 hour"}
	theirs := stackContainer("by-hand", "web", "running")
	host.existing = append(host.existing, loose, theirs)
	review := asOwner(s, http.MethodGet, "/web/hosts/h1/stop-all").Body.String()
	if !strings.Contains(review, "2 other containers") {
		t.Error("the confirmation does not say what else stays", review)
	}
	form := url.Values{}
	for _, m := range regexp.MustCompile(`name="stack" value="([^"]+)"`).FindAllStringSubmatch(review, -1) {
		form.Add("stack", html.UnescapeString(m[1]))
	}
	if len(form["stack"]) != 2 {
		t.Fatal(form, review)
	}
	// idle starts between the two presses.
	for _, c := range host.existing {
		if c.Stack == "idle" {
			c.State, c.Status = "running", "Up 1 second"
		}
	}
	post := func(form url.Values) int {
		r := httptest.NewRequest(http.MethodPost, "/web/hosts/h1/stop-all", strings.NewReader(form.Encode()))
		r.Host = "localhost"
		r.Header.Set("Authorization", "Bearer fixture-token")
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, r)
		s.routines.Wait()
		return w.Code
	}
	if code := post(url.Values{}); code != http.StatusConflict || len(asked(host)) != 0 {
		t.Fatal("a form that confirms nothing", code)
	}
	if code := post(form); code != http.StatusSeeOther {
		t.Fatal(code)
	}
	if got := asked(host); strings.Join(got, ",") != "stop example,stop db" {
		t.Fatalf("asked %v", got)
	}
	// The API has no confirmation to hold to, and reads what runs then.
	var answer struct {
		Stops  []string
		Others int `json:"other_containers"`
	}
	stopAllContainers(host)
	for _, c := range host.existing {
		if c.Stack == "idle" || c.Stack == "" || c.Stack == "by-hand" {
			c.State, c.Status = "running", "Up 1 second"
		}
	}
	if code := maintenanceCall(t, s, http.MethodPost, "/api/hosts/h1/stop-all", &answer); code != http.StatusAccepted ||
		strings.Join(answer.Stops, ",") != "idle" || answer.Others != 2 {
		t.Fatal(code, answer)
	}
}

// Dismiss ends it without starting anything.
func TestDismissStartsNothing(t *testing.T) {
	t.Parallel()
	s, host := maintenanceRig(t)
	maintenanceCall(t, s, http.MethodPost, "/api/hosts/h1/stop-all", nil)
	asked(host)
	w := asOwner(s, http.MethodPost, "/web/hosts/h1/maintenance/dismiss")
	if w.Code != http.StatusSeeOther || len(keptOn(t, s).Maintenance.Stopped) != 0 || len(asked(host)) != 0 {
		t.Fatal(w.Code, w.Body)
	}
}

// A start that did not work is Bring back's own, so the next press tries again.
func TestBringBackTriesAgainWhatItCouldNotStart(t *testing.T) {
	t.Parallel()
	s, host := maintenanceRig(t)
	maintenanceCall(t, s, http.MethodPost, "/api/hosts/h1/stop-all", nil)
	stopAllContainers(host)
	asked(host)
	host.outcome = "failed"
	maintenanceCall(t, s, http.MethodPost, "/api/hosts/h1/bring-back", nil)
	asked(host)
	host.outcome = "succeeded"
	maintenanceCall(t, s, http.MethodPost, "/api/hosts/h1/bring-back", nil)
	if got := asked(host); strings.Join(got, ",") != "start db db alone,start example" {
		t.Fatalf("asked %v", got)
	}
	if got := keptOn(t, s); len(got.Maintenance.Stopped) != 0 {
		t.Fatalf("%+v", got)
	}
}

// Stop all again keeps what an earlier one found running of a stack it stopped
// only in part, and a stop that is refused leaves the earlier one as it was.
func TestStopAllAgainKeepsWhatTheFirstFound(t *testing.T) {
	t.Parallel()
	s, host := maintenanceRig(t)
	worker := stackContainer("example", "worker", "running")
	host.existing = append(host.existing, worker)
	host.outcome = "failed"
	maintenanceCall(t, s, http.MethodPost, "/api/hosts/h1/stop-all", nil)
	// The stop took the worker and left web, and db runs again by hand.
	worker.State, worker.Status = "exited", "Exited (0) 1 second ago"
	host.outcome, host.declines = "succeeded", map[string]string{"db": "someone is watching"}
	maintenanceCall(t, s, http.MethodPost, "/api/hosts/h1/stop-all", nil)
	if got := keptOn(t, s); strings.Join(got.Maintenance.Stopped, ",") != "edge/db,edge/example" {
		t.Fatalf("%+v", got)
	}
	stopAllContainers(host)
	asked(host)
	host.declines = nil
	maintenanceCall(t, s, http.MethodPost, "/api/hosts/h1/bring-back", nil)
	if got := asked(host); strings.Join(got, ",") != "start db db alone,start example" {
		t.Fatalf("asked %v", got)
	}
}

// The record of the stop goes once many requests came after it. What came after
// is still told by when the stack was stopped.
func TestMaintenanceOutlivesTheStopsRecord(t *testing.T) {
	t.Parallel()
	s, host := maintenanceRig(t)
	maintenanceCall(t, s, http.MethodPost, "/api/hosts/h1/stop-all", nil)
	stopAllContainers(host)
	st := onEdge(t, s, "example")
	kept, held := s.routines.Held(webhookStackID(st))
	if !held {
		t.Fatal("not held")
	}
	// A person starts and stops it until the record is gone.
	for range 14 {
		for _, action := range []hostdeploy.Action{hostdeploy.ActionStart, hostdeploy.ActionStop} {
			_, err := s.deploys.Run(t.Context(), st.ID, "admin", action, "", nil)
			testutil.OK(t, err)
		}
	}
	if _, err := s.deploys.Requests.Store.Load(st.ID, kept.Since); !errors.Is(err, hostdeploy.ErrNotFound) {
		t.Fatal("the record is still there", err)
	}
	if s.maintained(st) {
		t.Error("still maintained")
	}
	asked(host)
	maintenanceCall(t, s, http.MethodPost, "/api/hosts/h1/bring-back", nil)
	if got := asked(host); strings.Join(got, ",") != "start db db alone" {
		t.Fatalf("asked %v", got)
	}
	if got := keptOn(t, s); len(got.Maintenance.Stopped) != 0 {
		t.Fatalf("%+v", got)
	}
}

// Records that cannot be read count as maintained.
func TestWhatCannotBeReadIsMaintained(t *testing.T) {
	t.Parallel()
	s, host := maintenanceRig(t)
	maintenanceCall(t, s, http.MethodPost, "/api/hosts/h1/stop-all", nil)
	stopAllContainers(host)
	st := onEdge(t, s, "example")
	kept, _ := s.routines.Held(webhookStackID(st))
	files, err := filepath.Glob(filepath.Join(s.Config.DataDir, "host-deploys", "*", kept.Since+".json"))
	testutil.OK(t, err)
	if len(files) != 1 {
		t.Fatal(files)
	}
	testutil.OK(t, os.WriteFile(files[0], []byte("{"), 0o600))
	if !s.maintained(st) {
		t.Error("not maintained")
	}
}

// stopAllDuringThePlan has Stop all come for the stack while its next plan is
// made: kept, and its stop not yet sent.
func stopAllDuringThePlan(t *testing.T, s *Server, host *syntheticHost, st *store.Stack) {
	t.Helper()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	var once sync.Once
	host.planned = func() {
		once.Do(func() {
			_, err := s.routines.Maintain(t.Context(), "h1", routines.Stop,
				[]routines.Target{{Stack: st.ID, Name: st.Name, Identity: webhookStackID(st)}},
				routines.Person{}, func() bool { <-release; return false })
			if err != nil {
				t.Error(err)
			}
		})
	}
}

// A trigger and a routine's job that were admitted before Stop all send nothing
// after it, and leave no plan open.
func TestStopAllWhileAutomaticWorkIsPlanned(t *testing.T) {
	t.Parallel()
	for name, work := range map[string]func(*testing.T, *Server, *syntheticHost, *store.Stack){
		"a trigger": func(t *testing.T, s *Server, host *syntheticHost, st *store.Stack) {
			stopAllDuringThePlan(t, s, host, st)
			d := s.webhookDispatcher.(*webhookDispatcher)
			got := run(d, webhooks.Trigger{Name: "nightly", StackID: webhookStackID(st), TargetID: hostTargetID("h1"), Action: "deploy", Enabled: true}, "late")
			if got.Status != webhooks.StatusRejected || got.Reason != webhooks.ReasonMaintenance {
				t.Errorf("%+v", got)
			}
		},
		"a routine's job": func(t *testing.T, s *Server, host *syntheticHost, st *store.Stack) {
			stopAllDuringThePlan(t, s, host, st)
			got := routineDoes{s}.startJob(t.Context(), "schedule", true, st, "sync", routines.Item{ID: st.ID, Action: routines.Job, Job: "sync"},
				func(routines.Item) bool { return true })
			if got.State != routines.Skipped || got.Reason != webhooks.ReasonMaintenance || got.RequestID != "" {
				t.Errorf("%+v", got)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, host := maintenanceRig(t)
			st := onEdge(t, s, "example")
			running := host.existing
			host.existing = nil
			_, err := s.deploys.Run(t.Context(), st.ID, "admin", hostdeploy.ActionUp, "", nil)
			testutil.OK(t, err)
			// The host keeps the files of the deploy, which a job is started from.
			records, err := s.deploys.Records(st.ID)
			testutil.OK(t, err)
			host.snapshots = []*agentapi.Snapshot{{SnapshotId: records[0].SnapshotID, Stack: st.Name, Digest: records[0].ArchiveDigest}}
			_, err = s.deploys.Run(t.Context(), st.ID, "admin", hostdeploy.ActionStop, "", nil)
			testutil.OK(t, err)
			host.existing = running
			asked(host)
			work(t, s, host, st)
			if got := asked(host); len(got) != 0 {
				t.Errorf("sent %v", got)
			}
			records, err = s.deploys.Records(st.ID)
			testutil.OK(t, err)
			if slices.ContainsFunc(records, func(r *hostdeploy.Record) bool { return r.State == hostdeploy.StateReviewed }) {
				t.Error("a plan is left open")
			}
		})
	}
}

// Just after Brine starts no agent is connected yet: a Bring back and a person's
// routine wait for it, and give up once the run is stopped.
func TestRunsWaitForAHostThatIsNotConnected(t *testing.T) {
	t.Parallel()
	comesBack := func(host *syntheticHost) {
		host.away.Store(true)
		time.AfterFunc(1500*time.Millisecond, func() { host.away.Store(false) })
	}
	t.Run("bring back", func(t *testing.T) {
		t.Parallel()
		s, host := maintenanceRig(t)
		maintenanceCall(t, s, http.MethodPost, "/api/hosts/h1/stop-all", nil)
		stopAllContainers(host)
		asked(host)
		comesBack(host)
		maintenanceCall(t, s, http.MethodPost, "/api/hosts/h1/bring-back", nil)
		if got := asked(host); strings.Join(got, ",") != "start db db alone,start example" {
			t.Fatalf("asked %v", got)
		}
	})
	t.Run("a routine", func(t *testing.T) {
		t.Parallel()
		s, host := maintenanceRig(t)
		st := onEdge(t, s, "example")
		do := routineDoes{s}
		target := routines.Target{Stack: st.ID, Name: st.Name, Identity: webhookStackID(st)}
		it := do.Plan(t.Context(), routines.Person{}, target, routines.Item{ID: st.ID, Action: routines.Stop, State: routines.Pending}, routines.Before{})
		if it.State != routines.Planned {
			t.Fatalf("%+v", it)
		}
		asked(host)
		host.away.Store(true)
		if got := do.Apply(t.Context(), routines.Person{}, target, it, routines.Before{}, func(routines.Item) bool { return false }); got.State != routines.NotRun {
			t.Errorf("a stopped run: %+v", got)
		}
		comesBack(host)
		if got := do.Apply(t.Context(), routines.Person{}, target, it, routines.Before{}, func(routines.Item) bool { return true }); got.State != routines.Succeeded {
			t.Errorf("%+v", got)
		}
	})
}

// What waited for its storage at Stop all was stopped by nobody, so that it is
// still started once the storage is back.
func TestBringBackLeavesWhatWaitsForStorageToStart(t *testing.T) {
	t.Parallel()
	s, d, host, tr := hostAutomationRig(t)
	if got := run(d, tr, "first"); got.Outcome != "success" {
		t.Fatalf("deploy: %+v", got)
	}
	now := time.Now()
	s.keeper.now = func() time.Time { return now }
	list := []engine.ContainerInfo{
		{ID: "web", Name: "example-web", Stack: "example", State: "exited", HoldsStorage: true, Labels: map[string]string{"dill.managed": "true", "dill.stack": "example", "dill.service": "web"}},
		{ID: "db", Name: "example-db", Stack: "example", State: "running", Labels: map[string]string{"dill.managed": "true", "dill.stack": "example", "dill.service": "db"}},
	}
	sample := func(storage agentapi.StorageState) {
		t.Helper()
		host.storage = &agentapi.CheckStorageResponse{Waiting: []string{"web"}, Storage: []*agentapi.HeldStorage{{Services: []string{"web"}, State: storage}}}
		testutil.OK(t, s.observeRuntime(t.Context(), runtimeSample{target: webhooks.Resource{ID: hostTargetID("h1"), Name: "edge", Kind: "host"}, listed: list,
			inspected: map[string]*engine.ContainerInfo{"web": &list[0], "db": &list[1]}, deploys: func(*store.Stack) bool { return true }}))
		s.keeper.workers.Wait()
		now = now.Add(time.Minute)
	}
	sample(agentapi.StorageState_STORAGE_STATE_MISSING)
	host.existing = []*agentapi.Container{stackContainer("example", "web", "exited"), stackContainer("example", "db", "running")}
	maintenanceCall(t, s, http.MethodPost, "/api/hosts/h1/stop-all", nil)
	stopAllContainers(host)
	maintenanceCall(t, s, http.MethodPost, "/api/hosts/h1/bring-back", nil)
	asked(host)
	sample(agentapi.StorageState_STORAGE_STATE_PRESENT)
	if got := asked(host); strings.Join(got, ",") != "start example web alone" {
		t.Fatalf("asked %v", got)
	}
}
