//go:build linux || darwin

package server

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/routines"
	"github.com/umayr/brine/internal/testutil"
)

// Who may see, save, delete, plan, run and stop a routine from its pages.
func TestRoutinePagesAreChecked(t *testing.T) {
	t.Parallel()
	f := withStack(t)
	owner := f.owner
	deployer := f.session(t, "sso:deployer", auth.RoleDeployer)
	viewer := f.session(t, "sso:viewer", auth.RoleViewer)
	send := func(r *http.Request) (int, string) {
		w := f.send(r)
		return w.Code, w.Body.String()
	}
	saved := func() []routines.View {
		all, err := f.s.routines.List()
		testutil.OK(t, err)
		return all
	}
	form := url.Values{"name": {"nightly"}, "day": {"off"}, "step": {"0"}, "action-0": {"restart"}, "on-0": {"local/web"}, "fails-0": {"stop"}}

	for name, r := range map[string]*http.Request{
		"signed out": fixtureRequest(http.MethodPost, "/web/routines", form.Encode()),
		"viewer":     f.post(viewer, "/web/routines", form),
		"deployer":   f.post(deployer, "/web/routines", form),
		"no CSRF":    f.as(owner, false, http.MethodPost, "/web/routines"),
	} {
		if code, _ := send(r); code < 300 || len(saved()) != 0 {
			t.Errorf("%s saved a routine: %d", name, code)
		}
	}
	// A schedule is not given by a token.
	scheduled := url.Values{"day": {"daily"}, "at": {"04:00"}, "zone": {"UTC"}}
	for k, v := range form {
		if k != "day" {
			scheduled[k] = v
		}
	}
	byToken := f.post(owner, "/web/routines", scheduled)
	byToken.Header.Del("Cookie")
	byToken.Header.Set("Authorization", "Bearer "+f.token(t, "ci", auth.RoleOwner))
	if _, out := send(byToken); len(saved()) != 0 || !strings.Contains(out, "browser session") {
		t.Errorf("a token set a schedule: %s", out)
	}

	if code, out := send(f.post(owner, "/web/routines", form)); code != http.StatusOK || len(saved()) != 1 {
		t.Fatalf("save: %d %s", code, out)
	}
	v := saved()[0]
	at, part := "/routines/"+v.ID, "/web/routines/"+v.ID+"/runs/run_x/items/0"
	if on := v.Steps[0].On[0]; on.Stack == "" || on.Name != "web" || on.Identity == "" {
		t.Fatalf("the stack was not resolved: %+v", on)
	}

	for _, path := range []string{"/routines", at, "/web" + at} {
		if code, out := send(f.as(viewer, false, http.MethodGet, path)); code != http.StatusOK || strings.Contains(out, sourceSentinel) || strings.Contains(out, valueSentinel) {
			t.Errorf("viewer %s: %d", path, code)
		} else if strings.Contains(out, `id="routine-plan"`) || strings.Contains(out, `id="routine-new"`) || strings.Contains(out, `id="routine-delete"`) {
			t.Errorf("viewer %s is offered what they may not do", path)
		}
		if code, _ := send(fixtureRequest(http.MethodGet, path, "")); code < 300 {
			t.Errorf("signed out %s: %d", path, code)
		}
	}
	// Forms are an owner's, and a plan is read by who may deploy.
	for path, refused := range map[string][]principal{"/routines/new": {viewer, deployer}, at + "/edit": {viewer, deployer}, part: {viewer}} {
		for _, p := range refused {
			if code, _ := send(f.as(p, false, http.MethodGet, path)); code != http.StatusForbidden {
				t.Errorf("%s: %d", path, code)
			}
		}
		if code, _ := send(fixtureRequest(http.MethodGet, path, "")); code < 300 {
			t.Errorf("signed out %s: %d", path, code)
		}
	}

	for _, button := range []string{"plan", "start", "continue", "stop", "delete"} {
		path := "/web" + at + "/" + button
		for name, r := range map[string]*http.Request{"viewer": f.post(viewer, path, nil), "no CSRF": f.as(owner, false, http.MethodPost, path), "signed out": fixtureRequest(http.MethodPost, path, "")} {
			if code, _ := send(r); code < 400 {
				t.Errorf("%s %s: %d", name, button, code)
			}
		}
	}
	if code, _ := send(f.post(deployer, "/web"+at+"/delete", url.Values{"version": {"1"}})); code != http.StatusForbidden {
		t.Errorf("a deployer removed a routine: %d", code)
	}
	if now := saved(); len(now) != 1 || len(now[0].Runs) != 0 {
		t.Fatalf("a refused request changed something: %+v", now)
	}

	// A plan is run only by who made it, and only they are offered Run.
	data, err := json.Marshal([]map[string]any{{"routine": v.Routine, "runs": []routines.Run{{ID: "run_x", Version: v.Version, State: routines.Planned,
		Person: routines.Person{By: "psn_other"}, Items: []routines.Item{{Action: routines.Restart, Stack: "web", ID: v.Steps[0].On[0].Stack, State: routines.Planned}}}}}})
	testutil.OK(t, err)
	path := filepath.Join(t.TempDir(), "routines.json")
	testutil.OK(t, os.WriteFile(path, data, 0o600))
	kept := routines.Open(path, nil)
	f.s.web.Routines = kept
	if code, out := send(f.post(owner, "/web"+at+"/start", url.Values{"run": {"run_x"}})); code != http.StatusConflict {
		t.Errorf("another person's plan: %d %s", code, out)
	}
	if code, out := send(f.as(owner, false, http.MethodGet, at)); code != http.StatusOK || strings.Contains(out, `id="routine-run"`) || !strings.Contains(out, `id="routine-plan"`) {
		t.Errorf("another person is offered Run: %d", code)
	}
	if code, _ := send(f.as(deployer, false, http.MethodGet, part)); code != http.StatusOK {
		t.Errorf("a deployer reads no plan: %d", code)
	}
	if now, err := kept.List(); err != nil || now[0].Runs[0].State != routines.Planned {
		t.Errorf("%v %+v", err, now)
	}
}

// A token for chosen stacks and a person held to them are shown no page of a
// routine, even one of their own stacks.
func TestRoutinePagesAreClosedToChosenStacks(t *testing.T) {
	t.Parallel()
	f := newHeldFixture(t)
	dora := f.held(t, "dora", stackLine(f.mine, auth.LevelDeploy))
	r, err := f.s.routines.Save(routines.Routine{Name: "secret-routine", Steps: []routines.Step{{Action: routines.Restart,
		On: []routines.Target{{Stack: f.mine.ID, Name: f.mine.Name, Identity: member(f.mine).Identity, TargetID: "local"}}}}})
	testutil.OK(t, err)
	at := "/routines/" + r.ID
	for _, path := range []string{"/routines", "/routines/new", at, at + "/edit", "/web" + at, "/web" + at + "/runs/run_x/items/0"} {
		if w := f.get(path, &dora); w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "secret-routine") {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
}
