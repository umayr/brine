package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/groups"
	"github.com/umayr/brine/internal/webhooks"
)

func jsonAs(f *classFixture, p principal, csrf bool, method, path, body string) *http.Request {
	r := f.as(p, csrf, method, path)
	r.Body, r.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
	r.Header.Set("Content-Type", "application/json")
	return r
}

// Who may see and change groups, and what a list of stacks does with them.
func TestGroupRequestsAreChecked(t *testing.T) {
	f := withStack(t)
	for _, name := range []string{"db", "alone"} {
		if _, err := f.s.store.Create(name, "// "+sourceSentinel+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	owner := f.owner
	deployer := f.session(t, "sso:deployer", auth.RoleDeployer)
	viewer := f.session(t, "sso:viewer", auth.RoleViewer)
	token := f.token(t, "ci", auth.RoleOwner)
	good := `{"name":"media","note":"","stacks":["db","web"]}`
	tokened := withToken(token, http.MethodPost, "/api/groups")
	tokened.Body, tokened.ContentLength = io.NopCloser(strings.NewReader(good)), int64(len(good))
	tokened.Header.Set("Content-Type", "application/json")
	for name, r := range map[string]*http.Request{
		"signed out":                fixtureRequest(http.MethodPost, "/api/groups", good),
		"viewer":                    jsonAs(f, viewer, true, http.MethodPost, "/api/groups", good),
		"deployer":                  jsonAs(f, deployer, true, http.MethodPost, "/api/groups", good),
		"no CSRF":                   jsonAs(f, owner, false, http.MethodPost, "/api/groups", good),
		"a token":                   tokened,
		"a stack that is not there": jsonAs(f, owner, true, http.MethodPost, "/api/groups", `{"name":"x","stacks":["gone"]}`),
	} {
		if w := f.send(r); w.Code < 300 {
			t.Errorf("%s saved a group: %d", name, w.Code)
		}
	}
	w := f.send(jsonAs(f, owner, true, http.MethodPost, "/api/groups", good))
	var saved apiGroupAnswer
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &saved) != nil {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	id := saved.ID

	for _, path := range []string{"/api/groups", "/web/stacks", "/stacks"} {
		if w := f.send(f.as(viewer, false, http.MethodGet, path)); w.Code != http.StatusOK || strings.Contains(w.Body.String(), sourceSentinel) {
			t.Errorf("viewer %s: %d", path, w.Code)
		}
		if w := f.send(fixtureRequest(http.MethodGet, path, "")); w.Code < 300 {
			t.Errorf("signed out %s: %d", path, w.Code)
		}
	}
	for _, path := range []string{"", "/" + id, "/" + id + "/stacks", "/" + id + "/move", "/" + id + "/rule", "/" + id + "/delete"} {
		path = "/settings/groups" + path
		for name, r := range map[string]*http.Request{
			"viewer":   f.post(viewer, path, url.Values{"name": {"y"}, "version": {"1"}}),
			"deployer": f.post(deployer, path, url.Values{"name": {"y"}, "version": {"1"}}),
			"no CSRF":  f.as(owner, false, http.MethodPost, path),
		} {
			if w := f.send(r); w.Code < 400 {
				t.Errorf("%s %s: %d", name, path, w.Code)
			}
		}
	}
	for _, p := range []principal{viewer, deployer} {
		if w := f.send(f.as(p, false, http.MethodGet, "/settings/groups")); w.Code != http.StatusForbidden {
			t.Errorf("settings page: %d", w.Code)
		}
	}

	// Moved, then shown by the page, the list and a new run.
	if w := f.send(f.post(owner, "/settings/groups/"+id+"/move", url.Values{"stack": {"web"}, "to": {"up"}, "version": {"1"}})); w.Code != http.StatusOK {
		t.Fatalf("move: %d %s", w.Code, w.Body)
	}
	if names, err := f.s.web.Groups().Stacks(id); err != nil || strings.Join(names, " ") != "web db" {
		t.Fatal(names, err)
	}
	get := func(path string) string {
		w := f.send(f.as(owner, false, http.MethodGet, path))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		return w.Body.String()
	}
	if page := get("/settings/groups"); !strings.Contains(page, "Move db up") || !strings.Contains(page, "Remove the group media?") {
		t.Error("the groups page")
	}
	if page := get("/runs?group=" + id + "&action=stop"); strings.Index(page, `value="web" checked`) < 0 || strings.Index(page, `value="web" checked`) > strings.Index(page, `value="db" checked`) || !strings.Contains(page, `value="Stop media"`) {
		t.Error("the new run is not the group's")
	}
	only := get("/web/stacks?group=" + id)
	if !strings.Contains(only, `data-stack="db"`) || strings.Contains(only, `data-stack="alone"`) {
		t.Error("the list is not filtered")
	}
	gathered := get("/web/stacks?gather=1")
	media, none := strings.Index(gathered, ">media</th>"), strings.Index(gathered, ">No group</th>")
	if media < 0 || none < media || strings.Index(gathered, `data-stack="alone"`) < none {
		t.Error("the list is not gathered with those of no group last")
	}
	if gone := get("/stacks?group=grp_gone"); !strings.Contains(gone, "That group no longer exists") {
		t.Error("a group that is gone is not said")
	}
}

type apiGroupAnswer struct {
	ID string `json:"id"`
}

// A group's rule is each stack's unless it has its own, and none of two.
func TestGroupRulesReachEachStack(t *testing.T) {
	s, _, _, tr := hostAutomationRig(t)
	ctx := context.Background()
	g := s.web.Groups()
	member := []groups.Member{{Stack: "example", StackID: tr.StackID}}
	rule := func(from string) *groups.Rule {
		return &groups.Rule{Steps: []string{"same"}, Days: webhooks.UpdateDays, From: from, Until: "23:00", Zone: "UTC"}
	}
	save := func(in groups.Group) groups.Group {
		t.Helper()
		out, err := g.Save(in)
		if err != nil {
			t.Fatal(err)
		}
		s.web.SyncGroupRules(ctx)
		return out
	}
	has := func(group, from string) {
		t.Helper()
		got, err := s.webhooks.UpdateRule(ctx, tr.StackID)
		switch {
		case err != nil:
			t.Fatal(err)
		case group == "" && got != nil:
			t.Fatalf("a rule from %s", got.Group)
		case group != "" && (got == nil || got.Group != group || got.Schedule.At != from):
			t.Fatalf("rule %+v, want one from %s at %s", got, group, from)
		}
	}
	a := save(groups.Group{Name: "a", Stacks: member, Rule: rule("01:00")})
	has(a.ID, "01:00")
	a.Rule = rule("02:00")
	a = save(a)
	has(a.ID, "02:00")
	b := save(groups.Group{Name: "b", Stacks: member, Rule: rule("03:00")})
	has("", "")
	if err := g.Choose(tr.StackID, b.ID); err != nil {
		t.Fatal(err)
	}
	s.web.SyncGroupRules(ctx)
	has(b.ID, "03:00")

	// The stack's own rule stays.
	own, err := s.webhooks.UpdateRule(ctx, tr.StackID)
	if err != nil {
		t.Fatal(err)
	}
	own.Group, own.Schedule = "", &webhooks.DailySchedule{At: "04:00", Zone: "UTC"}
	if _, _, err := s.webhooks.SaveTrigger(ctx, *own); err != nil {
		t.Fatal(err)
	}
	s.web.SyncGroupRules(ctx)
	got, err := s.webhooks.UpdateRule(ctx, tr.StackID)
	if err != nil || got.Group != "" || got.Schedule.At != "04:00" {
		t.Fatalf("%+v %v", got, err)
	}
	if err := s.webhooks.DeleteTrigger(ctx, got.ID, got.Version); err != nil {
		t.Fatal(err)
	}
	s.web.SyncGroupRules(ctx)
	has(b.ID, "03:00")
	if err := g.Delete(b.ID, b.Version); err != nil {
		t.Fatal(err)
	}
	s.web.SyncGroupRules(ctx)
	has(a.ID, "02:00")
}
