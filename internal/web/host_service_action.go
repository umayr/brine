package web

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/httpx"
)

// hostService is the Brine stack and Dill service a managed container on a paired
// host belongs to, when its start, stop or restart may go through the agent: host
// deploys are on, the container's labels are whole and agree with each other, and
// Brine has a stack of that name which deploys to this very host. Anything less
// and the container stays Dill's, with only the emergency stop. A container that
// carries a secret-enabled label is never offered, as on this machine.
func (h *containerPages) hostService(host hosts.Host, c *engine.ContainerInfo) (stack, service string, ok bool) {
	if c == nil || !h.Deploys.PairedOn() || !engine.DillAssociated(c) || engine.SetAside(*c) {
		return "", "", false
	}
	if _, secret := c.Labels["dill.secret-enabled"]; secret {
		return "", "", false
	}
	stack, service = c.Labels["dill.stack"], c.Labels["dill.service"]
	if c.Labels["dill.managed"] != "true" || stack == "" || c.Stack != stack || !dill.ValidService(service) {
		return "", "", false
	}
	st, err := h.Stacks.Find(host.ID, stack)
	if err != nil || st == nil || st.Name != stack {
		return "", "", false
	}
	if id, deploys := h.Deploys.Host(st); !deploys || id != host.ID {
		return "", "", false
	}
	return stack, service, true
}

// hostServiceOK is hostService without the names, for what a row may offer.
func (h *containerPages) hostServiceOK(host hosts.Host, c *engine.ContainerInfo) bool {
	_, _, ok := h.hostService(host, c)
	return ok
}

// serviceRun plans a start, stop or restart of one service and sends that plan,
// as the stack's own actions do. What a person would have to review first is
// refused with its reason, and nothing is sent. The record is the request as it
// was left, which may not be final. jobs is the Jobs tab of a stack whose job
// is in the way, and asked the dialog of a service that said not now.
func (h *containerPages) serviceRun(ctx context.Context, r *http.Request, host, stack, service string, action hostdeploy.Action) (rec *hostdeploy.Record, refusal, jobs string, asked *notNowAsked) {
	st, err := h.Stacks.Find(storedHost(host), stack)
	if err != nil {
		return nil, "The stack cannot be read. Nothing was started.", "", nil
	}
	if services := strings.Fields(r.PostFormValue("stop_anyway")); len(services) > 0 {
		ctx = hostdeploy.AgreedAnyway(ctx, services)
	}
	out, err := h.Deploys.RunServices(ctx, st.ID, auth.Identity(r), action, []string{service})
	if held := hostdeploy.HeldBy(out, err); held != nil {
		if held.NotNow {
			return nil, held.Error() + " Nothing was changed.", "", newNotNowAsked(held.Asked, actionLabel(action))
		}
		return nil, jobsRunning(held.JobNames()) + " Nothing was changed.", "/stacks/" + h.at(st) + "?tab=jobs", nil
	}
	if err != nil && !out.Sent {
		n := h.hostMessage(r.Context(), err)
		msg := strings.TrimSuffix(strings.TrimSpace(n.Title+". "+n.Text), ".") + "."
		if !strings.Contains(n.Text, "Nothing was sent") {
			msg += " Nothing was sent."
		}
		held, _ := hostdeploy.HeldReason(err)
		return nil, strings.TrimSpace(msg + heldStopHint(held, action)), "", nil
	}
	return out.Record, "", "", nil
}

// refuseNotNow answers a row action that a service said not now to with what
// its dialog says (ui.js).
func refuseNotNow(w http.ResponseWriter, asked *notNowAsked) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Brine-Not-Now", "1")
	w.WriteHeader(http.StatusConflict)
	_ = json.NewEncoder(w).Encode(asked)
}

// hostServiceChange runs a managed container's start, stop or restart on its
// paired host through the agent, for its one service. The caller has already
// admitted the owner's browser session and the host's access.
func (h *containerPages) hostServiceChange(w http.ResponseWriter, r *http.Request, host hosts.Host, c *engine.ContainerInfo, stack, service, verb string) {
	ctx, cancel := httpx.Detached(r.Context(), h.DeployTimeout)
	defer cancel()
	rec, refusal, jobs, asked := h.serviceRun(ctx, r, host.ID, stack, service, hostdeploy.Action(verb))
	switch {
	case asked != nil:
		refuseNotNow(w, asked)
	case jobs != "":
		refuseForJobs(w, refusal, jobs)
	case refusal != "":
		refuse(w, http.StatusConflict, "Not sent", refusal)
	case rec != nil && rec.Final() && rec.Outcome == hostdeploy.OutcomeSucceeded:
		h.hostChanged(w, r, host, c.ID, hostNotice{}, false)
	case rec != nil && rec.Final():
		h.hostChanged(w, r, host, c.ID, hostNotice{
			Title: "Dill " + verb + " of " + service + " ended " + string(rec.Outcome),
			Text:  "Open the stack's History for the reason.", Tone: "err",
		}, false)
	default:
		h.hostChanged(w, r, host, c.ID, hostNotice{Title: "Result unknown", Tone: "warn"}, true)
	}
}

// heldStopHint says, of a service's stop that a held source refused, what stops
// it all the same.
func heldStopHint(reason string, action hostdeploy.Action) string {
	if action != hostdeploy.ActionStop || !hostdeploy.SourceHold(reason) {
		return ""
	}
	return " Stop on the stack's page stops all of it without reading its source."
}
