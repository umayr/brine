package api

import (
	"encoding/json"
	"fmt"
	"net/http"

	"context"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/planstate"
	"github.com/umayr/brine/internal/store"
)

// HostStacks runs an action of a stack whose target is a paired host. Run plans
// the action on the host and applies that plan in one call, through the same
// saved-before-sent, never-resent path as the review page. It returns a
// HostRun, never an error: a refusal names why nothing was sent.
type HostStacks interface {
	// confirm is the stack name a person typed, which a teardown needs.
	Run(r *http.Request, stack, actor, action, confirm string) HostRun
	// Plan asks the host what a deploy would change and saves nothing. plan is
	// the host's answer as it sent it; refused is as for HostRun.
	Plan(r *http.Request, stack, actor string) (plan json.RawMessage, refused string)
	// Remove takes down a stack on this machine before it is deleted. confirm is
	// the stack name the person typed; with it the down may run by labels when
	// the project cannot be used, and ByLabels says it did.
	Remove(r *http.Request, stack, actor, confirm string) HostRun
}

// HostRun is the answer to one action. Refused is a fixed reason word and means
// nothing was sent. Otherwise Outcome is "success", "failure" or "unknown".
type HostRun struct {
	Refused   string
	Outcome   string
	Reason    string
	RequestID string
	// ByLabels means the stack's containers were found by their labels, because
	// its project could not be used.
	ByLabels bool
}

// SetHostStacks installs the host stacks. Without it a host stack's lifecycle
// routes answer 409 and nothing runs on this machine instead.
func (s *Startup) SetHostStacks(hs HostStacks) { s.sh.hosts = hs }

// EnableLocalDeploys is startup-only, with SetHostStacks. A local stack's up,
// start, stop, restart, down and teardown, and its plan, then go through
// Brine's own agent with the same one-call plan then apply; its other routes
// keep running the dill program.
func (s *Startup) EnableLocalDeploys() { s.sh.localDeploys = true }

// hostTarget says whether a stack runs through a host, and which. It is the one
// place the API decides that: the stack's paired host, or Brine's own agent for
// a local stack when local deploys are on.
func (h *stackHandler) hostTarget(stack *store.Stack) (string, bool) {
	if stack.Host != "" {
		return stack.Host, true
	}
	if h.localDeploys && h.hosts != nil {
		return hostdeploy.LocalHost, true
	}
	return "", false
}

// hostActions are the lifecycle routes a host stack answers, with the action
// the host is asked for. Teardown has its own route, with the typed name.
// Everything else on a host stack stays refused.
var hostActions = map[string]bool{"up": true, "start": true, "stop": true, "restart": true, "down": true}

// hostLifecycle answers a lifecycle route for a host stack. The role, ownership
// and grant checks ran in the auth middleware before this handler, exactly as
// for a local stack, and the one-call plan then apply is the web page's.
func (h *stackHandler) hostLifecycle(w http.ResponseWriter, r *http.Request, stack *store.Stack, action string) bool {
	if _, ok := h.hostTarget(stack); !ok {
		return false
	}
	if h.hosts == nil || !hostActions[action] {
		refuseHostStack(w, stack)
		return true
	}
	h.hostRun(w, r, stack, action, "")
	return true
}

// hostTeardown answers the teardown route for a host stack. The typed name was
// checked against the stack before this, and hostdeploy checks it again before
// anything is sent.
func (h *stackHandler) hostTeardown(w http.ResponseWriter, r *http.Request, stack *store.Stack, confirm string) bool {
	if _, ok := h.hostTarget(stack); !ok {
		return false
	}
	if h.hosts == nil {
		refuseHostStack(w, stack)
		return true
	}
	h.hostRun(w, r, stack, "teardown", confirm)
	return true
}

// hostRun plans the action on the stack's host and applies it in one call, and
// reports the answer as the local routes report theirs.
func (h *stackHandler) hostRun(w http.ResponseWriter, r *http.Request, stack *store.Stack, action, confirm string) {
	if r.Header.Get(planstate.Header) != "" {
		writeError(w, http.StatusConflict, "A plan tag cannot be checked for a host stack. Nothing was sent.")
		return
	}
	ctx, cancel := httpx.Detached(r.Context(), h.deployTimeout)
	defer cancel()
	run := h.hosts.Run(r.WithContext(ctx), stack.Name, auth.Identity(r), action, confirm)
	if run.Refused != "" {
		writeError(w, hostRefusalStatus(run.Refused), fmt.Sprintf("%s was refused (%s). Nothing was sent.", action, run.Refused))
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, "[brine] request %s\n", run.RequestID)
	switch run.Outcome {
	case "success":
		fmt.Fprintf(w, "\n[brine:done] %s complete\n", action)
	case "failure":
		fmt.Fprintf(w, "\n[brine:error] %s failed: %s\n", action, run.Reason)
	default:
		fmt.Fprintf(w, "\n[brine:unknown] %s outcome unknown: %s\n", action, run.Reason)
	}
}

func hostRefusalStatus(reason string) int {
	switch reason {
	case "admission_denied":
		return http.StatusNotFound
	case "host_unavailable", "host_not_deployable":
		return http.StatusServiceUnavailable
	}
	return http.StatusConflict
}

// hostContainers answers the containers of a host stack from that host's engine,
// never this machine's, under the same role and grant checks as a local stack
// (the auth middleware ran before this). The host's own deadline and failure
// wording apply, as for ?host=.
func (h *stackHandler) hostContainers(w http.ResponseWriter, r *http.Request, name, id string) {
	if h.hostReads == nil {
		writeError(w, http.StatusConflict, "This stack deploys to a host, and hosts are not enabled here. Nothing was read from this machine.")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	host, found := h.hostReads.dir.Get(id)
	if !found {
		writeError(w, http.StatusNotFound, "The stack's host is not paired")
		return
	}
	rm := &remote{host: host, engine: h.hostReads.open(host.ID)}
	var all []engine.ContainerInfo
	if err := h.hostReads.read(r.Context(), func(ctx context.Context) (err error) {
		all, err = rm.engine.ListContainers(ctx)
		return err
	}); err != nil {
		h.hostReads.readFailure(w, rm, "the containers", err)
		return
	}
	filtered := []engine.ContainerInfo{}
	for _, c := range all {
		if c.Stack == name {
			filtered = append(filtered, c)
		}
	}
	writeJSON(w, http.StatusOK, filtered)
}

// hostPlan answers GET /plan for a host stack with the host's own plan. Dill's
// local plan is service-shaped and a host's is resource-shaped (verbs on
// containers, networks and volumes, with raw field changes), so the host's is
// returned as it came, with the target named, rather than reshaped. Nothing is
// saved, so a review a person has open is left alone.
func (h *stackHandler) hostPlan(w http.ResponseWriter, r *http.Request, stack *store.Stack) bool {
	id, ok := h.hostTarget(stack)
	if !ok {
		return false
	}
	if h.hosts == nil {
		refuseHostStack(w, stack)
		return true
	}
	ctx, cancel := httpx.Detached(r.Context(), h.deployTimeout)
	defer cancel()
	plan, refused := h.hosts.Plan(r.WithContext(ctx), stack.Name, auth.Identity(r))
	if refused != "" {
		writeError(w, hostRefusalStatus(refused), fmt.Sprintf("plan was refused (%s). Nothing was sent beyond a plan.", refused))
		return true
	}
	writeJSON(w, http.StatusOK, struct {
		Target string          `json:"target"`
		Host   string          `json:"host"`
		Action string          `json:"action"`
		Plan   json.RawMessage `json:"plan"`
	}{"host", id, "up", plan})
	return true
}
