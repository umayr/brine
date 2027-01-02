package web

import (
	"context"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"google.golang.org/protobuf/encoding/protojson"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/routines"
	"github.com/umayr/brine/internal/webhooks"
)

func TestRoutineFormIsReadAsTheAPITakesIt(t *testing.T) {
	t.Parallel()
	got := readRoutineForm(url.Values{
		"version": {"3"}, "name": {" nightly "}, "day": {"sun"}, "at": {"03:00"}, "zone": {"UTC"},
		// The steps are in the order of their keys in the form, not of the numbers.
		"step": {"2", "0"},
		// The field of the action that is not chosen is not read.
		"action-2": {"backup"}, "on-2": {"local/b", "local/a"}, "job-2": {"local/x/y"}, "fails-2": {"continue"},
		"action-0": {"job"}, "on-0": {"local/b"}, "job-0": {"local/offsite/copy", ""}, "fails-0": {"stop"},
	})
	want := routineInput{Version: 3, Name: "nightly", Schedule: &webhooks.DailySchedule{At: "03:00", Day: "sun", Zone: "UTC"}, Steps: []stepInput{
		{Action: "backup", On: []string{"local/b", "local/a"}, OnFailure: "continue"},
		{Action: "job", On: []string{"local/offsite/copy"}, OnFailure: "stop"},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
	if got := readRoutineForm(url.Values{"day": {"off"}, "at": {"03:00"}}); got.Schedule != nil {
		t.Errorf("a schedule that is off: %+v", got.Schedule)
	}
	if got := readRoutineForm(url.Values{"day": {"daily"}, "at": {"03:00"}}); got.Schedule == nil || got.Schedule.Day != "" {
		t.Errorf("daily: %+v", got.Schedule)
	}
}

func TestRoutineFormProblemsAreAtTheirEntries(t *testing.T) {
	t.Parallel()
	entries := func(in routineInput, keys ...string) (out []string) {
		for _, p := range routineFormProblems(in, keys) {
			out = append(out, p.Entry)
		}
		return out
	}
	got := entries(routineInput{Schedule: &webhooks.DailySchedule{}, Steps: []stepInput{{Action: "stop"}, {Action: "job"}}}, "4", "7")
	if want := []string{"name", "at", "zone", "add-4", "job-7"}; !slices.Equal(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
	if got := entries(routineInput{Name: "x"}); !slices.Equal(got, []string{"add-step"}) {
		t.Errorf("no steps: %v", got)
	}
}

func TestRoutineSummary(t *testing.T) {
	t.Parallel()
	step := func(action string, n int) routines.Step {
		return routines.Step{Action: action, On: make([]routines.Target, n)}
	}
	for want, steps := range map[string][]routines.Step{
		"4 backups, 1 job":     {step(routines.Backup, 4), step(routines.Job, 1)},
		"Update 6 stacks":      {step(routines.Update, 4), step(routines.Update, 2)},
		"Stop 1 stack":         {step(routines.Stop, 1)},
		"2 jobs":               {step(routines.Job, 2)},
		"1 restart, 2 updates": {step(routines.Restart, 1), step(routines.Update, 2)},
	} {
		if got := routineSummary(steps); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
	for d, want := range map[time.Duration]string{0: "1 s", 40 * time.Second: "40 s", 2 * time.Minute: "2 min", 130 * time.Second: "2 min 10 s", 3720 * time.Second: "1 h 2 min"} {
		if got := tookWords(d); got != want {
			t.Errorf("%s: %q", d, got)
		}
	}
}

// An app that said not now is told in its own words, once; of any other reason
// the fixed words come first.
func TestRoutineTellsWhatAnAppSaid(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		item routines.Item
		want string
	}{
		{routines.Item{Reason: webhooks.ReasonNotNow, Words: "game: playing ranked"}, "game: playing ranked"},
		{routines.Item{Reason: webhooks.ReasonNotNow}, "not now"},
		{routines.Item{Reason: webhooks.ReasonMaintenance, Words: "More about it."}, "stopped for maintenance"},
	} {
		if got := itemReason(tc.item); got != tc.want {
			t.Errorf("%+v: %q, want %q", tc.item, got, tc.want)
		}
	}
}

// The opened row of a plan that was replaced says what that came to.
func TestRoutineSaysWhatAReplacedPlanCameTo(t *testing.T) {
	t.Parallel()
	replaced := routines.Item{State: routines.Refused, Reason: "review_replaced"}
	why := itemReason(replaced)
	if more := itemMore(replaced, why); why != "plan replaced" || !strings.Contains(more, "nothing was sent") {
		t.Fatalf("%q, %q", why, more)
	}
	told := routines.Item{Reason: webhooks.ReasonNotNow, Words: "game: playing ranked"}
	if more := itemMore(told, itemReason(told)); more != "" {
		t.Fatalf("said twice: %q", more)
	}
}

// A plan that a person looked at is no run; a scheduled one that could not be
// planned is a time that passed.
func TestRanRuns(t *testing.T) {
	t.Parallel()
	got := ranRuns([]routines.Run{
		{ID: "planned", State: routines.Planned},
		{ID: "looked", State: routines.Blocked, Cause: routines.ByPerson},
		{ID: "missed", State: routines.Blocked, Cause: routines.BySchedule},
		{ID: "done", State: routines.Done},
	})
	if len(got) != 2 || got[0].ID != "done" || got[1].ID != "missed" {
		t.Fatalf("%+v", got)
	}
}

// A token for other stacks sees nothing of a routine, on the list or its page.
func TestRoutineOutOfSightIsNotThere(t *testing.T) {
	t.Parallel()
	h := newHandler(t, Deps{})
	st, err := h.Stacks.Create("secret-stack", "// synthetic\n")
	if err != nil {
		t.Fatal(err)
	}
	saved, err := h.Routines.Save(routines.Routine{Name: "secret-routine", Steps: []routines.Step{{Action: routines.Restart,
		On: []routines.Target{{Stack: st.ID, Name: st.Name, Identity: webhooks.StackID(st.ID, st.CreatedAt)}}}}})
	if err != nil {
		t.Fatal(err)
	}
	pages := chi.NewRouter()
	pages.Get("/routines", h.routines.list)
	pages.Get("/routines/{id}", h.routines.show)
	pages.Get("/web/routines/{id}", h.routines.panelPart)
	pages.Get("/web/routines/{id}/runs/{run}/items/{n}", h.routines.planPart)
	pages.Post("/web/routines/{id}/plan", h.routines.plan)
	ask := func(ctx context.Context, method, path string) (int, string) {
		w := httptest.NewRecorder()
		pages.ServeHTTP(w, httptest.NewRequest(method, path, nil).WithContext(ctx))
		return w.Code, w.Body.String()
	}
	other := boundContext(t)
	if code, out := ask(other, http.MethodGet, "/routines"); code != http.StatusOK || strings.Contains(out, "secret-") {
		t.Errorf("the list: %d %s", code, out)
	}
	for _, path := range []string{"/routines/" + saved.ID, "/web/routines/" + saved.ID} {
		if code, out := ask(other, http.MethodGet, path); code != http.StatusNotFound || strings.Contains(out, "secret-") {
			t.Errorf("%s: %d %s", path, code, out)
		}
	}
}

// The words of a planned update are its tags, its digests where the tag stays,
// or how many images change.
func TestRoutineImageWords(t *testing.T) {
	t.Parallel()
	a, b := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
	field := func(name, before, after string) *agentapi.PlannedField {
		return &agentapi.PlannedField{Name: name, Before: before, After: after}
	}
	change := func(fields ...*agentapi.PlannedField) *agentapi.PlannedChange {
		return &agentapi.PlannedChange{Verb: "recreate", Fields: fields}
	}
	tagged := change(field("image", "host:5000/app:1.118.0", "host:5000/app:1.119.1"), field("image_id", a, b))
	pulled := change(field("image_id", a, b))
	for name, tc := range map[string]struct {
		changes []*agentapi.PlannedChange
		want    string
	}{
		"another tag":      {[]*agentapi.PlannedChange{tagged}, "1.118.0 → 1.119.1"},
		"two of one image": {[]*agentapi.PlannedChange{tagged, tagged}, "1.118.0 → 1.119.1"},
		"the same tag":     {[]*agentapi.PlannedChange{pulled}, "aaaaaaaaaaaa → bbbbbbbbbbbb"},
		"two images":       {[]*agentapi.PlannedChange{tagged, pulled}, "2 images"},
		"a new container":  {[]*agentapi.PlannedChange{change(field("image", "", "app:1"))}, ""},
		"no image changes": {[]*agentapi.PlannedChange{change(field("memLimit", "1", "2"))}, ""},
	} {
		plan, err := protojson.Marshal(&agentapi.DeployPlan{Changes: tc.changes})
		if err != nil {
			t.Fatal(err)
		}
		if got := imageWords(&hostdeploy.Record{Plan: plan}); got != tc.want {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// Every fixed word that the routines give as a reason has words of its own.
func TestEveryReasonOfARoutineHasWords(t *testing.T) {
	t.Parallel()
	var source []byte
	for _, path := range []string{"../server/routines.go", "../routines/engine.go"} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		source = append(source, data...)
	}
	found := regexp.MustCompile(`(?:refusedItem\([^)"]*?|as\([^)"]*?|\.end\([^)"]*?|it\.Reason = [^"\n]*|return "", |return |const \w+ = )"([a-z]+(?:_[a-z]+)+|unresolved|stopping)"`).FindAllSubmatch(source, -1)
	if len(found) < 10 {
		t.Fatalf("only %d reasons found", len(found))
	}
	reasons := []string{webhooks.ReasonApprovalWaiting, webhooks.ReasonUnconfirmed, webhooks.ReasonNothingRunning, webhooks.ReasonTriggerChanged,
		webhooks.ReasonScheduleBusy, webhooks.ReasonScheduleMissed, deploys.StackStopped, deploys.StackNoContainers, deploys.StackNotRead}
	for _, m := range found {
		reasons = append(reasons, string(m[1]))
	}
	for _, reason := range reasons {
		if why := routineReasons[reason]; why == "" || len(why) > 32 {
			t.Errorf("%s: %q", reason, why)
		}
	}
}

// A routine of the settings file says so in place of Edit and Delete.
func TestRoutineOfTheSettingsFile(t *testing.T) {
	t.Parallel()
	out := renderPart(t, "ui/routine-panel", routinePanel{ID: "r", Owns: true, FromFile: true})
	if !strings.Contains(out, "data-by-file") || strings.Contains(out, `id="routine-edit"`) || strings.Contains(out, `id="routine-delete"`) {
		t.Error(out)
	}
}

// boundContext is that of a request of a token that is for one other stack.
func boundContext(t *testing.T) (ctx context.Context) {
	t.Helper()
	a, err := auth.New(auth.Config{User: "admin", Password: "synthetic-password", APIToken: "synthetic-token"})
	if err != nil {
		t.Fatal(err)
	}
	routes := chi.NewRouter()
	routes.Get("/api/stacks", func(http.ResponseWriter, *http.Request) {})
	a.SetRoutes(routes)
	// The token store takes no directory that is reached through a link, nor one
	// under a folder that others can write to, as /tmp.
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	if home, err = filepath.EvalSymlinks(home); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(home, ".brine-web-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := a.EnablePeople(dir); err != nil {
		t.Fatal(err)
	}
	if err := a.EnableLimitedTokens(dir); err != nil {
		t.Fatal(err)
	}
	var csrf, token string
	serve := func(method string, headers http.Header, do func(*http.Request)) {
		r := httptest.NewRequest(method, "/api/stacks", nil)
		r.Header = headers
		a.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { do(r) })).ServeHTTP(httptest.NewRecorder(), r)
	}
	session, err := a.StartSession("admin", auth.RoleOwner)
	if err != nil {
		t.Fatal(err)
	}
	cookie := http.Header{"Cookie": {auth.SessionCookie + "=" + session}}
	serve(http.MethodGet, cookie, func(r *http.Request) { csrf = a.CSRFFor(r) })
	cookie.Set("X-CSRF-Token", csrf)
	serve(http.MethodPost, cookie, func(r *http.Request) {
		limit := auth.Limit{Right: auth.RightRead, Stacks: []auth.BoundStack{{ID: "other", Name: "other", Made: time.Unix(1, 0)}}}
		token, err = a.CreateLimitedToken(r, "synthetic-password", "test", limit, time.Hour)
	})
	if err != nil || token == "" {
		t.Fatalf("no token: %v", err)
	}
	serve(http.MethodGet, http.Header{"Authorization": {"Bearer " + token}}, func(r *http.Request) { ctx = r.Context() })
	if ctx == nil {
		t.Fatal("the token was refused")
	}
	return ctx
}
