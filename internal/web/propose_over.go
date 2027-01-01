package web

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/umayr/brine/internal/drafts"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/store"
)

// maxProposedOver is how many versions are read for the one a proposal was
// written over.
const maxProposedOver = 50

// proposedOver is the files that d was written over, as History keeps them.
func (h *accountPages) proposedOver(ctx context.Context, stack *store.Stack, d *drafts.Draft) (map[string]string, bool) {
	versions, err := h.Versions.List(ctx, stack, 0, maxProposedOver)
	if err != nil {
		return nil, false
	}
	for _, v := range versions {
		_, kept, err := h.Versions.Read(ctx, stack, v.Number)
		if err != nil {
			return nil, false
		}
		files := make(map[string]string, len(kept))
		for name, f := range kept {
			files[name] = string(f.Content)
		}
		if drafts.SourceDigest(v.Entrypoint, files) == d.Base {
			return files, true
		}
		// The newest version from before the proposal is the oldest that can
		// hold what was there then.
		if v.At.Before(d.Saved) {
			break
		}
	}
	return nil, false
}

// movedOnto is the files as they are now with what d changes put onto them, so
// that nothing saved since is lost. It is false where the files d was written
// over are gone, or where its change meets another's.
func (h *accountPages) movedOnto(ctx context.Context, stack *store.Stack, d *drafts.Draft, now map[string]string) (map[string]string, bool) {
	base, ok := h.proposedOver(ctx, stack, d)
	if !ok {
		return nil, false
	}
	out := maps.Clone(now)
	for name, text := range d.Files {
		was, had := base[name]
		is, has := now[name]
		switch {
		case had == has && git.Lines(was) == git.Lines(is): // nobody else changed it
			out[name] = text
		case had && git.Lines(text) == git.Lines(was): // the proposal does not
		case has && git.Lines(text) == git.Lines(is): // both made the same
		case had && has:
			parts, err := h.Git.Merge(ctx, was, is, text)
			if err != nil || slices.ContainsFunc(parts, func(p git.Part) bool { return p.Conflict }) {
				return nil, false
			}
			var merged strings.Builder
			for _, p := range parts {
				merged.WriteString(p.Text)
			}
			out[name] = merged.String()
			// Merge ends every text with a line end, and with "\n".
			if !strings.HasSuffix(is, "\n") && !strings.HasSuffix(text, "\n") {
				out[name] = strings.TrimSuffix(out[name], "\n")
			}
			if strings.Contains(is, "\r\n") {
				out[name] = strings.ReplaceAll(out[name], "\n", "\r\n")
			}
		default: // added by both, or deleted since
			return nil, false
		}
	}
	return out, true
}
