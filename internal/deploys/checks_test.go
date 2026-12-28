package deploys

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// An update applies with pull policy never, which is not the recipe's: after
// one, only what the recipe itself keeps is left unchecked.
func TestAnUpdateDoesNotSwitchTheChecksOff(t *testing.T) {
	t.Parallel()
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
	kept := hosttest.PlannedImage(hosttest.DBImage, "db")
	kept.Pull = "never"
	overridden := []*agentapi.PlannedImage{hosttest.PlannedImage(hosttest.WebImage, "web"), hosttest.PlannedImage(hosttest.DBImage, "db")}
	for _, i := range overridden {
		i.Pull = "never"
	}
	d := deployedImages([]*hostdeploy.Record{
		record("up", agentapi.PullPolicy_PULL_POLICY_UNSPECIFIED, time.Hour, hosttest.PlannedImage(hosttest.WebImage, "web"), kept),
		record("update", agentapi.PullPolicy_PULL_POLICY_NEVER, time.Minute, overridden...),
	}, "local")
	if len(d.Images) != 2 || !d.Images[0].Never || d.Images[1].Never || !strings.HasPrefix(d.ID, "update ") {
		t.Fatalf("%+v", d)
	}

	// Going back pulls nothing, which is not what the recipe says of web; db's
	// recipe does say it.
	back := record("up", agentapi.PullPolicy_PULL_POLICY_UNSPECIFIED, time.Second, overridden...)
	back.RequestID, back.GoBack = "back", "up"
	d = deployedImages([]*hostdeploy.Record{
		record("up", agentapi.PullPolicy_PULL_POLICY_UNSPECIFIED, time.Hour, hosttest.PlannedImage(hosttest.WebImage, "web"), kept), back,
	}, "local")
	for _, image := range d.Images {
		if !image.Never || image.Earlier != (image.Service == "web") {
			t.Fatalf("after going back: %+v", d.Images)
		}
	}
}

// What the minute between checks costs with the real stores: 50 deployed stacks.
func BenchmarkIdleUpdatePass50(b *testing.B) {
	st, err := testutil.NewFSStore(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	records := hostdeploy.NewStore(b.TempDir())
	plan, _ := protojson.Marshal(&agentapi.DeployPlan{Images: &agentapi.PlanImages{Items: []*agentapi.PlannedImage{hosttest.PlannedImage("nginx:alpine", "web")}}})
	s, err := New(Deps{Stacks: st, Requests: hosttest.Requests(nil, records), Hosts: &Hosts{}, Dill: dill.New(), Git: git.New(), Checks: filepath.Join(b.TempDir(), "checks.json")})
	if err != nil {
		b.Fatal(err)
	}
	for i := range 50 {
		name := "s" + strconv.Itoa(i)
		if _, err := st.Create(name, "amends \"x\"\n"); err != nil {
			b.Fatal(err)
		}
		for range 20 {
			id := hostdeploy.NewRequestID()
			if err := records.Save(&hostdeploy.Record{RequestID: id, Stack: name, StackID: store.StackID(name), Host: hostdeploy.LocalHost, State: hostdeploy.StateRecorded, Outcome: hostdeploy.OutcomeSucceeded, CreatedAt: time.Now(), Plan: plan}); err != nil {
				b.Fatal(err)
			}
		}
	}
	stacks, _ := checkSource{s}.Stacks()
	// The first round reads every record; then the folders are old enough to keep.
	time.Sleep(2100 * time.Millisecond)
	for _, stack := range stacks {
		if err := s.updates.Check(context.Background(), stack); err != nil {
			b.Fatal(err)
		}
	}
	for b.Loop() {
		s.updates.Pass(context.Background())
	}
}
