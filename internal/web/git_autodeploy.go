package web

import (
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/store"
)

// autoStatus is what the last Git auto-deploy pass of a stack came to, for the
// pages.
type autoStatus struct{ deploys.AutoDeployStatus }

// autoStatusOf is nil while Git auto-deploy does not run for the stack.
func (h *stackPages) autoStatusOf(stack *store.Stack) *autoStatus {
	if last := h.Deploys.LastAutoDeploy(stack); last != nil {
		return &autoStatus{*last}
	}
	return nil
}

// Label and Tone are the state in the pages' words.
func (s autoStatus) Label() string {
	switch s.State {
	case "succeeded":
		return "Succeeded"
	case "failed":
		return "Failed"
	case "refused":
		return "Refused"
	case "waiting":
		return "Waiting for approval"
	}
	return "Unknown"
}

func (s autoStatus) Tone() string {
	switch s.State {
	case "succeeded":
		return "ok"
	case "failed":
		return "err"
	case "refused", "waiting":
		return "warn"
	}
	return "unknown"
}
