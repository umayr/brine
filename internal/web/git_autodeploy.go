package web

import (
	"cmp"
	"strings"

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

// Why is the reason in words, or as it was given.
func (s autoStatus) Why() string {
	if s.Reason == "" {
		return ""
	}
	return cmp.Or(refusalSentences[s.Reason], strings.TrimSuffix(sentence(strings.ReplaceAll(s.Reason, "_", " ")), ".")+".")
}

// Since says what was deployed after the commit, so that it does not run.
func (s autoStatus) Since() string {
	if s.State != "superseded" {
		return ""
	}
	return cmp.Or(s.Last, "Another version") + " was deployed last"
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
	case "superseded":
		return "Waiting for a person"
	}
	return "Unknown"
}

func (s autoStatus) Tone() string {
	switch s.State {
	case "succeeded":
		return "ok"
	case "failed":
		return "err"
	case "refused", "waiting", "superseded":
		return "warn"
	}
	return "unknown"
}
