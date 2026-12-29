//go:build linux || darwin

package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/switches"
	"github.com/umayr/brine/internal/testutil"
)

// writingEngine is this machine's engine with a running container of two stacks
// that writes to storage.
type writingEngine struct{ quietEngine }

func (writingEngine) ListContainers(context.Context) ([]engine.ContainerInfo, error) {
	var out []engine.ContainerInfo
	for _, stack := range []string{"app", otherMarker} {
		out = append(out, engine.ContainerInfo{ID: "id-" + stack, Name: stack + "-web", Stack: stack, State: "running", Status: "Up 1 hour",
			Labels: map[string]string{"dill.stack": stack, "dill.service": "web"}, WritesStorage: true})
	}
	return out, nil
}

// writingRig has two stacks that write to storage and have no backup schedule.
func writingRig(t *testing.T) *proposeRig {
	t.Helper()
	rig := newLimitedRig(t)
	_, err := rig.stacks.CreateFiles("", otherMarker, "compose.pkl", map[string]string{"compose.pkl": proposeRecipe(`"x"`), "schema.pkl": proposeSchema})
	testutil.OK(t, err)
	rig.s = remake(t, rig.s, func(d *Deps) {
		cfg := *d.Config
		cfg.WebhooksEnabled, cfg.Metrics = false, false
		cfg.Given = map[string]bool{}
		d.Config = &cfg
		d.Agent = agent.NewLocalAgent(writingEngine{}, d.Agent.Dill())
	})
	return rig
}

func (rig *proposeRig) notNeeded(t *testing.T, stack string) bool {
	t.Helper()
	got, err := rig.stacks.Get(store.StackID(stack))
	testutil.OK(t, err)
	return got.BackupNotNeeded
}

func TestOnlyAnOwnersSessionSaysAStackNeedsNoBackup(t *testing.T) {
	t.Parallel()
	rig := writingRig(t)
	const path = "/web/stacks/local/app/backups/not-needed"
	form := func(r *http.Request) *http.Request {
		body := url.Values{"not_needed": {"true"}}.Encode()
		r.Body, r.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return r
	}
	bot := rig.agent("bot", auth.Proposal{Stacks: rig.bound("app")})
	for who, request := range map[string]*http.Request{
		"signed out":                fixtureRequest(http.MethodPost, path, ""),
		"no CSRF token":             rig.as(rig.owner, false, http.MethodPost, path),
		"a deployer":                rig.as(rig.session(t, "sso:deployer", auth.RoleDeployer), true, http.MethodPost, path),
		"a viewer":                  rig.as(rig.session(t, "sso:viewer", auth.RoleViewer), true, http.MethodPost, path),
		"an owner's API token":      withToken(rig.ownerToken, http.MethodPost, path),
		"a token for another stack": withToken(rig.limited("other-write", auth.RightDeploy, healthyStack), http.MethodPost, path),
		"a token for the stack":     withToken(rig.limited("app-write", auth.RightDeploy, "app"), http.MethodPost, path),
		"an agent":                  withToken(bot, http.MethodPost, path),
		"the metrics key":           withToken(rig.metricsKey, http.MethodPost, path),
	} {
		if w := rig.send(form(request)); w.Code != http.StatusForbidden && w.Code != http.StatusUnauthorized && w.Code != http.StatusFound {
			t.Errorf("%s: %d", who, w.Code)
		}
	}
	if rig.notNeeded(t, "app") {
		t.Fatal("a refused request saved")
	}
	if w := rig.send(form(rig.as(rig.owner, true, http.MethodPost, path))); w.Code != http.StatusOK || !rig.notNeeded(t, "app") {
		t.Error("the owner:", w.Code, w.Body)
	}
}

func TestNoBackupIsAnsweredAndTurnedOff(t *testing.T) {
	t.Parallel()
	rig := writingRig(t)
	bot := rig.agent("bot", auth.Proposal{Stacks: rig.bound("app")})
	rig.mcpOn("needs_attention")
	held := rig.limited("app-read", auth.RightRead, "app")
	ask := func(token, path string) findings.Answer {
		return decodeAttention(t, rig.do(token, http.MethodGet, path, nil))
	}
	missing := func(a findings.Answer) (out []string) {
		for _, f := range a.Findings {
			if f.Kind == findings.StackNoBackup {
				out = append(out, f.About.Stack)
			}
		}
		slices.Sort(out)
		return out
	}
	both, mine := []string{"local/app", "local/" + otherMarker}, []string{"local/app"}
	for who, c := range map[string]struct {
		got  findings.Answer
		want []string
	}{
		"owner":  {ask(rig.ownerToken, "/api/attention"), both},
		"viewer": {ask(rig.token(t, "viewer", auth.RoleViewer), "/api/attention"), both},
		"held":   {ask(held, "/api/attention"), mine},
		"agent":  {ask(bot, "/api/agent/attention"), mine},
	} {
		if !slices.Equal(missing(c.got), c.want) || c.got.Off == nil || len(c.got.Off) != 0 {
			t.Errorf("%s: %v off %v", who, missing(c.got), c.got.Off)
		}
	}
	// The page lists them as one.
	if body := rig.send(rig.as(rig.session(t, "sso:viewer", auth.RoleViewer), false, http.MethodGet, "/attention")).Body.String(); !strings.Contains(body, "2 stacks") {
		t.Error("a viewer's page:", body)
	}

	const path = "/web/stacks/local/app/backups/not-needed"
	r := fixtureRequest(http.MethodPost, path, url.Values{"not_needed": {"true"}}.Encode())
	r.AddCookie(rig.owner.cookie)
	r.Header.Set("X-CSRF-Token", rig.owner.csrf)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if w := rig.send(r); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Backup not needed") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if !rig.notNeeded(t, "app") {
		t.Fatal("not saved")
	}
	rig.s.audit.Flush()
	if log := auditFile(t, rig.s); !strings.Contains(log, "stack.backup.not_needed") {
		t.Error("not in the audit log:", log)
	}
	if got := missing(ask(rig.ownerToken, "/api/attention")); !slices.Equal(got, []string{"local/" + otherMarker}) {
		t.Error("still listed:", got)
	}

	// Every warning off: each answer names what is, and alerts are judged all
	// the same.
	for _, name := range []switches.Name{switches.WarnNoBackup, switches.WarnChangedOutside, switches.WarnDiskFull, switches.WarnTriggerExpired} {
		testutil.OK(t, rig.s.switches.Turn(name, false))
	}
	for who, got := range map[string]findings.Answer{"owner": ask(rig.ownerToken, "/api/attention"), "held": ask(held, "/api/attention"), "agent": ask(bot, "/api/agent/attention")} {
		if len(missing(got)) != 0 || !slices.Equal(got.Off, findings.Optional) {
			t.Errorf("%s: %v off %v", who, missing(got), got.Off)
		}
	}
	text, failed := rig.tool(bot, "needs_attention", nil)
	var told findings.Answer
	if testutil.OK(t, json.Unmarshal([]byte(text), &told)); failed || !slices.Equal(told.Off, findings.Optional) {
		t.Error("the tool:", text)
	}
	_, judged := rig.s.web.HeldFindings(t.Context())
	if !slices.ContainsFunc(judged.Findings, func(f findings.Finding) bool { return f.Kind == findings.StackNoBackup }) {
		t.Errorf("alerts are judged without what is off: %+v", judged.Findings)
	}
	testutil.OK(t, rig.s.switches.Turn(switches.Metrics, true))
	if body := rig.send(withToken(rig.metricsKey, http.MethodGet, "/metrics")).Body.String(); strings.Contains(body, "stack_no_backup") || !strings.Contains(body, "brine_findings") {
		t.Error("metrics with it off:", body)
	}
	testutil.OK(t, rig.s.switches.Turn(switches.WarnNoBackup, true))
	if body := rig.send(withToken(rig.metricsKey, http.MethodGet, "/metrics")).Body.String(); !strings.Contains(body, `brine_findings{kind="stack_no_backup",severity="warn"} 1`) {
		t.Error("metrics with it on:", body)
	}
}
