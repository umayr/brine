package web

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
)

// namedHosts is a directory that knows one paired host by name.
type namedHosts struct{ hosts.Directory }

func (namedHosts) Get(id string) (hosts.Host, bool) {
	if id == "h1" {
		return hosts.Host{ID: id, Name: "box-one"}, true
	}
	return hosts.Host{}, false
}

func (d namedHosts) List() []hosts.Host {
	host, _ := d.Get("h1")
	return []hosts.Host{host}
}

func deploysHarness(t *testing.T, recs ...*hostdeploy.Record) (*activityHarness, string) {
	t.Helper()
	dir := t.TempDir()
	st := hostdeploy.NewStore(dir)
	for _, r := range recs {
		if err := st.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	a := newActivityHarness(t, func(h *Handler, s store.StackStore) {
		for _, n := range []string{"demo", "other"} {
			if _, err := s.Create(n, fmt.Sprintf("config {\n  name = %q\n}\n", n)); err != nil {
				t.Fatal(err)
			}
		}
		h.hosts = &hostsAccess{dir: namedHosts{}}
		enableDeploys(t, h, hostdeploy.New(nil, st, nil), false)
	})
	return a, dir
}

func deploySource(t *testing.T, a *activityHarness) (activitySnapshot, activitySource) {
	t.Helper()
	snap := a.handler.readActivity(t.Context(), time.Now().UTC())
	return snap, snap.source(srcDeploys)
}

func deployRecs(snap activitySnapshot) map[string]activityRecord {
	out := map[string]activityRecord{}
	for _, r := range snap.Records {
		if r.Kind == srcDeploys {
			out[r.Fields[0].Value] = r
		}
	}
	return out
}

func TestActivityDeploysOffWithoutHostDeploy(t *testing.T) {
	a := newActivityHarness(t, nil)
	_, src := deploySource(t, a)
	if src.State != "off" || src.Reason != "Deploys to hosts are off." || src.Label != "Deploys" {
		t.Fatalf("source %+v", src)
	}
	if body := a.session("/activity").Body.String(); !strings.Contains(body, `data-activity-off="deploys"`) {
		t.Error("off source is not stated on the page")
	}
}

func TestActivityDeploysFromLocalAndPairedStacks(t *testing.T) {
	local := hosttest.Record(hostdeploy.LocalHost, "up", "succeeded", "workspace", hosttest.RevID(1), time.Hour, "")
	paired := hosttest.Record("h1", "down", "failed", "git", hosttest.RevID(2), 2*time.Hour, "")
	paired.Stack = "other"
	paired.Reason = "boom: raw reason"
	reviewed := hosttest.Record("h1", "up", "", "workspace", hosttest.RevID(3), time.Minute, "")
	reviewed.State = hostdeploy.StateReviewed
	a, _ := deploysHarness(t, local, paired, reviewed)
	snap, src := deploySource(t, a)
	if src.State != "ok" {
		t.Fatalf("source %+v", src)
	}
	got := deployRecs(snap)
	if len(got) != 2 {
		t.Fatalf("got %d records, want 2 (reviewed is skipped): %+v", len(got), got)
	}
	l, p := got[local.RequestID], got[paired.RequestID]
	if l.Target != "this host" || l.Stack != "demo" || l.Action != "deploy" || l.Source != "Browser" || !strings.HasPrefix(l.ID, "d-") || !validActivityID(l.ID) {
		t.Errorf("local %+v", l)
	}
	if p.Target != "box-one" || p.Stack != "other" || p.Action != "down" || p.Outcome != outFailed {
		t.Errorf("paired %+v", p)
	}
	has := func(r activityRecord, label, value string) bool {
		for _, f := range r.Fields {
			if f.Label == label && f.Value == value {
				return true
			}
		}
		return false
	}
	if !has(p, "Dill outcome", "failed") || !has(p, "Dill reason", "boom: raw reason") || !has(p, "Source revision", hosttest.RevID(2)) || !has(p, "Stack source", "git") {
		t.Errorf("raw values missing: %+v", p.Fields)
	}
	if p.Links[0].Href != "/stacks/other?tab=history" {
		t.Errorf("history link %q", p.Links[0].Href)
	}
	if got := distinct(snap.Records, func(r activityRecord) string { return r.Target }); !strings.Contains(strings.Join(got, ","), "box-one") || !strings.Contains(strings.Join(got, ","), "this host") {
		t.Errorf("targets %v", got)
	}
	if got := (activityFilter{Target: "box-one"}).apply(snap.Records); len(got) != 1 || got[0].ID != p.ID {
		t.Errorf("target filter %+v", got)
	}
}

func TestActivityDeployOutcomeMapping(t *testing.T) {
	mk := func(outcome hostdeploy.Outcome, ago time.Duration, edit func(*hostdeploy.Record)) *hostdeploy.Record {
		r := hosttest.Record("local", "up", outcome, "workspace", hosttest.RevID(1), ago, "")
		if edit != nil {
			edit(r)
		}
		return r
	}
	cases := []struct {
		name         string
		rec          *hostdeploy.Record
		outcome, lbl string
	}{
		{"succeeded", mk("succeeded", time.Hour, nil), outSucceeded, "Succeeded"},
		{"failed", mk("failed", time.Hour, nil), outFailed, "Failed"},
		{"cancelled", mk("cancelled", time.Hour, nil), outFailed, "Cancelled"},
		{"declined", mk("declined", time.Hour, nil), outFailed, "Declined"},
		{"unknown", mk("unknown", time.Hour, nil), outUnknown, "Unknown"},
		{"acknowledged", mk("unknown", time.Hour, func(r *hostdeploy.Record) { r.Acknowledged = true }), outUnknown, "Unknown (acknowledged)"},
		{"fenced", mk("failed", time.Hour, func(r *hostdeploy.Record) { r.Fenced = true }), outRefused, "Fenced"},
		{"running", mk("running", time.Minute, nil), outPending, "In progress"},
		{"stale running", mk("running", 3*time.Hour, nil), outUnknown, "Unknown"},
		{"sending", mk("", time.Minute, nil), outPending, "In progress"},
		{"stale sending", mk("", 3*time.Hour, nil), outUnknown, "Unknown"},
		{"sending without sent time", mk("", 0, func(r *hostdeploy.Record) { r.SentAt = nil; r.CreatedAt = time.Now().Add(-3 * time.Hour) }), outUnknown, "Unknown"},
	}
	now := time.Now().UTC()
	for _, c := range cases {
		got := deployRecords([]*hostdeploy.Record{c.rec}, func(string) string { return "x" }, now, 15*time.Minute)
		if len(got) != 1 || got[0].Outcome != c.outcome || got[0].Label != c.lbl {
			t.Errorf("%s: %+v, want %s / %s", c.name, got, c.outcome, c.lbl)
		}
	}
	ack := deployRecords([]*hostdeploy.Record{cases[5].rec}, func(string) string { return "x" }, now, time.Hour)[0]
	found := false
	for _, f := range ack.Fields {
		found = found || f.Label == "Acknowledged"
	}
	if !found {
		t.Error("acknowledged is not in the fields")
	}
	if fenced := deployRecords([]*hostdeploy.Record{cases[6].rec}, func(string) string { return "x" }, now, time.Hour)[0]; fenced.Tone() == "ok" {
		t.Error("fenced must not look like success")
	}
}

// One record that cannot be read names its stack and hides no other's deploys.
func TestActivityShowsDeploysBesideACorruptRecord(t *testing.T) {
	good := hosttest.Record("local", "up", "succeeded", "workspace", hosttest.RevID(1), time.Hour, "")
	a, root := deploysHarness(t, good)
	dir := filepath.Join(root, "other")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, strings.Repeat("a", 32)+".json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	snap, src := deploySource(t, a)
	if src.State != "unavailable" || src.Reason != "Not every deploy record of other could be read." {
		t.Fatalf("source %+v", src)
	}
	if len(deployRecs(snap)) != 1 {
		t.Errorf("the readable deploys: %+v", snap.Records)
	}
	if body := a.session("/activity").Body.String(); !strings.Contains(body, `data-activity-unavailable="deploys"`) || !strings.Contains(body, "data-activity-row") {
		t.Error("the page shows the readable deploys and says that some are missing")
	}
}

func TestActivityKeepsTheDeploysOfARemovedStack(t *testing.T) {
	gone := hosttest.Record("local", "up", "succeeded", "workspace", hosttest.RevID(1), time.Hour, "")
	gone.Stack = "gone"
	a, _ := deploysHarness(t, gone)
	if snap, src := deploySource(t, a); src.State != "ok" || len(deployRecs(snap)) != 1 {
		t.Fatalf("source %+v, records %+v", src, snap.Records)
	}
}

func TestActivityDeploysUnavailableWhenTheirFolderCannotBeRead(t *testing.T) {
	a, root := deploysHarness(t)
	breakFolder(t, root)
	if _, src := deploySource(t, a); src.State != "unavailable" || src.Reason != "Deploy records could not be read." {
		t.Fatalf("source %+v", src)
	}
}

func TestActivityDeployDetailRenders(t *testing.T) {
	rec := hosttest.Record("h1", "up", "unknown", "workspace", hosttest.RevID(4), time.Hour, "")
	rec.Reason = "agent went away"
	rec.Acknowledged = true
	a, _ := deploysHarness(t, rec)
	snap, _ := deploySource(t, a)
	r, ok := deployRecs(snap)[rec.RequestID]
	if !ok {
		t.Fatal("record missing")
	}
	w := a.session("/activity/" + r.ID)
	body := w.Body.String()
	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, body)
	}
	for _, want := range []string{"Stack action", "box-one", "agent went away", rec.RequestID, "Unknown (acknowledged)", "/stacks/demo?tab=history"} {
		if !strings.Contains(body, want) {
			t.Errorf("detail lacks %q", want)
		}
	}
	if w := a.session("/activity?target=box-one"); !strings.Contains(w.Body.String(), "/activity/"+r.ID) {
		t.Error("list does not show the deploy")
	}
}

// Automation names itself in the record's actor; the browser is the rest.
func TestActivityDeploySourceFollowsTheActor(t *testing.T) {
	var recs []*hostdeploy.Record
	for _, actor := range []string{"admin", "api: ci", "webhook: nightly", "git: abc1234"} {
		rec := hosttest.Record("local", "up", "succeeded", "workspace", "", time.Hour, "")
		rec.Actor = actor
		recs = append(recs, rec)
	}
	var got []string
	for _, r := range deployRecords(recs, func(string) string { return "this machine" }, time.Now(), time.Minute) {
		got = append(got, r.Actor+"="+r.Source)
	}
	if want := []string{"admin=Browser", "api: ci=API", "webhook: nightly=Webhook", "git: abc1234=Git auto-deploy"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %v", got)
	}
}

// A start, stop or restart limited to services names them in its row and its
// fields; one for the whole stack does not.
func TestActivityNamesTheServicesOfAPerServiceAction(t *testing.T) {
	scoped := hosttest.Record("local", "restart", "succeeded", "workspace", "", time.Hour, "")
	req, err := protojson.Marshal(&agentapi.DeployRequest{Action: agentapi.DeployAction_DEPLOY_ACTION_RESTART, Stack: "demo", Services: []string{"web", "db"}})
	if err != nil {
		t.Fatal(err)
	}
	scoped.Request = req
	whole := hosttest.Record("local", "restart", "succeeded", "workspace", "", time.Hour, "")
	got := deployRecords([]*hostdeploy.Record{scoped, whole}, func(string) string { return "this machine" }, time.Now(), time.Minute)
	if len(got) != 2 {
		t.Fatalf("%d records", len(got))
	}
	byID := map[string]activityRecord{}
	for _, r := range got {
		byID[r.ID] = r
	}
	s := byID[hashID("d", scoped.Host+"\x00"+scoped.Stack+"\x00"+scoped.RequestID)]
	w := byID[hashID("d", whole.Host+"\x00"+whole.Stack+"\x00"+whole.RequestID)]
	if s.Action != "restart (web, db)" || w.Action != "restart" {
		t.Fatalf("actions %q, %q", s.Action, w.Action)
	}
	var field string
	for _, f := range s.Fields {
		if f.Label == "Services" {
			field = f.Value
		}
	}
	if field != "web, db" {
		t.Fatalf("fields %+v", s.Fields)
	}
}
