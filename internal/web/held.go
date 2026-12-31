package web

import (
	"cmp"
	"context"
	"maps"
	"slices"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// What a held person is shown by a page that names no stack: their stacks, the
// containers of those and the hosts they are on. It is cut out of what was read
// before the page counts or lists any of it.

// theirStacks are the ones of stacks that ctx's held person has.
func theirStacks(ctx context.Context, stacks []*store.Stack) []*store.Stack {
	return slices.DeleteFunc(slices.Clone(stacks), func(s *store.Stack) bool { return !auth.MayStack(ctx, s.ID, s.CreatedAt) })
}

// namesByHost are stacks' names by the host they are on.
func namesByHost(stacks []*store.Stack) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for _, s := range stacks {
		on := cmp.Or(s.Host, hostdeploy.LocalHost)
		if out[on] == nil {
			out[on] = map[string]bool{}
		}
		out[on][s.Name] = true
	}
	return out
}

// theirNames are [namesByHost] of ctx's held person's stacks. Stacks that cannot
// be read are none of them.
func (h *Handler) theirNames(ctx context.Context) map[string]map[string]bool {
	stacks, _, err := h.Stacks.ListAll()
	if err != nil {
		return map[string]map[string]bool{}
	}
	return namesByHost(theirStacks(ctx, stacks))
}

// theirContainers are those of list that belong to one of names, a stack's own
// and those of its jobs.
func theirContainers(names map[string]bool, list []engine.ContainerInfo) []engine.ContainerInfo {
	return slices.DeleteFunc(slices.Clone(list), func(c engine.ContainerInfo) bool {
		return !names[c.Stack] && !(c.Stack == "" && names[c.Labels["dill.job-stack"]])
	})
}

// theirReading leaves of one host's reading what is theirs.
func theirReading(names map[string]bool, on hostReading) hostReading {
	for _, byName := range []*map[string][]engine.ContainerInfo{&on.by, &on.stale} {
		if *byName == nil {
			continue
		}
		*byName = maps.Clone(*byName)
		maps.DeleteFunc(*byName, func(name string, _ []engine.ContainerInfo) bool { return !names[name] })
	}
	if len(names) == 0 {
		// A host with none of their stacks is not spoken of at all.
		return hostReading{known: true}
	}
	return on
}

// attentionStacks are the stacks of in by "host/name", with their IDs: what an
// item has to be about for one who is held to them.
func (h *Handler) attentionStacks(in attentionInput) map[string]store.StackID {
	out := map[string]store.StackID{}
	for _, s := range in.Stacks {
		out[h.at(s)] = s.ID
	}
	for _, s := range in.Unreadable {
		out[h.atOf(s.Host, s.Name)] = ""
	}
	return out
}

// aboutOne is whether item is about one of stacks, as attentionStacks gives them.
func aboutOne(stacks map[string]store.StackID, item attentionItem) bool {
	id, ok := stacks[item.about.Stack]
	return ok && (id == "" || item.about.StackID == "" || item.about.StackID == id)
}

// heldItems are the items of a held person's queue: those about their stacks,
// without the words a host or an engine gave, and leading only to pages that
// are open to them.
func (h *Handler) heldItems(ctx context.Context, in attentionInput, items []attentionItem) []attentionItem {
	mine := h.attentionStacks(in)
	var out []attentionItem
	for _, item := range items {
		if !aboutOne(mine, item) {
			continue
		}
		if item.Reason != "" {
			item.Reason = heldWords
		}
		if item.Href != "" && !auth.Opens(ctx, item.Href) {
			item.Href, item.Action = "/stacks/"+item.about.Stack, "Open"
		}
		out = append(out, item)
	}
	return out
}
