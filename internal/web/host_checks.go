package web

import (
	"cmp"
	"slices"
	"strings"

	"github.com/umayr/brine/internal/agentapi"
)

// Preflight checks are Dill's. A failed one stops the deploy, here by disabling
// it and at apply by Dill declining; an unknown one only warns. A plan from an
// agent that does not report checks says they were not looked at, never that
// they passed.

type hostCheck struct {
	// Status is Dill's word, and Tone and Label how the page shows it.
	Status, Tone, Label string
	// Mark is the ui/mark kind: nothing that was not passed looks fine.
	Mark                string
	Kind, Name, Service string
	Detail, Remedy      string
	ID                  string
}

// hostChecks splits a plan's checks into those to show and those that passed,
// failures first. A status Brine does not know is shown as it came.
func hostChecks(checks []*agentapi.PlanCheck) (shown, passed []hostCheck, failed int) {
	rank := func(status string) int {
		switch status {
		case "fail":
			return 0
		case "unknown":
			return 1
		case "deferred":
			return 3
		case "pass":
			return 4
		}
		return 2
	}
	sorted := slices.Clone(checks)
	slices.SortStableFunc(sorted, func(a, b *agentapi.PlanCheck) int { return cmp.Compare(rank(a.GetStatus()), rank(b.GetStatus())) })
	for _, c := range sorted {
		v := hostCheck{
			Status: c.GetStatus(), Label: c.GetStatus(), Tone: "warning", Mark: "unknown", ID: c.GetId(),
			Kind: c.GetResource().GetKind(), Name: c.GetResource().GetName(), Service: c.GetResource().GetService(),
			Detail: c.GetDetail(), Remedy: c.GetRemedy(),
		}
		switch c.GetStatus() {
		case "pass":
			v.Tone, v.Label = "success", "passed"
			passed = append(passed, v)
			continue
		case "fail":
			v.Tone, v.Label, v.Mark = "error", "failed", "wrong"
			failed++
		case "deferred":
			v.Tone, v.Label, v.Mark = "neutral", "later", "waiting"
			// A mount's marker can only be read by the deploy itself.
			if c.GetId() == "storage.marker" {
				v.Label = "checked when deploying"
			}
		case "unknown":
			// A data folder that is only on the engine's host, as on a first
			// deploy, is ordinary: nothing is wrong that Brine can see.
			if c.GetId() == "bind.source" {
				v.Tone, v.Label = "neutral", "not checked"
			}
			// A running container was seen writing the data, and the engine said
			// that it does not start these after a reboot.
			if c.GetId() == "data.in-use" || c.GetId() == "restart.boot" {
				v.Label, v.Mark = "warning", "wrong"
			}
			// Dill says what is left, and has no remedy of its own for it.
			if c.GetId() == "snapshot.ready" && v.Remedy == "" && strings.HasPrefix(v.Detail, "an earlier removal of a stored snapshot") {
				v.Remedy = "deploy: the host stops what is left of the removal first, and changes nothing if it cannot. If it declines, see on the host that the remove command has ended and deploy again, or leave this save out"
			}
		}
		shown = append(shown, v)
	}
	return shown, passed, failed
}

// checkLines are checks as sentences, for notices and the API.
func checkLines(checks []*agentapi.PlanCheck) []string {
	var out []string
	for _, c := range checks {
		line := strings.TrimSpace(c.GetResource().GetKind()+" "+c.GetResource().GetName()) + ": " + c.GetDetail()
		if c.GetRemedy() != "" {
			line += " (" + c.GetRemedy() + ")"
		}
		out = append(out, line)
	}
	return out
}

// unchecked are the checks Dill could not make only for want of seeing, which
// the plan lists on request; checksShown are the others it did not pass, always
// in view. An unknown that warns of something, or says what to do, is one of
// those, and so is any this does not recognise.
func unchecked(checks []hostCheck) []hostCheck { return checksWhere(checks, true) }

func checksShown(checks []hostCheck) []hostCheck { return checksWhere(checks, false) }

func checksWhere(checks []hostCheck, unseen bool) (out []hostCheck) {
	for _, c := range checks {
		folded := c.Status == "unknown" && c.Mark == "unknown" && c.Remedy == "" &&
			(c.ID == "port.available" || c.ID == "bind.source") && strings.Contains(c.Detail, "Dill cannot ")
		if folded == unseen {
			out = append(out, c)
		}
	}
	return out
}
