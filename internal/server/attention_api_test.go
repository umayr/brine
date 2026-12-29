//go:build linux || darwin

package server

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

// Names that a token held to the stack "app" must never be told.
const (
	otherMarker  = "vaultmarker" // another stack
	textMarker   = "sekretmarker"
	hostMarker   = "atticmarker"
	ownerMarker  = "cellarmarker" // an incoming trigger, which is an owner's
	healthyStack = "other"        // of the rig, with nothing wrong
)

// crashEngine is this machine's engine, with one crashed container of two
// stacks and one of none.
type crashEngine struct {
	quietEngine
	fails bool
}

func (e crashEngine) ListContainers(context.Context) ([]engine.ContainerInfo, error) {
	if e.fails {
		return nil, errors.New("synthetic failure")
	}
	crashed := func(name, stack string) engine.ContainerInfo {
		return engine.ContainerInfo{ID: "id-" + name, Name: name, Stack: stack, State: "exited", Status: "Exited (1) 2 minutes ago",
			Labels: map[string]string{"dill.stack": stack, "dill.service": "web"}}
	}
	return []engine.ContainerInfo{crashed("app-web", "app"), crashed(otherMarker+"-web", otherMarker), crashed("loose-"+otherMarker, "")}, nil
}

// farDir is one paired host that is not connected.
type farDir struct{ syntheticDir }

func (farDir) List() []hosts.Host { return []hosts.Host{{ID: "h9", Name: hostMarker}} }

func (d farDir) Get(id string) (hosts.Host, bool) { return d.List()[0], id == "h9" }

// attentionRig has a failed deploy and a crashed container on "app" and on a
// stack a limited token is not for, and a paired host that is not connected.
func attentionRig(t *testing.T, fails bool) *proposeRig {
	t.Helper()
	rig := newLimitedRig(t)
	_, err := rig.stacks.CreateFiles("", otherMarker, "compose.pkl", map[string]string{"compose.pkl": proposeRecipe(`"x"`), "schema.pkl": proposeSchema})
	testutil.OK(t, err)
	for _, name := range []string{"app", otherMarker} {
		// Later than the stack was made: an earlier one would be another stack's.
		rec := hosttest.Record(hostdeploy.LocalHost, hostdeploy.ActionUp, hostdeploy.OutcomeFailed, "workspace", "", -2*time.Minute,
			`{"outcome":"failed","detail":"port 80 is held by `+otherMarker+`-web `+textMarker+`"}`)
		rec.Stack, rec.StackID = name, store.StackID(name)
		testutil.OK(t, rig.s.deploys.Requests.Store.Save(rec))
	}
	lab, err := hosttest.NewLab(t.TempDir())
	testutil.OK(t, err)
	t.Cleanup(lab.Close)
	// Webhooks and Brine's backup are on, and the backup's history cannot be
	// read, which is for owners to know.
	backups := t.TempDir()
	testutil.OK(t, os.WriteFile(filepath.Join(backups, "history.json"), []byte("{"), 0o600))
	rig.s = remake(t, rig.s, func(d *Deps) {
		cfg := *d.Config
		cfg.WebhooksEnabled, cfg.BackupDir = true, backups
		d.Config = &cfg
		d.Agent = agent.NewLocalAgent(crashEngine{fails: fails}, d.Agent.Dill())
		pairedWith(farDir{syntheticDir{&syntheticHost{}}}, lab.Manager())(d)
	})
	return rig
}

func decodeAttention(t *testing.T, w *httptest.ResponseRecorder) (out findings.Answer) {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	testutil.OK(t, json.Unmarshal(w.Body.Bytes(), &out))
	return out
}

// kinds are the findings as "kind stack", sorted.
func kinds(list []findings.Told) (out []string) {
	for _, f := range list {
		out = append(out, strings.TrimSpace(string(f.Kind)+" "+f.About.Stack))
	}
	slices.Sort(out)
	return out
}

// unjudged are the sources not judged for that reason, sorted and each once.
func unjudged(a findings.Answer, why string) (out []string) {
	for _, n := range a.NotJudged {
		if n.Why == why {
			out = append(out, string(n.Source))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func TestAttentionIsAnsweredByRole(t *testing.T) {
	t.Parallel()
	rig := attentionRig(t, false)
	bot := rig.agent("bot", auth.Proposal{Stacks: rig.bound("app")})
	rig.ok(bot, "POST", "/api/agent/drafts", draftOf("app", map[string]string{"compose.pkl": proposeRecipe(`"x"`)}))
	// A trigger is not saved with an end date that has passed, so this one's
	// passes while the test waits.
	ends := time.Now().Add(time.Second)
	_, _, err := rig.s.webhooks.SaveTrigger(t.Context(), webhooks.Trigger{Name: ownerMarker, StackID: "a-stack", TargetID: "a-target", Action: "plan", Enabled: true, ExpiresAt: ends})
	testutil.OK(t, err)
	time.Sleep(time.Until(ends))

	session := func(p principal) func() *http.Request {
		return func() *http.Request { return rig.as(p, false, http.MethodGet, "/api/attention") }
	}
	bearer := func(token string) func() *http.Request {
		return func() *http.Request { return withToken(token, http.MethodGet, "/api/attention") }
	}
	ownersOnly := []string{"alerts", "audit", "backups", "drafts", "people", "switches", "triggers", "webhook_deliveries"}
	everyones := []string{"container_crashed local/app", "container_crashed local/" + otherMarker, "deploy_failed local/app", "deploy_failed local/" + otherMarker, "host_not_connected"}
	for who, c := range map[string]struct {
		request func() *http.Request
		owner   bool
		hidden  string
	}{
		"owner session":    {session(rig.owner), true, ""},
		"deployer session": {session(rig.session(t, "sso:deployer", auth.RoleDeployer)), false, findings.WhyNotToAccount},
		"viewer session":   {session(rig.session(t, "sso:viewer", auth.RoleViewer)), false, findings.WhyNotToAccount},
		"the owner's API":  {bearer(rig.ownerToken), true, ""},
		"owner token":      {bearer(rig.token(t, "full", auth.RoleOwner)), true, ""},
		"deployer token":   {bearer(rig.token(t, "deployer", auth.RoleDeployer)), false, findings.WhyNotToToken},
		"viewer token":     {bearer(rig.token(t, "viewer", auth.RoleViewer)), false, findings.WhyNotToToken},
	} {
		w := rig.send(c.request())
		got := decodeAttention(t, w)
		want := everyones
		if c.owner {
			want = append([]string{"backup_history_unavailable", "draft_waiting local/app", "trigger_expired"}, everyones...)
			slices.Sort(want)
		}
		if slices.Contains(unjudged(got, findings.WhyFailed), "backups") != c.owner {
			t.Errorf("%s: backups %+v", who, got.NotJudged)
		}
		if strings.Contains(w.Body.String(), ownerMarker) != c.owner {
			t.Errorf("%s: the trigger: %s", who, w.Body)
		}
		if !slices.Equal(kinds(got.Findings), want) {
			t.Errorf("%s: %v, want %v", who, kinds(got.Findings), want)
		}
		if len(got.Others) != 1 || got.Others[0].About.Name != "loose-"+otherMarker {
			t.Errorf("%s: others %+v", who, got.Others)
		}
		if got.AllClear {
			t.Errorf("%s: all clear", who)
		}
		hidden := append(unjudged(got, findings.WhyNotToAccount), unjudged(got, findings.WhyNotToToken)...)
		switch {
		case c.owner && len(hidden) != 0:
			t.Errorf("%s: not visible: %v", who, hidden)
		case !c.owner && !slices.Equal(unjudged(got, c.hidden), ownersOnly):
			t.Errorf("%s: not visible: %v, want %v", who, unjudged(got, c.hidden), ownersOnly)
		}
		// The engine's and the host's words are those of the page.
		if !strings.Contains(w.Body.String(), textMarker) {
			t.Errorf("%s: the host's words are missing", who)
		}
	}

	// The page goes on showing a viewer the trigger.
	page := rig.send(rig.as(rig.session(t, "sso:reader", auth.RoleViewer), false, http.MethodGet, "/attention"))
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), ownerMarker) {
		t.Errorf("a viewer's page: %d %s", page.Code, page.Body)
	}

	for who, c := range map[string]struct {
		request *http.Request
		status  int
	}{
		"no sign-in":             {fixtureRequest(http.MethodGet, "/api/attention", ""), http.StatusUnauthorized},
		"an agent":               {withToken(bot, http.MethodGet, "/api/attention"), http.StatusForbidden},
		"the metrics key":        {withToken(rig.metricsKey, http.MethodGet, "/api/attention"), http.StatusForbidden},
		"no sign-in, as agent":   {fixtureRequest(http.MethodGet, "/api/agent/attention", ""), http.StatusUnauthorized},
		"the owner, as agent":    {rig.as(rig.owner, false, http.MethodGet, "/api/agent/attention"), http.StatusForbidden},
		"a viewer token, agent":  {withToken(rig.token(t, "v2", auth.RoleViewer), http.MethodGet, "/api/agent/attention"), http.StatusForbidden},
		"the metrics key, agent": {withToken(rig.metricsKey, http.MethodGet, "/api/agent/attention"), http.StatusForbidden},
	} {
		w := rig.send(c.request)
		if w.Code != c.status || strings.Contains(w.Body.String(), "findings") {
			t.Errorf("%s: %d %s", who, w.Code, w.Body)
		}
	}
}

func TestAttentionOfATokenForStacksNamesNoOther(t *testing.T) {
	t.Parallel()
	rig := attentionRig(t, false)
	bot := rig.agent("bot", auth.Proposal{Stacks: rig.bound("app")})
	rig.mcpOn("needs_attention")

	text, failed := rig.tool(bot, "needs_attention", nil)
	if failed {
		t.Fatal(text)
	}
	answers := map[string]string{
		"limited token":  rig.do(rig.limited("app-read", auth.RightRead, "app"), "GET", "/api/attention", nil).Body.String(),
		"agent over API": rig.do(bot, "GET", "/api/agent/attention", nil).Body.String(),
		"agent over MCP": text,
	}
	for who, body := range answers {
		var got findings.Answer
		testutil.OK(t, json.Unmarshal([]byte(body), &got))
		if want := []string{"container_crashed local/app", "deploy_failed local/app"}; !slices.Equal(kinds(got.Findings), want) {
			t.Errorf("%s: %v", who, kinds(got.Findings))
		}
		for _, marker := range []string{otherMarker, textMarker, hostMarker, givenValue, otherValue} {
			if strings.Contains(body, marker) {
				t.Errorf("%s is told %q: %s", who, marker, body)
			}
		}
		want := []string{"alerts", "audit", "backups", "disk", "drafts", "hosts", "other_stacks", "people", "switches", "triggers", "webhook_deliveries"}
		if got.AllClear || len(got.Others) != 0 || !slices.Equal(unjudged(got, findings.WhyNotToToken), want) {
			t.Errorf("%s: %s", who, body)
		}
	}

	// Nothing found for its stacks is not all being well.
	calm := decodeAttention(t, rig.do(rig.limited("calm", auth.RightRead, healthyStack), "GET", "/api/attention", nil))
	if len(calm.Findings) != 0 || calm.AllClear || len(calm.NotJudged) == 0 {
		t.Errorf("a stack with nothing wrong: %+v", calm)
	}
	// A token for all stacks is told of them, and still nothing of hosts.
	w := rig.do(rig.limited("all", auth.RightRead), "GET", "/api/attention", nil)
	all := decodeAttention(t, w)
	if len(all.Findings) != 4 || len(all.Others) != 0 || strings.Contains(w.Body.String(), hostMarker) || strings.Contains(w.Body.String(), textMarker) {
		t.Errorf("all stacks: %s", w.Body)
	}
}

func TestAttentionSaysWhatCouldNotBeRead(t *testing.T) {
	t.Parallel()
	rig := attentionRig(t, true)
	// A record that cannot be read makes the deploys unknown.
	testutil.OK(t, filepath.WalkDir(rig.s.Config.DataDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.Contains(path, string(filepath.Separator)+"app"+string(filepath.Separator)) ||
			filepath.Ext(path) != ".json" || !strings.Contains(path, "host-deploys") {
			return err
		}
		return os.WriteFile(path, []byte("{"), 0o600)
	}))
	for who, token := range map[string]string{"owner": rig.ownerToken, "limited": rig.limited("app-read", auth.RightRead, "app")} {
		got := decodeAttention(t, rig.do(token, "GET", "/api/attention", nil))
		failed := unjudged(got, findings.WhyFailed)
		if got.AllClear || !slices.Contains(failed, "containers") || !slices.Contains(failed, "deploys") {
			t.Errorf("%s: %+v", who, got.NotJudged)
		}
	}
	// The stacks' backups go by the triggers: that they are not known is for
	// everyone, and that the triggers are not is an owner's.
	testutil.OK(t, rig.s.webhooks.Close())
	for who, c := range map[string]struct {
		token string
		owner bool
	}{"owner": {rig.ownerToken, true}, "viewer": {rig.token(t, "viewer", auth.RoleViewer), false}} {
		got := decodeAttention(t, rig.do(c.token, "GET", "/api/attention", nil))
		if list := kinds(got.Findings); !slices.Contains(list, "stack_backups_unavailable") || slices.Contains(list, "triggers_unavailable") != c.owner {
			t.Errorf("%s, triggers unread: %v", who, list)
		}
	}
}
