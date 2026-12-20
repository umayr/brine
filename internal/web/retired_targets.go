package web

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/internal/oldtargets"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// RetiredTargetPrefix starts the target ID of a trigger for an HTTPS target an
// earlier release paired: "remote_" and the target's digest.
const RetiredTargetPrefix = webhooks.RetiredTargetPrefix

// RetiredTargetReason is what the pages say about anything bound to one.
const RetiredTargetReason = "HTTPS targets were removed: re-pair the host with the new agent"

// RetiredTargets is what Brine found at startup about the HTTPS targets an
// earlier release paired. Nothing here is used to reach a host.
type RetiredTargets struct {
	// Targets is the old registry's list, by ID; nil when there was none.
	Targets []oldtargets.Target
	// Unreadable means the list could not be read; the file is left alone.
	Unreadable bool
	// Requests are the HTTPS requests the earlier release recorded, every one
	// resolved (Brine does not start otherwise).
	Requests []store.ManualDeploymentIntent
	// Bound says a stack or a trigger referred to an old target at startup.
	Bound bool
}

// EnableRetiredTargets is startup-only.
func (h *Handler) EnableRetiredTargets(r RetiredTargets) { h.retired = &r }

// retiredTargetView is one old HTTPS target on the Hosts page, with what is
// still bound to it.
type retiredTargetView struct {
	// ID is the target's ID, or empty when only a trigger names it, by digest.
	ID string
	// Digest names a target that only a trigger refers to.
	Digest string
	// Listed is set when the old registry lists it; SSH when that entry was
	// written for SSH by a still older release.
	Listed, SSH bool
	Stacks      []string
	Triggers    []string
	Requests    int
}

// retiredOn reports whether there is anything to show about old HTTPS targets,
// from what startup found, so a page render reads nothing for it.
func (h *Handler) retiredOn() bool {
	r := h.retired
	return r != nil && (r.Unreadable || len(r.Targets) > 0 || len(r.Requests) > 0 || r.Bound)
}

// retiredViews lists the old targets: every one the registry lists, and every
// one a stack, a trigger or a recorded request is bound to that it does not.
// Stacks and triggers are read now; the list and the requests at startup.
func (h *Handler) retiredViews(ctx context.Context) []retiredTargetView {
	if h.retired == nil {
		return nil
	}
	byID := map[string]*retiredTargetView{}
	var order []string
	get := func(id string) *retiredTargetView {
		if v, ok := byID[id]; ok {
			return v
		}
		v := &retiredTargetView{ID: id}
		byID[id] = v
		order = append(order, id)
		return v
	}
	for _, t := range h.retired.Targets {
		v := get(t.ID)
		v.Listed, v.SSH = true, !t.HTTPS
	}
	// A trigger names its target by digest; a stack's binding gives the ID.
	digests := map[string]string{}
	if h.store != nil {
		if stacks, err := h.store.List(); err == nil {
			for _, st := range stacks {
				if p := st.RemoteGit; p != nil && p.Host != "" {
					v := get(p.Host)
					v.Stacks = append(v.Stacks, st.Name)
					if p.Target != "" {
						digests[p.Target] = p.Host
					}
				}
				// A released binding no longer binds the stack, but still names
				// its target for the triggers that refer to it.
				if p := st.RetiredRemoteGit; p != nil && p.Host != "" && p.Target != "" {
					digests[p.Target] = cmp.Or(digests[p.Target], p.Host)
				}
			}
		}
	}
	for _, r := range h.retired.Requests {
		if r.Host != "" {
			get(r.Host).Requests++
			if r.Target != "" {
				digests[r.Target] = cmp.Or(digests[r.Target], r.Host)
			}
		}
	}
	if h.webhooks != nil {
		read, cancel := context.WithTimeout(ctx, 2*time.Second)
		triggers, err := h.webhooks.Triggers(read)
		cancel()
		if err == nil {
			for _, t := range triggers {
				digest, ok := strings.CutPrefix(t.TargetID, RetiredTargetPrefix)
				if !ok {
					continue
				}
				var v *retiredTargetView
				if id := digests[digest]; id != "" {
					v = get(id)
				} else {
					v = get(RetiredTargetPrefix + digest)
					v.ID, v.Digest = "", digest
				}
				v.Triggers = append(v.Triggers, t.Name)
			}
		}
	}
	out := make([]retiredTargetView, 0, len(order))
	for _, id := range order {
		v := byID[id]
		slices.Sort(v.Stacks)
		slices.Sort(v.Triggers)
		out = append(out, *v)
	}
	return out
}
