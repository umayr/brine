package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/groups"
	"github.com/umayr/brine/internal/testutil"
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
	t.Parallel()
	f := withStack(t)
	for _, name := range []string{"db", "alone"} {
		testutil.Create(t, f.s.Stacks, name, "// "+sourceSentinel+"\n")
	}
	owner := f.owner
	deployer := f.session(t, "sso:deployer", auth.RoleDeployer)
	viewer := f.session(t, "sso:viewer", auth.RoleViewer)
	token := f.token(t, "ci", auth.RoleOwner)
	good := `{"name":"media","note":"","stacks":["local/db","local/web"]}`
	tokened := withToken(token, http.MethodPost, "/api/groups")
	tokened.Body, tokened.ContentLength = io.NopCloser(strings.NewReader(good)), int64(len(good))
	tokened.Header.Set("Content-Type", "application/json")
	for name, r := range map[string]*http.Request{
		"signed out":                fixtureRequest(http.MethodPost, "/api/groups", good),
		"viewer":                    jsonAs(f, viewer, true, http.MethodPost, "/api/groups", good),
		"deployer":                  jsonAs(f, deployer, true, http.MethodPost, "/api/groups", good),
		"no CSRF":                   jsonAs(f, owner, false, http.MethodPost, "/api/groups", good),
		"a token":                   tokened,
		"a stack that is not there": jsonAs(f, owner, true, http.MethodPost, "/api/groups", `{"name":"x","stacks":["local/gone"]}`),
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
	if w := f.send(f.post(owner, "/settings/groups/"+id+"/move", url.Values{"stack": {"local/web"}, "to": {"up"}, "version": {"1"}})); w.Code != http.StatusOK {
		t.Fatalf("move: %d %s", w.Code, w.Body)
	}
	if names, err := f.s.groups.Stacks(id); err != nil || strings.Join(names, " ") != "web db" {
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
	if page := get("/routines/new?group=" + id + "&action=stop"); !strings.Contains(page, `data-chip="local/web"`) || strings.Index(page, `data-chip="local/web"`) > strings.Index(page, `data-chip="local/db"`) || !strings.Contains(page, `value="Stop media"`) || !strings.Contains(page, `value="stop" selected`) {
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
	if gone := get("/stacks?group=grp_gone"); !strings.Contains(gone, "Group gone") {
		t.Error("a group that is gone is not said")
	}
}

type apiGroupAnswer struct {
	ID string `json:"id"`
}

// A group's rule is each stack's unless it has its own, and none of two.
func TestGroupRulesReachEachStack(t *testing.T) {
	t.Parallel()
	s, _, _, tr := hostAutomationRig(t)
	ctx := context.Background()
	g := s.groups
	member := []groups.Member{{Stack: "example", Identity: tr.StackID}}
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
	testutil.OK(t, g.Choose(tr.StackID, b.ID))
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
	testutil.OK(t, s.webhooks.DeleteTrigger(ctx, got.ID, got.Version))
	s.web.SyncGroupRules(ctx)
	has(b.ID, "03:00")
	testutil.OK(t, g.Delete(b.ID, b.Version))
	s.web.SyncGroupRules(ctx)
	has(a.ID, "02:00")
}

// A member of the settings file that is not found, or cannot be read, deletes
// no rule. Taking it out of the file does.
func TestAMissingMemberOfAFileGroupKeepsItsRules(t *testing.T) {
	t.Parallel()
	s, _, _, tr := hostAutomationRig(t)
	ctx := context.Background()
	rule := &groups.Rule{Steps: []string{"same"}, Days: webhooks.UpdateDays, From: "01:00", Until: "23:00", Zone: "UTC"}
	a, err := s.groups.Save(groups.Group{Name: "media", Stacks: []groups.Member{{Stack: "example", Identity: tr.StackID}}, Rule: rule})
	testutil.OK(t, err)
	_, at, err := groups.Stacks(s.Stacks, hostNames{s}).Stack("example")
	testutil.OK(t, err)
	has := func(file []string, want bool) {
		t.Helper()
		s.groups.Fix(map[string][]string{"media": file})
		s.web.SyncGroupRules(ctx)
		got, err := s.webhooks.UpdateRule(ctx, tr.StackID)
		testutil.OK(t, err)
		if (got != nil && got.Group == a.ID) != want {
			t.Errorf("%v: rule %+v", file, got)
		}
	}
	has([]string{at}, true)
	// As after its host was renamed.
	has([]string{"attic/example"}, true)
	meta := filepath.Join(s.Config.DataDir, "stacks", "example", "meta.json")
	data, err := os.ReadFile(meta)
	testutil.OK(t, err)
	testutil.Write(t, meta, "{")
	has([]string{at}, true)
	testutil.Write(t, meta, string(data))
	has(nil, false)

	for _, member := range []string{"example", "local/", "/example", "a b/example", "local/example/more"} {
		if err := groups.CheckFile("media", []string{member}); err == nil || !strings.Contains(err.Error(), strconv.Quote(member)) {
			t.Errorf("%q: %v", member, err)
		}
	}
}
