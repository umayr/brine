package web

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/localattempts"
	"github.com/umayr/brine/internal/store"
)

// alphaHost is a directory with one paired host, h1, named alpha.
type alphaHost struct{ hosts.Directory }

func (alphaHost) Get(id string) (hosts.Host, bool) {
	return hosts.Host{ID: id, Name: "alpha"}, id == "h1"
}

func deployAt(stack, host, action, outcome string, age time.Duration) stackDeploy {
	sent := attentionNow.Add(-age)
	rec := &hostdeploy.Record{RequestID: strings.Repeat("a", 32), Stack: stack, Host: "h", Action: action, Actor: "admin",
		CreatedAt: sent.Add(-time.Minute), SentAt: &sent, UpdatedAt: sent.Add(time.Second), State: hostdeploy.StateRecorded, Outcome: outcome}
	if outcome == "" {
		rec.State = hostdeploy.StateSending
	}
	return stackDeploy{Stack: stack, HostName: host, Record: rec}
}

// Deploy records through a paired host or Brine's own agent are in the queue
// in Dill's words, and only when they did not end cleanly.
func TestAttentionNamesDeploysThatDidNotEndCleanly(t *testing.T) {
	failed := deployAt("failed", "alpha", "up", "failed", time.Hour)
	failed.Record.Reason = "pull access denied"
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
	want := []string{"err:declined:Stop declined", "err:failed:Up failed", "unknown:acked:Down outcome unknown", "unknown:lost:Up has no outcome yet"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for _, item := range items {
		if item.Title == "failed" && (item.Reason != "Dill reported failed: pull access denied. Inspect the stack's history before retrying." || item.Href != "/stacks/failed?tab=history" || item.Meta != "Up · admin · alpha") {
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

// A local stack with ledger attempts and deploy records is decided by the newer.
func TestAttentionDecidesALocalStackByItsNewerRecord(t *testing.T) {
	attempt := func(state localattempts.State, age time.Duration) stackAttempt {
		return stackAttempt{Stack: "web", Record: localattempts.Record{State: state, StartedAt: attentionNow.Add(-age), FinishedAt: attentionNow.Add(-age), Input: localattempts.Input{Action: "restart", Actor: "admin"}}}
	}
	for _, tc := range []struct {
		name    string
		attempt stackAttempt
		deploy  stackDeploy
		want    []string
	}{
		{"a newer agent success clears an older runner error", attempt(localattempts.ReturnedError, 2*time.Hour), deployAt("web", "this machine", "up", "succeeded", time.Hour), nil},
		{"a newer runner error beside an older agent success", attempt(localattempts.ReturnedError, time.Minute), deployAt("web", "this machine", "up", "succeeded", time.Hour), []string{"err:web:Restart returned an error"}},
		{"a newer unknown agent deploy beside an older runner success", attempt(localattempts.ReturnedOK, 2*time.Hour), deployAt("web", "this machine", "up", "unknown", time.Hour), []string{"unknown:web:Up outcome unknown"}},
		{"a newer runner success clears an older unknown deploy", attempt(localattempts.ReturnedOK, time.Minute), deployAt("web", "this machine", "up", "unknown", time.Hour), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := summarize(buildAttention(attentionInput{Now: attentionNow, PendingAfter: 10 * time.Minute, Attempts: []stackAttempt{tc.attempt}, Deploys: []stackDeploy{tc.deploy}}))
			if len(got) == 0 {
				got = nil
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRecentLifecycleMergesBothKinds(t *testing.T) {
	attempts := []stackAttempt{{Stack: "old", Record: localattempts.Record{State: localattempts.ReturnedOK, StartedAt: attentionNow.Add(-3 * time.Hour), Input: localattempts.Input{Action: "deploy", Actor: "admin"}}}}
	deploys := []stackDeploy{
		deployAt("paired", "alpha", "up", "succeeded", time.Hour),
		deployAt("local", "this machine", "down", "running", time.Minute),
		deployAt("lost", "this machine", "up", "", 2*time.Hour),
	}
	var got []string
	for _, r := range recentLifecycle(attempts, deploys, attentionNow, 10*time.Minute, 3) {
		got = append(got, r.Stack+":"+r.Action+":"+r.Tone+":"+r.Href)
	}
	want := []string{"local:Down:run:/stacks/local?tab=history", "paired:Up:ok:/stacks/paired?tab=history", "lost:Up:unknown:/stacks/lost?tab=history"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if rows := recentLifecycle(attempts, nil, attentionNow, 10*time.Minute, 3); len(rows) != 1 || rows[0].Href != "/stacks/old/attempts" {
		t.Fatalf("a ledger row links to Attempts: %+v", rows)
	}
}

// Each stack's records are those of the host that deploys it now; reviewed
// requests were never sent; one unreadable stack makes them all unavailable.
func TestReadDeploysFollowsEachStacksHost(t *testing.T) {
	dir := t.TempDir()
	st := hostdeploy.NewStore(dir)
	save := func(stack, host, outcome string) {
		rec := hostRecord(host, "up", outcome, "workspace", "", time.Hour, "")
		rec.Stack = stack
		if err := st.Save(rec); err != nil {
			t.Fatal(err)
		}
	}
	save("local", hostdeploy.LocalHost, "failed")
	save("local", "h1", "failed") // from before the stack moved here
	save("paired", "h1", "succeeded")
	reviewed := hostRecord("h1", "up", "", "workspace", "", time.Minute, "")
	reviewed.Stack, reviewed.State = "paired", hostdeploy.StateReviewed
	if err := st.Save(reviewed); err != nil {
		t.Fatal(err)
	}
	h := &Handler{hosts: &hostsAccess{dir: alphaHost{}}}
	h.EnableHostDeploys(hostdeploy.New(nil, st, nil))
	stacks := []*store.Stack{{Name: "local"}, {Name: "paired", Host: "h1"}}

	names := func(ds []stackDeploy) []string {
		var out []string
		for _, d := range ds {
			out = append(out, d.Stack+"@"+d.Record.Host)
		}
		slices.Sort(out)
		return out
	}
	if got, bad := h.readDeploys(stacks); bad || !reflect.DeepEqual(names(got), []string{"paired@h1"}) {
		t.Fatalf("local deploys off: %v %v", names(got), bad)
	}
	h.EnableLocalDeploys()
	got, bad := h.readDeploys(stacks)
	if bad || !reflect.DeepEqual(names(got), []string{"local@local", "paired@h1"}) {
		t.Fatalf("local deploys on: %v %v", names(got), bad)
	}
	for _, d := range got {
		if want := map[string]string{"local": "this machine", "paired": "alpha"}[d.Stack]; d.HostName != want {
			t.Errorf("host name %q", d.HostName)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "paired", strings.Repeat("f", 32)+".json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, bad := h.readDeploys(stacks); !bad || got != nil {
		t.Fatalf("unreadable: %v %v", got, bad)
	}
}
