package web

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// alphaHost is a directory with one paired host, h1, named alpha.
type alphaHost struct{ hosts.Directory }

func (alphaHost) Get(id string) (hosts.Host, bool) {
	return hosts.Host{ID: id, Name: "alpha"}, id == "h1"
}

func (alphaHost) List() []hosts.Host { return []hosts.Host{{ID: "h1", Name: "alpha"}} }

func (alphaHost) Client(string) (agentapi.HostServiceClient, error) {
	return nil, hosts.ErrNotConnected
}

func deployAt(stack, host string, action hostdeploy.Action, outcome hostdeploy.Outcome, age time.Duration) stackDeploy {
	sent := attentionNow.Add(-age)
	rec := &hostdeploy.Record{RequestID: strings.Repeat("a", 32), Stack: stack, StackID: store.StackID(stack), Host: "h", Action: action, Actor: "admin",
		CreatedAt: sent.Add(-time.Minute), SentAt: &sent, UpdatedAt: sent.Add(time.Second), State: hostdeploy.StateRecorded, Outcome: outcome}
	if outcome == "" {
		rec.State = hostdeploy.StateSending
	}
	return stackDeploy{Stack: "local/" + stack, HostName: host, Record: rec}
}

// Deploy records through a paired host or Brine's own agent are in the queue
// in Dill's words, and only when they did not end cleanly.
func TestAttentionNamesDeploysThatDidNotEndCleanly(t *testing.T) {
	t.Parallel()
	failed := deployAt("failed", "alpha", "up", "failed", time.Hour)
	failed.Record.Reason = "engine_error"
	failed.Record.Result = json.RawMessage(`{"outcome":"failed","detail":"pull access denied"}`)
	acked := deployAt("acked", "this machine", "down", "unknown", time.Hour)
	acked.Record.Acknowledged = true
	fenced := deployAt("fenced", "alpha", "up", "failed", time.Hour)
	fenced.Record.Fenced = true
	in := attentionInput{Now: attentionNow, PendingAfter: 10 * time.Minute, Deploys: []stackDeploy{
		failed, acked, fenced,
		deployAt("fine", "alpha", "up", "succeeded", time.Hour),
		deployAt("running", "alpha", "up", "running", time.Minute),
		deployAt("lost", "this machine", "up", "", time.Hour),
		deployAt("declined", "alpha", "stop", "declined", time.Hour),
	}}
	items := buildAttention(in)
	got := summarize(items)
	slices.Sort(got)
	want := []string{"err:declined:Stop failed, nothing changed", "err:failed:Deploy failed", "unknown:acked:Down outcome unknown", "unknown:lost:Deploy outcome unknown"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for _, item := range items {
		if item.Title == "failed" && (item.Reason != "Pull access denied. Sent by admin to alpha." || item.Href != "/stacks/local/failed?tab=history" || item.Meta != "") {
			t.Errorf("failed item: %+v", item)
		}
		if item.Title == "acked" && !strings.Contains(item.Reason, "acknowledged") {
			t.Errorf("acknowledged unknown: %+v", item)
		}
	}
	if got := summarize(buildAttention(attentionInput{Now: attentionNow, DeploysUnavailable: true})); !reflect.DeepEqual(got, []string{"unknown:Deploy records:Unavailable"}) {
		t.Fatalf("unavailable: %v", got)
	}
}

// Each stack's records are those of the host that deploys it now; reviewed
// requests were never sent; one unreadable stack makes them all unavailable.
func TestReadDeploysFollowsEachStacksHost(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	st := hostdeploy.NewStore(dir)
	save := func(stack, host string, outcome hostdeploy.Outcome) {
		rec := hosttest.Record(host, "up", outcome, "workspace", "", time.Hour, "")
		rec.Stack, rec.StackID = stack, store.StackID(stack)
		testutil.OK(t, st.Save(rec))
	}
	save("local", hostdeploy.LocalHost, "failed")
	save("local", "h1", "failed") // from before the stack moved here
	save("paired", "h1", "succeeded")
	reviewed := hosttest.Record("h1", "up", "", "workspace", "", time.Minute, "")
	reviewed.Stack, reviewed.StackID, reviewed.State = "paired", "paired", hostdeploy.StateReviewed
	testutil.OK(t, st.Save(reviewed))
	h := newHandler(t, Deps{})
	h.fleet = h.hosts.newHostsAccess(alphaHost{}, nil)
	enableDeploys(t, h, hosttest.Requests(alphaHost{}, st), false)
	stacks := []*store.Stack{{ID: "local", Name: "local"}, {ID: "paired", Name: "paired", Host: "h1"}}

	names := func(ds []stackDeploy) []string {
		var out []string
		for _, d := range ds {
			out = append(out, d.Stack+"@"+d.Record.Host)
		}
		slices.Sort(out)
		return out
	}
	if got, bad := h.home.readDeploys(stacks); bad || !reflect.DeepEqual(names(got), []string{"alpha/paired@h1"}) {
		t.Fatalf("local deploys off: %v %v", names(got), bad)
	}
	enableDeploys(t, h, h.Deploys.Requests.Deps, true)
	got, bad := h.home.readDeploys(stacks)
	if bad || !reflect.DeepEqual(names(got), []string{"alpha/paired@h1", "local/local@local"}) {
		t.Fatalf("local deploys on: %v %v", names(got), bad)
	}
	for _, d := range got {
		_, name, _ := strings.Cut(d.Stack, "/")
		if want := map[string]string{"local": "local", "paired": "alpha"}[name]; d.HostName != want {
			t.Errorf("host name %q", d.HostName)
		}
	}
	testutil.Write(t, filepath.Join(dir, "paired", strings.Repeat("f", 32)+".json"), "{")
	if got, bad := h.home.readDeploys(stacks); !bad || got != nil {
		t.Fatalf("unreadable: %v %v", got, bad)
	}
}

func TestInterruptedUpdateAttention(t *testing.T) {
	t.Parallel()
	now := time.Now()
	in := attentionInput{Now: now, PendingAfter: time.Minute, Stacks: []*store.Stack{{ID: "web", Name: "web"}},
		Containers: []engine.ContainerInfo{{Name: "web-app.dill-previous", Stack: "web"}}}
	items := interruptedAttention(in, nil)
	if len(items) != 1 || items[0].Action != "Recover" {
		t.Fatalf("%+v", items)
	}
	sent := now.Add(-time.Second)
	running := map[string]stackDeploy{"local/web": {Record: &hostdeploy.Record{Outcome: hostdeploy.OutcomeRunning, SentAt: &sent}}}
	if items := interruptedAttention(in, running); len(items) != 0 {
		t.Fatalf("a running update is not interrupted: %+v", items)
	}
}
