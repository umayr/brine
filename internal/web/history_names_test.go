package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/testutil"
)

// An unknown outcome that was acknowledged is named until something later
// succeeds. One that is still unresolved stays.
func TestLastAttemptUnknownOutcome(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		acknowledged, later, named bool
	}{
		"acknowledged":                    {true, false, true},
		"acknowledged, then a success":    {true, true, false},
		"unresolved, something succeeded": {false, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newDeployRig(t)
			r.record(t, "a", 0, "h1", "up", "unknown", nil)
			recs, err := r.svc.Store.List("web")
			if err != nil || len(recs) != 1 {
				t.Fatal(recs, err)
			}
			recs[0].Acknowledged = c.acknowledged
			testutil.OK(t, r.svc.Store.Save(recs[0]))
			if c.later {
				r.record(t, "b", -time.Minute, "h1", "up", "succeeded", nil)
			}
			if got := r.handler.stacks.lastHostAttempt(context.Background(), "web", "h1"); (got != nil) != c.named {
				t.Fatalf("named: %+v", got)
			}
		})
	}
}

// History names Start fresh by its own name, not as data used as it is.
func TestStartFreshHasItsOwnName(t *testing.T) {
	t.Parallel()
	for want, skipped := range map[string][]string{
		"Start fresh":                       {"db", "web"},
		"Use data as it is":                 nil,
		"Start fresh and use data as it is": {"web"},
	} {
		raw, err := protojson.Marshal(&agentapi.DeployRequest{AcceptData: []string{"db", "web"}, SkipSnapshots: skipped})
		if err != nil {
			t.Fatal(err)
		}
		rec := &hostdeploy.Record{Stack: "web", StackID: "web", Host: "h1", State: hostdeploy.StateRecorded, Outcome: "succeeded", Request: raw}
		if got := newDeployRig(t).handler.deploys.recordView(rec, nil).Words; got != "Deployed, "+strings.ToLower(want) {
			t.Errorf("history: %q, want %q", got, want)
		}
		rows := deployRecords([]*hostdeploy.Record{rec}, func(string) string { return "edge" }, recordHref, time.Now(), time.Hour)
		if len(rows) != 1 || rows[0].Action != strings.ToLower(want) {
			t.Errorf("activity: %+v, want %q", rows, want)
		}
	}
}

// An image ID reads the same whether or not the engine writes "sha256:".
func TestShortImageIsOneFormat(t *testing.T) {
	t.Parallel()
	const digest = "b7c873bd97bdc9046fc0000000000000000000000000000000000000000000ab"
	for _, id := range []string{digest, "sha256:" + digest} {
		if got := shortImage(id); got != "b7c873bd97bd" {
			t.Errorf("%s: %s", id, got)
		}
	}
}
