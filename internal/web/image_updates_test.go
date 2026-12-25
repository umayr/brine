package web

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/updates"
	"github.com/umayr/brine/internal/webhooks"
)

func (d *deployHost) CheckImageUpdate(_ context.Context, r *agentapi.CheckImageUpdateRequest, _ ...grpc.CallOption) (*agentapi.CheckImageUpdateResponse, error) {
	d.checked = append(d.checked, r.GetService()+" "+r.GetReference())
	if d.checkErr != nil {
		return nil, d.checkErr
	}
	// What is asked just before a rule's update.
	if r.GetKnownDigest() != "" && !d.moved[r.GetReference()] && d.moved != nil {
		return &agentapi.CheckImageUpdateResponse{State: agentapi.UpdateState_UPDATE_STATE_UNCHANGED, Digest: r.GetKnownDigest(), ImageId: r.GetKnownImageId()}, nil
	}
	if d.updateState != 0 {
		return &agentapi.CheckImageUpdateResponse{State: d.updateState, Digest: "sha256:newer", ImageId: "sha256:run"}, nil
	}
	if r.GetService() == "db" {
		return &agentapi.CheckImageUpdateResponse{State: agentapi.UpdateState_UPDATE_STATE_CANNOT_TELL, Reason: agentapi.UpdateReason_UPDATE_REASON_LOGIN_REQUIRED}, nil
	}
	return &agentapi.CheckImageUpdateResponse{State: agentapi.UpdateState_UPDATE_STATE_AVAILABLE, Digest: "sha256:newer", ImageId: "sha256:run"}, nil
}

// deployOnce deploys the rig's stack, so that there is something to check.
func deployOnce(t *testing.T, r *deployRig) *updates.Checker {
	t.Helper()
	r.host.checksFile = filepath.Join(t.TempDir(), "checks.json")
	checker := r.handler.EnableImageUpdates(r.host.checksFile)
	review := r.post("/web/stacks/web/host/plan", nil).Body.String()
	if w := r.post("/web/stacks/web/host/apply", map[string][]string{"request": {requestID(t, review)}, "take_over": {"on"}}); w.Code != 200 || r.host.applies != 1 {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	return checker
}

func TestImageUpdatesAreShownAndCheckedNow(t *testing.T) {
	for _, target := range []string{"paired", "local"} {
		t.Run(target, func(t *testing.T) {
			r, records := updateRig(t, target, unchanged())
			page := func() string { return r.do("GET", "/stacks/web", r.session, nil).Body.String() }
			r.handler.EnableImageUpdates(filepath.Join(t.TempDir(), "checks.json"))
			if strings.Contains(page(), `id="stack-updates"`) {
				t.Fatal("a stack never deployed has nothing to say")
			}
			deployOnce(t, r)
			r.handler.EnableMetrics(hostdeploy.NewStore(records))
			if out := page(); !strings.Contains(out, "Updates: not known, not checked since the last deploy") {
				t.Fatalf("no reason: %s", out)
			}

			// An older agent: not known, never up to date.
			out := r.post("/web/stacks/web/updates", nil).Body.String()
			if !strings.Contains(out, "Updates: not known<") || !strings.Contains(out, "older") || strings.Contains(out, "No newer images") || len(r.host.checked) != 0 {
				t.Fatalf("older agent: %s", out)
			}

			r.host.features = []agentapi.Feature{agentapi.Feature_FEATURE_IMAGE_UPDATES}
			out = r.post("/web/stacks/web/updates", nil).Body.String()
			for _, want := range []string{"update available", "web", "db: cannot tell, the registry needs a login", "checked "} {
				if !strings.Contains(out, want) {
					t.Fatalf("missing %q: %s", want, out)
				}
			}
			if !strings.Contains(page(), "update available") {
				t.Fatal("the page does not say it")
			}
			if list := r.do("GET", "/web/stacks", r.session, nil).Body.String(); !strings.Contains(list, "data-stack-update") {
				t.Fatalf("list: %s", list)
			}
			var answer struct {
				Known    bool
				Services []map[string]any
			}
			w := r.do("GET", "/api/stacks/web/updates", hostsBearer(), nil)
			if json.Unmarshal(w.Body.Bytes(), &answer) != nil || !answer.Known || len(answer.Services) != 2 || strings.Contains(w.Body.String(), "sha256:run") {
				t.Fatalf("api: %d %s", w.Code, w.Body)
			}
			if w := r.do("POST", "/api/stacks/web/updates", hostsBearer(), nil); w.Code != 200 || len(r.host.checked) != 4 {
				t.Fatalf("api check: %d %s", w.Code, w.Body)
			}
			metrics := string(r.handler.collectMetrics("v1", time.Now()))
			if !strings.Contains(metrics, `stack="web",service="web",state="available"} 1`) || !strings.Contains(metrics, "brine_stack_update_check_timestamp_seconds{") {
				t.Fatalf("metrics: %s", metrics)
			}
		})
	}
}

// An update applies with pull policy never, which is not the recipe's: after
// one, only what the recipe itself keeps is left unchecked.
func TestAnUpdateDoesNotSwitchTheChecksOff(t *testing.T) {
	at := time.Now()
	record := func(action hostdeploy.Action, pull agentapi.PullPolicy, age time.Duration, images ...*agentapi.PlannedImage) *hostdeploy.Record {
		request, err := protojson.Marshal(&agentapi.DeployRequest{Pull: pull})
		if err != nil {
			t.Fatal(err)
		}
		plan, err := protojson.Marshal(&agentapi.DeployPlan{Images: &agentapi.PlanImages{Items: images}})
		if err != nil {
			t.Fatal(err)
		}
		sent := at.Add(-age)
		return &hostdeploy.Record{Action: action, Host: "local", RequestID: string(action), State: hostdeploy.StateRecorded, Outcome: hostdeploy.OutcomeSucceeded, SentAt: &sent, Request: request, Plan: plan}
	}
	kept := planImage(dbImage, "db")
	kept.Pull = "never"
	overridden := []*agentapi.PlannedImage{planImage(webImage, "web"), planImage(dbImage, "db")}
	for _, i := range overridden {
		i.Pull = "never"
	}
	d := deployedImages([]*hostdeploy.Record{
		record("up", agentapi.PullPolicy_PULL_POLICY_UNSPECIFIED, time.Hour, planImage(webImage, "web"), kept),
		record("update", agentapi.PullPolicy_PULL_POLICY_NEVER, time.Minute, overridden...),
	}, "local")
	if len(d.Images) != 2 || !d.Images[0].Never || d.Images[1].Never || !strings.HasPrefix(d.ID, "update ") {
		t.Fatalf("%+v", d)
	}
}

// A stack that is down was not compared with anything.
func TestAStackWithNothingRunningIsNotUpToDate(t *testing.T) {
	r, _ := updateRig(t, "paired", unchanged())
	deployOnce(t, r)
	r.host.features = []agentapi.Feature{agentapi.Feature_FEATURE_IMAGE_UPDATES}
	r.host.updateState = agentapi.UpdateState_UPDATE_STATE_NOT_RUNNING
	out := r.post("/web/stacks/web/updates", nil).Body.String()
	if !strings.Contains(out, "nothing running to check") || strings.Contains(out, "No newer images") {
		t.Fatal(out)
	}
}

func TestImageUpdatesRefuseWithoutTheOwner(t *testing.T) {
	r, _ := updateRig(t, "paired", unchanged())
	checker := deployOnce(t, r)
	r.host.features = []agentapi.Feature{agentapi.Feature_FEATURE_IMAGE_UPDATES}
	cookie := map[string]string{"Cookie": r.session["Cookie"]}
	wrong := map[string]string{"Cookie": r.session["Cookie"], "X-CSRF-Token": "nope"}
	for _, path := range []string{"/web/stacks/web/updates", "/api/stacks/web/updates", "/settings/updates/checks"} {
		for name, header := range map[string]map[string]string{"nobody": nil, "no csrf": cookie, "wrong csrf": wrong} {
			if w := r.do("POST", path, header, nil); w.Code == 200 || w.Code == 204 {
				t.Fatalf("%s %s: %d", name, path, w.Code)
			}
		}
	}
	if w := r.do("GET", "/api/stacks/web/updates", nil, nil); w.Code == 200 {
		t.Fatal(w.Code)
	}
	if w := r.do("POST", "/settings/updates/checks", hostsBearer(), nil); w.Code != 403 {
		t.Fatal("the token changes the setting", w.Code)
	}
	if w := r.post("/web/stacks/nosuch/updates", nil); w.Code != 404 {
		t.Fatal(w.Code)
	}
	if len(r.host.checked) != 0 || !checker.Enabled() {
		t.Fatal("a refused request did something", r.host.checked)
	}
	if w := r.post("/settings/updates/checks", nil); w.Code != 204 || checker.Enabled() {
		t.Fatal("off", w.Code)
	}
	body := r.do("GET", "/settings/updates", r.session, nil).Body.String()
	if !strings.Contains(body, `id="image-updates"`) || strings.Contains(body, `aria-describedby="image-updates-desc" checked`) {
		t.Fatal(body)
	}
	if w := r.post("/settings/updates/checks", map[string][]string{"enabled": {"on"}}); w.Code != 204 || !checker.Enabled() {
		t.Fatal("on", w.Code)
	}
}

func TestAnUpdateIsAnEventOncePerDigest(t *testing.T) {
	r, _ := updateRig(t, "paired", unchanged())
	svc, err := webhooks.Open(webhooks.Config{Directory: t.TempDir() + "/hooks", EncryptionKey: bytes.Repeat([]byte("k"), 32)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	endpoint, _, err := svc.SaveEndpoint(context.Background(), webhooks.Endpoint{Name: "a", URL: "https://example.com/h", Events: []string{"image.update_available"}, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	r.handler.EnableWebhooks(svc, nil)
	deployOnce(t, r)
	r.handler.PublishUpdates()
	r.host.features = []agentapi.Feature{agentapi.Feature_FEATURE_IMAGE_UPDATES}
	r.post("/web/stacks/web/updates", nil)
	// Forgetting what was told of must still not repeat the event.
	r.handler.EnableImageUpdates(filepath.Join(t.TempDir(), "checks.json"))
	r.handler.PublishUpdates()
	r.post("/web/stacks/web/updates", nil)
	sent, err := svc.Deliveries(context.Background(), endpoint.ID)
	if err != nil || len(sent) != 1 || sent[0].Event.Stack.Name != "web" {
		t.Fatalf("%v %+v", err, sent)
	}
}

// What the minute between checks costs with the real stores: 50 deployed stacks.
func BenchmarkIdleUpdatePass50(b *testing.B) {
	st, err := store.NewFSStore(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	records := hostdeploy.NewStore(b.TempDir())
	plan, _ := protojson.Marshal(&agentapi.DeployPlan{Images: &agentapi.PlanImages{Items: []*agentapi.PlannedImage{planImage("nginx:alpine", "web")}}})
	h := &Handler{store: st, hostDeploy: hostdeploy.New(&deployDir{host: &deployHost{}}, records, nil)}
	for i := range 50 {
		name := "s" + strconv.Itoa(i)
		if _, err := st.Create(name, "amends \"x\"\n"); err != nil {
			b.Fatal(err)
		}
		for range 20 {
			id, _ := hostdeploy.NewRequestID()
			if err := records.Save(&hostdeploy.Record{RequestID: id, Stack: name, Host: hostdeploy.LocalHost, State: hostdeploy.StateRecorded, Outcome: hostdeploy.OutcomeSucceeded, CreatedAt: time.Now(), Plan: plan}); err != nil {
				b.Fatal(err)
			}
		}
	}
	checker := h.EnableImageUpdates(filepath.Join(b.TempDir(), "checks.json"))
	source := updateSource{h}
	stacks, _ := source.Stacks()
	// The first round reads every record; then the folders are old enough to keep.
	time.Sleep(2100 * time.Millisecond)
	for _, s := range stacks {
		if err := checker.Check(context.Background(), s); err != nil {
			b.Fatal(err)
		}
	}
	for b.Loop() {
		checker.Pass(context.Background())
	}
}
