//go:build linux || darwin

package server

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/brinetest"
	"github.com/umayr/brine/internal/routines"
)

// Who may see, save, delete, plan, run and stop a routine from its pages.
func TestRoutinePagesAreChecked(t *testing.T) {
	t.Parallel()
	f := withStack(t)
	fake := &brinetest.Routines{Pace: time.Hour}
	f.s.web.Routines = fake
	owner := f.owner
	deployer := f.session(t, "sso:deployer", auth.RoleDeployer)
	viewer := f.session(t, "sso:viewer", auth.RoleViewer)
	send := func(r *http.Request) (int, string) {
		w := f.send(r)
		return w.Code, w.Body.String()
	}
	saved := func() []routines.View {
		all, err := fake.List()
		if err != nil {
			t.Fatal(err)
		}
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
	byToken := fixtureRequest(http.MethodPost, "/web/routines", scheduled.Encode())
	byToken.Header.Set("Authorization", "Bearer "+f.token(t, "ci", auth.RoleOwner))
	byToken.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if _, out := send(byToken); len(saved()) != 0 || !strings.Contains(out, "browser session") {
		t.Errorf("a token set a schedule: %s", out)
	}

	if code, out := send(f.post(owner, "/web/routines", scheduled)); code != http.StatusOK || len(saved()) != 1 {
		t.Fatalf("save: %d %s", code, out)
	}
	v := saved()[0]
	at := "/routines/" + v.ID
	if on := v.Steps[0].On[0]; on.Stack == "" || on.Name != "web" || on.Identity == "" {
		t.Fatalf("the stack was not resolved: %+v", on)
	}
	remove := fixtureRequest(http.MethodPost, "/web"+at+"/delete", "version=1")
	remove.Header.Set("Authorization", "Bearer "+f.token(t, "cd", auth.RoleOwner))
	remove.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if code, _ := send(remove); code != http.StatusForbidden || len(saved()) != 1 {
		t.Errorf("a token removed a schedule: %d", code)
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
	for _, path := range []string{"/routines/new", at + "/edit"} {
		for name, p := range map[string]principal{"viewer": viewer, "deployer": deployer} {
			if code, _ := send(f.as(p, false, http.MethodGet, path)); code != http.StatusForbidden {
				t.Errorf("%s %s: %d", name, path, code)
			}
		}
	}

	buttons := []string{"plan", "start", "continue", "stop", "delete"}
	for _, button := range buttons {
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
	theirs, err := fake.Plan(context.Background(), v.ID, routines.Person{By: "psn_other", Name: "other"})
	if err != nil {
		t.Fatal(err)
	}
	if code, _ := send(f.post(owner, "/web"+at+"/start", url.Values{"run": {theirs.ID}})); code != http.StatusConflict {
		t.Errorf("another person's plan: %d", code)
	}
	if _, out := send(f.as(owner, false, http.MethodGet, at)); strings.Contains(out, `id="routine-run"`) || !strings.Contains(out, `id="routine-plan"`) {
		t.Error("another person is offered Run")
	}
	if code, out := send(f.post(deployer, "/web"+at+"/plan", nil)); code != http.StatusSeeOther {
		t.Fatalf("plan: %d %s", code, out)
	}
	run := url.Values{"run": {saved()[0].Runs[0].ID}}
	if _, out := send(f.as(deployer, false, http.MethodGet, at)); !strings.Contains(out, `id="routine-run"`) {
		t.Error("who planned is not offered Run")
	}
	if code, out := send(f.post(deployer, "/web"+at+"/start", run)); code != http.StatusSeeOther {
		t.Fatalf("start: %d %s", code, out)
	}
	_, out := send(f.as(deployer, false, http.MethodGet, at))
	if !strings.Contains(out, `id="routine-stop"`) || !strings.Contains(out, `hx-get="/web`+at+`"`) || strings.Contains(out, `id="routine-plan"`) {
		t.Error("a running routine is not followed and stoppable")
	}
	if code, out := send(f.post(deployer, "/web"+at+"/stop", run)); code != http.StatusSeeOther {
		t.Fatalf("stop: %d %s", code, out)
	}
	if got, err := fake.Get(context.Background(), v.ID); err != nil || got.Runs[0].State != routines.Stopped {
		t.Fatalf("%v %+v", err, got.Runs)
	}
}
