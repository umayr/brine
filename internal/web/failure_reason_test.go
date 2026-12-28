package web

import (
	"regexp"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
)

var briefLine = regexp.MustCompile(`<small class="stack-record-brief" data-host-brief>([^<]*)</small>`)

// withoutBrief is page without the copy of the reason on a record's line, which
// is hidden while the line is open.
func withoutBrief(page string) string { return briefLine.ReplaceAllString(page, "") }

// A failed deploy's line says the main reason before it is opened. It is taken
// from what the line opens to, so no account reads more than before.
func TestAFailedDeployShowsItsMainReason(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		outcome hostdeploy.Outcome
		reason  string
		detail  string
		steps   []*agentapi.DeployStep
		checks  []*agentapi.PlanCheck
		want    string
	}{
		"a container that ended": {outcome: hostdeploy.OutcomeFailed, reason: "exited", detail: "something long",
			steps: []*agentapi.DeployStep{hosttest.FailedStep("waiting", "container", "web-app", 3)}, want: "Web-app ended with exit code 3."},
		"the host's first sentence": {outcome: hostdeploy.OutcomeFailed, reason: "engine_error", detail: "the port 80 is taken. Free it, then plan again", want: "The port 80 is taken."},
		"a failed check": {outcome: hostdeploy.OutcomeDeclined, reason: "check_failed",
			checks: []*agentapi.PlanCheck{{Status: "fail", Resource: &agentapi.DeployResource{Kind: "port", Name: "80"}, Detail: "already in use", Remedy: "free it"}},
			want:   "Port 80: already in use"},
		"no reason":   {outcome: hostdeploy.OutcomeFailed},
		"it worked":   {outcome: hostdeploy.OutcomeSucceeded},
		"not known":   {outcome: hostdeploy.OutcomeUnknown, detail: "the engine went away"},
		"was refused": {outcome: hostdeploy.OutcomeDeclined, want: "The host refused the request before changing anything."},
	} {
		t.Run(name, func(t *testing.T) {
			r, _ := newLocalDeployRig(t)
			r.host.Outcome, r.host.Reason, r.host.Detail, r.host.Did, r.host.ResultChecks = tc.outcome, tc.reason, tc.detail, tc.steps, tc.checks
			r.apply(t, r.plan(nil))
			line := deployLine(t, r.page("/stacks/local/web"))
			got := ""
			if m := briefLine.FindStringSubmatch(line); m != nil {
				got = m[1]
			}
			if got != tc.want {
				t.Fatalf("%q, want %q: %s", got, tc.want, line)
			}
			said := tc.want
			if len(tc.checks) > 0 {
				said = tc.checks[0].Detail
			}
			if !strings.Contains(withoutBrief(line), said) {
				t.Errorf("only the line says %q: %s", said, line)
			}
		})
	}
}
