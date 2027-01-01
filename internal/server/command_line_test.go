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
	"github.com/umayr/brine/internal/testutil"
)

// brinectl against a real Brine, with a limited token.
func TestBrinectlWithALimitedToken(t *testing.T) {
	t.Parallel()
	rig := newLimitedRig(t)
	rig.host.outcome, rig.host.images = "succeeded", &agentapi.PlanImages{}
	srv := httptest.NewServer(rig.s.router)
	defer srv.Close()
	reads, deploys := rig.limited("r", auth.RightRead, "app"), rig.limited("d", auth.RightDeploy, "app")
	brine := func(token string, want int, args ...string) string {
		t.Helper()
		var out bytes.Buffer
		env := map[string]string{"BRINE_URL": srv.URL, "BRINE_TOKEN": token}
		if code := cli.Run(t.Context(), args, cli.Env{Getenv: func(k string) string { return env[k] }, Version: "test", Dir: t.TempDir(), Out: &out, Err: &out}); code != want {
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

	if out := brine(reads, 0, "stacks"); !strings.Contains(out, "local/app ") || strings.Contains(out, "other") {
		t.Error(out)
	}
	brine(reads, 0, "routines")
	has(brine(reads, 0, "status", "local/app"), "Last request: none")
	for _, args := range [][]string{{"plan", "local/app"}, {"restart", "local/app"}, {"update", "local/app"}, {"status", "local/other"}, {"status", "local/absent"}, {"logs", "local/other"}} {
		brine(reads, 3, args...)
	}
	if rig.host.appliesNow() != 0 {
		t.Fatal("something was sent")
	}

	rig.host.existing = nil
	var plan struct {
		RequestID string `json:"request_id"`
	}
	testutil.OK(t, json.Unmarshal([]byte(brine(deploys, 0, "plan", "local/app", "--json")), &plan))
	brine(deploys, 0, "plan", "local/app")
	has(brine(deploys, 3, "apply", "local/app", plan.RequestID), "review_replaced")
	testutil.OK(t, json.Unmarshal([]byte(brine(deploys, 0, "plan", "local/app", "--json")), &plan))
	has(brine(deploys, 0, "apply", "local/app", plan.RequestID), "local/app: apply succeeded")
	brine(deploys, 3, "apply", "local/app", plan.RequestID)
	has(brine(deploys, 0, "update", "local/app"), "local/app: update succeeded")
	has(brine(deploys, 0, "restart", "local/app"), "local/app: restart succeeded")
	if sent := rig.host.appliesNow(); sent != 3 {
		t.Error("sent", sent)
	}
	has(brine(reads, 0, "status", "local/app"), "Last request: restart", "Succeeded", "token:d")
	rig.host.verb = "none"
	brine(deploys, 5, "plan", "local/app")
}
