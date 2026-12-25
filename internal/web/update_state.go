package web

// An update that nobody pressed on the stack's page, by a run, a rule, a schedule
// or a webhook, leaves a stopped stack stopped.

import (
	"context"

	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// Why such an update passes a stack over.
const (
	StackStopped      = "stopped"
	StackNoContainers = "no_containers"
	// StackNotRead is neither stopped nor running, and nothing is sent.
	StackNotRead = "state_unknown"
)

// UpdateState reads a stack's containers from its host, now. why is empty for
// a stack that is to be updated, and crashed says that one of those has a
// container that ended with an error.
func (h *Handler) UpdateState(ctx context.Context, st *store.Stack) (why string, crashed bool) {
	host, ok := h.deploys.Host(st)
	if !ok {
		return StackNotRead, false
	}
	read, err := h.hostContainers(ctx, host)
	if err != nil {
		return StackNotRead, false
	}
	containers := h.markWaiting(st, serviceContainers(st.Name, read[st.Name]))
	if len(containers) == 0 {
		return StackNoContainers, false
	}
	stoppedByBrine := h.stoppedByBrine(st)
	stopped, up, unread := 0, false, false
	for _, c := range containers {
		switch state, level, _ := containerSays(c, stoppedByBrine); {
		case state == "stop" && level == "":
			stopped++
		case state == "unknown":
			unread = true
		default:
			up = true
			crashed = crashed || state == "err"
		}
	}
	switch {
	case stopped == len(containers):
		return StackStopped, false
	case unread && !up:
		return StackNotRead, false
	}
	return "", crashed
}

// leaveStopped refuses an unattended update of a stack that is not to be updated.
func (h *Handler) leaveStopped(ctx context.Context, st *store.Stack) error {
	switch why, _ := h.UpdateState(ctx, st); why {
	case StackNotRead:
		return ruleStop("host_unavailable")
	case StackStopped, StackNoContainers:
		return ruleStop(webhooks.ReasonStackStopped)
	}
	return nil
}
