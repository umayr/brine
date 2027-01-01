package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

func TestUpdateRulePageAndAPI(t *testing.T) {
	t.Parallel()
	r, _ := ruleRig(t)
	svc, err := webhooks.Open(webhooks.Config{Directory: t.TempDir() + "/hooks", EncryptionKey: bytes.Repeat([]byte("k"), 32)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	page := func() string { return r.do("GET", "/stacks/synthetic/web", r.session, nil).Body.String() }
	api := func(method, path string, headers map[string]string, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		r.router.ServeHTTP(w, req)
		return w
	}
	at, off := r.onHost("/web/stacks/synthetic/web/update-rule"), "<span data-update-rule>By hand</span>"
	form := url.Values{"steps": {"same", "minor"}, "days": {"mon", "sat"}, "from": {"23:00"}, "until": {"02:00"}, "zone": {"Europe/London"}}
	asJSON := `{"steps":["patch"],"days":["sun"],"from":"01:00","until":"02:00","zone":"UTC"}`

	if w := r.post(at, form); !strings.Contains(w.Body.String(), "Nothing was changed") && !strings.Contains(w.Body.String(), "needs sign-in") {
		t.Fatalf("without storage: %s", w.Body.String())
	}
	d := &backupFixtureDispatcher{}
	r.handler.Webhooks, r.handler.Triggers = svc, d
	if body := page(); !strings.Contains(body, off) || !strings.Contains(body, `hx-post="`+at+`"`) || strings.Contains(body, "Turn off") {
		t.Fatalf("unset: %s", body)
	}

	// Only an owner's browser session changes it; a token may read it.
	noCSRF := map[string]string{"Cookie": r.session["Cookie"]}
	for who, headers := range map[string]map[string]string{"signed out": nil, "token": hostsBearer(), "no CSRF": noCSRF} {
		for _, path := range []string{at, at + "/off"} {
			if w := r.do("POST", path, headers, form); w.Code < 300 {
				t.Errorf("%s %s: %d", who, path, w.Code)
			}
		}
		for _, method := range []string{"PUT", "DELETE"} {
			if w := api(method, "/api/stacks/synthetic/web/update-rule", headers, asJSON); w.Code < 300 {
				t.Errorf("%s %s: %d", who, method, w.Code)
			}
		}
	}
	if w := api("GET", "/api/stacks/synthetic/web/update-rule", nil, ""); w.Code < 300 {
		t.Errorf("signed out read: %d", w.Code)
	}
	for _, w := range []*httptest.ResponseRecorder{r.post("/web/stacks/synthetic/other/update-rule", form), api("PUT", "/api/stacks/synthetic/other/update-rule", r.session, asJSON), api("GET", "/api/stacks/synthetic/other/update-rule", hostsBearer(), "")} {
		if w.Code != http.StatusNotFound {
			t.Errorf("another stack: %d", w.Code)
		}
	}
	d.refuse = true
	if w := r.post(at, form); !strings.Contains(w.Body.String(), "cannot be updated on its target now. Nothing was changed.") {
		t.Errorf("refused target: %s", w.Body.String())
	}
	d.refuse = false
	major := url.Values{"steps": {"major"}, "days": {"mon"}, "from": {"01:00"}, "until": {"02:00"}, "zone": {"UTC"}}
	if w := r.post(at, major); !strings.Contains(w.Body.String(), "Choose at least one step") || strings.Contains(w.Body.String(), "data-saved") {
		t.Errorf("major: %s", w.Body.String())
	}
	if rows, _ := svc.Triggers(context.Background()); len(rows) != 0 {
		t.Fatal("a refused request saved", rows)
	}

	const words = "same tag, minor; Mon, Sat 23:00 to 02:00 (Europe/London)"
	if w := r.post(at, form); w.Code != 200 || !strings.Contains(w.Body.String(), words) || !strings.Contains(w.Body.String(), "Turn off") {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	if body := page(); !strings.Contains(body, words) {
		t.Fatalf("page: %s", body)
	}
	if w := api("PUT", r.onHost("/api/stacks/synthetic/web/update-rule"), r.session, asJSON); w.Code != 200 {
		t.Fatalf("API save: %d %s", w.Code, w.Body.String())
	}
	var got struct {
		Rule     *updateRuleForm
		Refusals []ruleRefusal
	}
	w := api("GET", r.onHost("/api/stacks/synthetic/web/update-rule"), hostsBearer(), "")
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Rule == nil || got.Rule.Text() != "patch; Sun 01:00 to 02:00 (UTC)" || got.Refusals == nil {
		t.Fatalf("API: %v %s", err, w.Body.String())
	}
	if rows, _ := svc.Triggers(context.Background()); len(rows) != 1 || triggerName(rows[0]) != ruleActor {
		t.Fatal("one rule for a stack:", rows)
	}

	if w := r.post(at+"/off", nil); w.Code != 200 || !strings.Contains(w.Body.String(), off) {
		t.Fatalf("off: %d %s", w.Code, w.Body.String())
	}
	if rows, _ := svc.Triggers(context.Background()); len(rows) != 0 {
		t.Fatal("still there:", rows)
	}
}

func triggerName(t webhooks.Trigger) string { return ScheduleActor + t.Name }

// A stack that no rule may update says so instead of offering one, and one that
// became such a stack keeps showing its rule with the reason.
func TestUpdateRuleSaysWhyItCannotRun(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	svc, err := webhooks.Open(webhooks.Config{Directory: t.TempDir() + "/hooks", EncryptionKey: bytes.Repeat([]byte("k"), 32)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	r.handler.Webhooks, r.handler.Triggers = svc, &backupFixtureDispatcher{}
	r.checks(t, t.TempDir()+"/checks.json")
	ctx := context.Background()
	rule := updateRuleForm{Steps: []string{"same"}, Days: webhooks.UpdateDays, From: "01:00", Until: "02:00", Zone: "UTC"}

	for reason, set := range map[string]func(*store.Stack){
		"from_git":        func(st *store.Stack) { st.Git = &store.GitSource{} },
		"approval_needed": func(st *store.Stack) { st.Approval = &store.Approval{Required: true} },
	} {
		st := *mustStack(t, r)
		set(&st)
		if v := r.handler.updates.updateRuleView(ctx, &st); v.Rule != nil || v.Off != ruleReason(reason) {
			t.Errorf("%s: %+v", reason, v)
		}
		if code, why := r.handler.updates.saveUpdateRule(ctx, &st, rule); code != http.StatusConflict || why != ruleReason(reason) {
			t.Errorf("%s: saved %d %q", reason, code, why)
		}
	}

	if code, why := r.handler.updates.saveUpdateRule(ctx, mustStack(t, r), rule); code != http.StatusOK {
		t.Fatal(code, why)
	}
	st := *mustStack(t, r)
	st.Git = &store.GitSource{}
	if v := r.handler.updates.updateRuleView(ctx, &st); v.Rule == nil || v.Idle != ruleReason("from_git") {
		t.Errorf("rule of a stack now from Git: %+v", v)
	}
}

// The form says what each tag can take, and a rule that none can take says so.
func TestUpdateRuleSaysWhatTheTagsCanTake(t *testing.T) {
	t.Parallel()
	r, _ := ruleRig(t)
	svc, err := webhooks.Open(webhooks.Config{Directory: t.TempDir() + "/hooks", EncryptionKey: bytes.Repeat([]byte("k"), 32)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	r.handler.Webhooks, r.handler.Triggers = svc, &backupFixtureDispatcher{}
	st := mustStack(t, r)
	v := r.handler.updates.updateRuleView(t.Context(), st)
	if len(v.Tags) != 2 || v.Tags[0].Service != "db" || v.Tags[0].Tag != "17" || v.Tags[0].Text() != "same tag only; its next version is a major one" {
		t.Fatalf("%+v", v.Tags)
	}
	if body := r.do("GET", "/stacks/local/web", r.session, nil).Body.String(); !strings.Contains(body, "What its tags can take") || !strings.Contains(body, v.Tags[0].Text()) {
		t.Error("the form does not say what the tags can take")
	}
	idle := func(tags ...tagSteps) string {
		return r.handler.updates.ruleIdle(st, webhooks.Trigger{Steps: []string{webhooks.StepPatch}, TargetID: (&backupFixtureDispatcher{}).BackupTargetID(st)}, "", tags)
	}
	two := tagSteps{"db", "17.2", []string{"same", "minor"}}
	if why := idle(two); !strings.Contains(why, "No tag of this stack can take the chosen steps") {
		t.Errorf("patch of 17.2: %q", why)
	}
	if why := idle(two, tagSteps{"web", "1.2.3", []string{"same", "patch", "minor"}}); why != "" {
		t.Errorf("patch of 1.2.3: %q", why)
	}
	for want, s := range map[string]tagSteps{
		"same tag, minor; it has no patch step":                             two,
		"same tag, patch, minor":                                            {"a", "1.2.3", []string{"same", "patch", "minor"}},
		"same tag, patch, minor; below 1.0, a minor step may break the app": {"a", "0.2.3", []string{"same", "patch", "minor"}},
		"same tag only; its next version is a major one":                    {"a", "17", []string{"same"}},
		"same tag only; it is not a version":                                {"a", "latest", []string{"same"}},
	} {
		if s.Text() != want {
			t.Errorf("%s: %q, want %q", s.Tag, s.Text(), want)
		}
	}
}

// Without checks for newer images, and with a deploy old enough to be kept.
func TestTagStepsWithoutImageChecks(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	dir, old := t.TempDir(), time.Now().Add(-time.Hour)
	testutil.OK(t, os.Mkdir(filepath.Join(dir, "web"), 0o700))
	testutil.OK(t, os.Chtimes(filepath.Join(dir, "web"), old, old))
	r.handler.Deploys.Requests.Store = hostdeploy.NewStore(dir)
	if tags := r.handler.updates.tagSteps(&store.Stack{ID: "web", Name: "web"}); len(tags) != 0 {
		t.Errorf("%+v", tags)
	}
}

type ruleOnceDispatcher struct {
	backupOnceDispatcher
	change webhooks.UpdateChange
}

func (d *ruleOnceDispatcher) DueUpdates(context.Context, webhooks.Trigger) []webhooks.UpdateChange {
	return []webhooks.UpdateChange{d.change}
}

func TestUpdateRuleRefusalIsInHistory(t *testing.T) {
	t.Parallel()
	r, _ := ruleRig(t)
	svc, err := webhooks.Open(webhooks.Config{Directory: t.TempDir() + "/hooks", EncryptionKey: bytes.Repeat([]byte("k"), 32)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	d := &ruleOnceDispatcher{change: webhooks.UpdateChange{Step: webhooks.StepMinor, Service: "web", From: webImage, To: hosttest.LaterImage}}
	d.result, d.ran = webhooks.TriggerResult{Status: "rejected", Reason: "plan_has_more"}, cancel
	r.handler.Webhooks, r.handler.Triggers = svc, d
	all := url.Values{"steps": {"minor"}, "days": webhooks.UpdateDays, "from": {"00:00"}, "until": {"00:00"}, "zone": {"UTC"}}
	if w := r.post("/web/stacks/local/web/update-rule", all); !strings.Contains(w.Body.String(), "minor; every day") {
		t.Fatal(w.Body.String())
	}
	testutil.OK(t, svc.RunTriggers(ctx, d))
	const why = "The plan would change more than this service&#39;s image and container."
	if page := r.historyPage(); !strings.Contains(page, "update of web to 9.9") || !strings.Contains(page, why) {
		t.Errorf("History: %s", page)
	}
	if page := r.page("/stacks/local/web"); !strings.Contains(page, "Left to you: "+why) {
		t.Errorf("stack page: %s", page)
	}
	if body := r.do("GET", r.onHost("/api/stacks/local/web/update-rule"), hostsBearer(), nil).Body.String(); !strings.Contains(body, `"reason":"plan_has_more"`) {
		t.Errorf("API: %s", body)
	}
}

func TestEveryRuleStopHasWords(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{"approval_needed", "from_git", "undeployed_changes", "last_deploy_failed", "went_back", "check_cannot_tell",
		"registry_unavailable", "image_not_plain", "plan_has_more", webhooks.ReasonStackStopped, webhooks.ReasonMaintenance} {
		if ruleReasons[reason] == "" {
			t.Errorf("no words for %s", reason)
		}
	}
}
