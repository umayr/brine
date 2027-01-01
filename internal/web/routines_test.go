package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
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
	want := routineInput{Version: 3, Name: "nightly", Schedule: &webhooks.DailySchedule{At: "03:00", Day: "sun", Zone: "UTC"}, Steps: []routineInputStep{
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
	got := entries(routineInput{Schedule: &webhooks.DailySchedule{}, Steps: []routineInputStep{{Action: "stop"}, {Action: "job"}}}, "4", "7")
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

// A stack that the person may not see is not named, nor what is said of it.
func TestRoutineDoesNotNameAStackOutOfSight(t *testing.T) {
	t.Parallel()
	h := newHandler(t, Deps{})
	st, err := h.Stacks.Create("secret-stack", "// synthetic\n")
	if err != nil {
		t.Fatal(err)
	}
	v := routines.View{
		Routine: routines.Routine{ID: "r", Steps: []routines.Step{{Action: routines.Job, On: []routines.Target{{Stack: st.ID, Name: st.Name, Job: "secret-job"}}}}},
		Runs: []routines.Run{{ID: "x", State: routines.Done, Items: []routines.Item{
			{Action: routines.Job, Stack: st.Name, ID: st.ID, Job: "secret-job", State: routines.Failed, Words: "secret-stack failed", Changes: []string{"secret-stack"}},
		}}, {ID: "y", State: routines.Done}},
	}
	// A token that is held to another stack.
	ctx := boundContext(t)
	rail := h.routines.rail(ctx, v, &v.Runs[0])
	grid := h.routines.grid(ctx, v, "x")
	if row := rail[0]; row.Stack != "a stack you cannot see" || row.Href != "" || row.Why != "" || row.Changes != nil || row.What != "job" {
		t.Errorf("%+v", row)
	}
	if row := grid.Rows[0]; row.Stack != "a stack you cannot see" || row.What != "job" {
		t.Errorf("%+v", row)
	}
	if row := h.routines.rail(context.Background(), v, &v.Runs[0])[0]; row.Stack != "secret-stack" || row.What != "job secret-job" || row.Href == "" {
		t.Errorf("who may see it: %+v", row)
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
	// The token store takes no directory that is reached through a link.
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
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
