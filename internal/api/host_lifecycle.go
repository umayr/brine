package api

import (
	"fmt"
	"net/http"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/planstate"
	"github.com/umayr/brine/internal/store"
)

// HostStacks runs an action of a stack whose target is a paired host. Run plans
// the action on the host and applies that plan in one call, through the same
// saved-before-sent, never-resent path as the review page. It returns a
// HostRun, never an error: a refusal names why nothing was sent.
type HostStacks interface {
	Run(r *http.Request, stack, actor, action string) HostRun
}

// HostRun is the answer to one action. Refused is a fixed reason word and means
// nothing was sent. Otherwise Outcome is "success", "failure" or "unknown".
type HostRun struct {
	Refused   string
	Outcome   string
	Reason    string
	RequestID string
}

// SetHostStacks installs the host stacks. Without it a host stack's lifecycle
// routes answer 409 and nothing runs on this machine instead.
func (s *Startup) SetHostStacks(hs HostStacks) { s.sh.hosts = hs }

// hostTarget says whether a stack runs through a host, and which. It is the one
// place the API decides that.
func hostTarget(stack *store.Stack) (string, bool) { return stack.Host, stack.Host != "" }

// hostActions are the stack routes a host stack answers, with the action the
// host is asked for. Everything else on a host stack stays refused.
var hostActions = map[string]bool{"up": true, "down": true, "stop": true}

// hostLifecycle answers a lifecycle route for a host stack. The role, ownership
// and grant checks ran in the auth middleware before this handler, exactly as
// for a local stack, and the one-call plan then apply is the web page's.
func (h *stackHandler) hostLifecycle(w http.ResponseWriter, r *http.Request, stack *store.Stack, action string) bool {
	if _, ok := hostTarget(stack); !ok {
		return false
	}
	if h.hosts == nil || !hostActions[action] {
		refuseHostStack(w, stack)
		return true
	}
	if r.Header.Get(planstate.Header) != "" {
		writeError(w, http.StatusConflict, "A plan tag cannot be checked for a host stack. Nothing was sent.")
		return true
	}
	ctx, cancel := httpx.Detached(r.Context(), h.deployTimeout)
	defer cancel()
	run := h.hosts.Run(r.WithContext(ctx), stack.Name, auth.Identity(r), action)
	if run.Refused != "" {
		writeError(w, hostRefusalStatus(run.Refused), fmt.Sprintf("%s was refused (%s). Nothing was sent.", action, run.Refused))
		return true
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
	return true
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
