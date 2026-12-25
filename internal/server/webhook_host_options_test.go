package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/webhooks"
)

// countingHost answers Describe with stop listed, or, when slow, not before
// the caller gives up.
type countingHost struct {
	agentapi.HostServiceClient
	slow      bool
	describes atomic.Int32
}

func (h *countingHost) Describe(ctx context.Context, _ *agentapi.DescribeRequest, _ ...grpc.CallOption) (*agentapi.DescribeResponse, error) {
	h.describes.Add(1)
	if h.slow {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return &agentapi.DescribeResponse{Engine: &agentapi.EngineInfo{Id: "docker:one"}, Deploy: &agentapi.DeployInfo{Api: hostdeploy.DeployAPI, Actions: []string{"up", "stop", "down"}}}, nil
}

type countingDir map[string]*countingHost

func (d countingDir) List() []hosts.Host {
	out := []hosts.Host{}
	for id := range d {
		out = append(out, hosts.Host{ID: id, Name: id, Connected: true})
	}
	return out
}
func (d countingDir) Get(id string) (hosts.Host, bool) {
	_, ok := d[id]
	return hosts.Host{ID: id, Name: id, Connected: true}, ok
}
func (d countingDir) Client(id string) (agentapi.HostServiceClient, error) {
	if h, ok := d[id]; ok {
		return h, nil
	}
	return nil, errors.New("no such host")
}

// Many stacks on a few hosts, one of them slow: each host is asked once, the
// hosts at the same time, so the list is not cut short by the slow host's
// stacks and every other host's stacks keep stop.
func TestWebhookOptionsAskEachHostOnce(t *testing.T) {
	s, st, _, _ := dispatcherServer(t)
	lab, err := hosttest.NewLab(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lab.Close)
	dir := countingDir{"slow": {slow: true}, "fast1": {}, "fast2": {}}
	s = remake(t, s, pairedWith(dir, lab.Manager()))
	// The slow host's stacks sort first, where they used to use up the budget.
	const perHost = 10
	for _, host := range []string{"slow", "fast1", "fast2"} {
		for i := range perHost {
			name := fmt.Sprintf("%s-%02d", host, i)
			if _, err := st.Create(name, "config { engine = \"docker\" }\n"); err != nil {
				t.Fatal(err)
			}
			if err := st.SetHost(name, host); err != nil {
				t.Fatal(err)
			}
		}
	}
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })
	d := s.webhookDispatcher.(*webhookDispatcher)
	// The page's budget.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	opts, err := d.WebhookOptions(ctx)
	elapsed := time.Since(start)
	if !errors.Is(err, webhooks.ErrPartialInventory) {
		t.Fatalf("a host that did not answer leaves the list complete: %v", err)
	}
	if elapsed > hostAskTimeout+time.Second {
		t.Fatalf("hosts were not asked at the same time: %s", elapsed)
	}
	for id, h := range dir {
		if n := h.describes.Load(); n != 1 {
			t.Errorf("host %s asked %d times, want once", id, n)
		}
	}
	got := map[string]string{}
	for _, o := range opts {
		if o.TargetID != d.localTargetID() {
			got[o.StackName] = strings.Join(o.Actions, ",")
		}
	}
	if len(got) != 3*perHost {
		t.Fatalf("offered %d host stacks, want %d: %v", len(got), 3*perHost, got)
	}
	for name, actions := range got {
		want := "plan,deploy,update,stop"
		if strings.HasPrefix(name, "slow-") {
			want = "plan,deploy,update"
		}
		if actions != want {
			t.Errorf("%s offers %s, want %s", name, actions, want)
		}
	}
	// Host stacks are not put through the local checks, which refuse and log each one.
	if strings.Contains(logs.String(), "refused") {
		t.Errorf("the options list logged refusals:\n%s", logs.String())
	}
}
