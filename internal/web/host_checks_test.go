package web

import (
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
)

// A failed check disables the deploy, failures come first, an unknown result
// only warns, and a host that reports none is never said to have passed.
func TestPreflightChecksInTheReview(t *testing.T) {
	check := func(status, name string) *agentapi.PlanCheck {
		return &agentapi.PlanCheck{Id: "port.available", Status: status, Resource: &agentapi.DeployResource{Kind: "port", Name: name, Service: "web"}, Detail: "detail " + name, Remedy: "remedy " + name}
	}
	for _, target := range bothTargets {
		t.Run(target, func(t *testing.T) {
			r := rollbackRig(t, target)
			out := r.plan(nil)
			if !strings.Contains(out, "data-host-not-checked") || strings.Contains(out, "data-host-checks-passed") || strings.Contains(out, "A preflight check failed") {
				t.Fatalf("unreported: %s", out)
			}

			r.host.Checks = &agentapi.PlanChecks{Items: []*agentapi.PlanCheck{check("pass", "81"), check("unknown", "82"), check("fail", "83")}}
			out = r.plan(nil)
			failed, unknown := strings.Index(out, "detail 83"), strings.Index(out, "detail 82")
			if failed < 0 || unknown < failed || !strings.Contains(out, "To fix: remedy 83") || !strings.Contains(out, `disabled title="A preflight check failed"`) || strings.Contains(out, "data-host-not-checked") {
				t.Fatalf("failed: %s", out)
			}

			r.host.Checks = &agentapi.PlanChecks{Items: []*agentapi.PlanCheck{check("unknown", "82")}}
			if out = r.plan(nil); !strings.Contains(out, "detail 82") || !strings.Contains(out, "data-host-apply-button") || strings.Contains(out, "A preflight check failed") {
				t.Fatalf("unknown: %s", out)
			}

			// Only a check Dill could not make for want of seeing waits behind Show;
			// an unknown that warns stays in view.
			unseen, warns := check("unknown", "84"), check("unknown", "85")
			unseen.Remedy, unseen.Detail = "", "no container publishes it; Dill cannot see other processes of the engine's host"
			warns.Remedy, warns.Detail = "", "also published by service db; both cannot hold it at once"
			r.host.Checks = &agentapi.PlanChecks{Items: []*agentapi.PlanCheck{unseen, warns}}
			out = r.plan(nil)
			hidden := strings.Index(out, `id="host-unchecked-`)
			if hidden < 0 || strings.Index(out, "both cannot hold it") > hidden || strings.Index(out, "no container publishes it") < hidden || !strings.Contains(out, "<b>1 check</b> <span>could not be made from here</span>") {
				t.Fatalf("folded: %s", out)
			}

			// A folder that will be made empty, as a mistyped path is, is on the
			// review without a click, and neither blocks nor asks.
			empty := check("unknown", "/srv/dta")
			empty.Id = "bind.source"
			empty.Detail = "neither the project nor the engine's host has it; Dill makes an empty folder there"
			empty.Remedy = "check the path if it should not be a new, empty folder"
			r.host.Checks = &agentapi.PlanChecks{Items: []*agentapi.PlanCheck{empty, check("pass", "81")}}
			out = r.plan(nil)
			shown, folded := strings.Index(out, "Dill makes an empty folder there"), strings.Index(out, "data-host-checks-passed")
			if shown < 0 || folded >= 0 && folded < shown || !strings.Contains(out, "check the path if it should not be") || !strings.Contains(out, "data-host-apply-button") || strings.Contains(out, "data-host-apply-button disabled") || strings.Contains(out, `name="confirm"`) || strings.Contains(out, "required") {
				t.Fatalf("empty folder: %s", out)
			}

			// Another service writing the volume warns and leaves the choice.
			shared := check("unknown", "old_data")
			shared.Id = "data.in-use"
			r.host.Checks = &agentapi.PlanChecks{Items: []*agentapi.PlanCheck{shared}}
			if out = r.plan(nil); !strings.Contains(out, `ui-word-wrong">warning<`) || !strings.Contains(out, "data-host-apply-button") || strings.Contains(out, "data-host-apply-button disabled") {
				t.Fatalf("shared data: %s", out)
			}

			// A data folder not seen from here reads calmly and asks nothing.
			folder := check("unknown", "82")
			folder.Id = "bind.source"
			r.host.Checks = &agentapi.PlanChecks{Items: []*agentapi.PlanCheck{folder}}
			if out = r.plan(nil); !strings.Contains(out, `ui-word-unknown">not checked<`) || !strings.Contains(out, "data-host-apply-button") || strings.Contains(out, `name="confirm"`) {
				t.Fatalf("data folder: %s", out)
			}
		})
	}
}

// A job run's failed check, as of a data folder the engine does not see, is
// shown and disables it.
func TestFailedCheckOfAJobRun(t *testing.T) {
	r := rollbackRig(t, "local")
	r.host.Actions = []string{"up", "job"}
	r.host.Checks = &agentapi.PlanChecks{Items: []*agentapi.PlanCheck{{Id: "bind.source", Status: "fail", Resource: &agentapi.DeployResource{Kind: "bind", Name: "/data"}, Detail: "the engine does not see it"}}}
	out := r.plan(url.Values{"action": {"job"}, "job": {"seed"}})
	if !strings.Contains(out, "the engine does not see it") || !strings.Contains(out, "This cannot be run.") || !strings.Contains(out, `disabled title="A preflight check failed"`) {
		t.Fatalf("job review: %s", out)
	}
}
