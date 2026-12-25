//go:build linux || darwin

package server

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/cli"
)

// The command line against a real Brine, with a limited token.
func TestTheCommandLineWithALimitedToken(t *testing.T) {
	rig := newLimitedRig(t)
	rig.host.actions, rig.host.outcome, rig.host.images = []string{"up", "pull", "recover", "restart", "stop", "start"}, "succeeded", &agentapi.PlanImages{}
	srv := httptest.NewServer(rig.s.router)
	defer srv.Close()
	reads, deploys := rig.limited("r", auth.RightRead, "app"), rig.limited("d", auth.RightDeploy, "app")
	brine := func(token string, want int, args ...string) string {
		t.Helper()
		var out bytes.Buffer
		env := map[string]string{"BRINE_URL": srv.URL, "BRINE_TOKEN": token}
		if code := cli.Run(t.Context(), args, cli.Env{Getenv: func(k string) string { return env[k] }, Version: "test", Out: &out, Err: &out}); code != want {
			t.Fatalf("%v: %d, want %d: %s", args, code, want, &out)
		}
		return out.String()
	}
	has := func(out string, words ...string) {
		t.Helper()
		for _, want := range words {
			if !strings.Contains(out, want) {
				t.Errorf("no %q in: %s", want, out)
			}
		}
	}

	if out := brine(reads, 0, "stacks"); !strings.Contains(out, "app ") || strings.Contains(out, "other") {
		t.Error(out)
	}
	brine(reads, 0, "runs")
	has(brine(reads, 0, "status", "app"), "Last request: none")
	for _, args := range [][]string{{"plan", "app"}, {"restart", "app"}, {"update", "app"}, {"status", "other"}, {"status", "absent"}, {"logs", "other"}} {
		brine(reads, 3, args...)
	}
	if rig.host.appliesNow() != 0 {
		t.Fatal("something was sent")
	}

	rig.host.existing = nil
	var plan struct {
		RequestID string `json:"request_id"`
	}
	if err := json.Unmarshal([]byte(brine(deploys, 0, "plan", "app", "--json")), &plan); err != nil {
		t.Fatal(err)
	}
	brine(deploys, 0, "plan", "app")
	has(brine(deploys, 3, "apply", "app", plan.RequestID), "review_replaced")
	if err := json.Unmarshal([]byte(brine(deploys, 0, "plan", "app", "--json")), &plan); err != nil {
		t.Fatal(err)
	}
	has(brine(deploys, 0, "apply", "app", plan.RequestID), "app: apply done")
	brine(deploys, 3, "apply", "app", plan.RequestID)
	has(brine(deploys, 0, "update", "app"), "app: update done")
	has(brine(deploys, 0, "restart", "app"), "app: restart done")
	if sent := rig.host.appliesNow(); sent != 3 {
		t.Error("sent", sent)
	}
	has(brine(reads, 0, "status", "app"), "Last request: restart", "success", "token:d")
	rig.host.verb = "none"
	brine(deploys, 5, "plan", "app")
}
