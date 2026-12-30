package server

import (
	"encoding/json"
	"io/fs"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/testutil"
)

// The answer of a deploy whose job failed ends with the last lines it wrote,
// which Brine reads from the host for that answer and keeps nowhere.
func TestAPIFailedJobCarriesItsOutput(t *testing.T) {
	t.Parallel()
	s, d, host, tr := hostAutomationRig(t)
	host.outcome, host.reason = "failed", "job_failed"
	seed := &agentapi.DeployResource{Kind: "job", Name: "seed"}
	host.resources = []*agentapi.ResourceResult{{Verb: "run", State: "failed", Reason: "job_failed", Detail: "job seed exited with 3", Resource: seed}}
	host.steps = []*agentapi.DeployStep{hosttest.FailedStep("job", "job", "seed", 3)}
	host.failed = []*agentapi.FailedOutput{{Resource: seed, Lines: []string{"starting", "no such table"}}}
	r := httptest.NewRequest("POST", "/api/stacks/h1/example/up", nil)
	out := hostStacks{s}.RunUp(r, "example", "owner", false, false)
	want := []string{
		"job seed failed: job seed exited with 3",
		"job seed | starting",
		"job seed | no such table",
	}
	if out.Outcome != "failure" || strings.Join(out.Output, "\n") != strings.Join(want, "\n") {
		t.Fatalf("answer: %+v", out)
	}

	// What it wrote is asked for by who reads it: a webhook's run does not.
	reads := host.outputReads
	ran := run(d, tr, "one")
	if told, err := json.Marshal(ran); err != nil || strings.Contains(string(told), "no such table") || host.outputReads != reads {
		t.Fatalf("webhook: %s %v, %d reads", told, err, host.outputReads-reads)
	}
	// Nor is it in anything Brine keeps: records, runs, the audit log.
	testutil.OK(t, filepath.WalkDir(s.Config.DataDir, func(path string, e fs.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(path)
		if strings.Contains(string(data), "no such table") {
			t.Errorf("%s holds the output", path)
		}
		return err
	}))
	if len(records(t, s)) == 0 {
		t.Fatal("no record was kept")
	}

	// A host that restarted since no longer has it, which is said.
	host.failed = nil
	out = hostStacks{s}.RunUp(r, "example", "owner", false, false)
	if strings.Join(out.Output, "\n") != "job seed failed: job seed exited with 3\njob seed: its output could not be read" {
		t.Fatalf("without output: %+v", out)
	}
}
