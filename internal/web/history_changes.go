package web

import (
	"cmp"
	"maps"
	"slices"
	"strings"

	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
)

// What a request changed, read from the records alone: each against the last
// deploy that succeeded before it on the same host.

func deployedBefore(rec *hostdeploy.Record, records []*hostdeploy.Record) *hostdeploy.Record {
	var last *hostdeploy.Record
	for _, r := range records {
		if r.Succeeded() && r.Host == rec.Host {
			if r.CreatedAt.Before(rec.CreatedAt) && (last == nil || r.CreatedAt.After(last.CreatedAt)) && len(deploys.ImagesOf(r)) > 0 {
				last = r
			}
		}
	}
	return last
}

// shortDigestRef cuts a pinned digest to what tells one from another.
func shortDigestRef(ref string) string {
	if name, digest, ok := strings.Cut(ref, "@sha256:"); ok {
		return name + "@" + digest[:min(12, len(digest))]
	}
	return ref
}

func shortCommit(revision string) string { return revision[:min(7, len(revision))] }

// changesOf says, a line each, what a deploy changed. It is empty for a request
// that is not a deploy. Variables are named, never shown.
func changesOf(rec *hostdeploy.Record, records []*hostdeploy.Record) []string {
	now := deploys.ImagesOf(rec)
	if len(now) == 0 {
		return nil
	}
	prev := deployedBefore(rec, records)
	var was map[string]deploys.Image
	var out []string
	if prev != nil {
		was = deploys.ImagesOf(prev)
	}
	switch {
	case rec.Revision == "":
		if prev != nil && prev.ArchiveDigest != rec.ArchiveDigest {
			out = append(out, "Files changed")
		}
	case prev == nil || prev.Revision == "":
		out = append(out, "Commit "+shortCommit(rec.Revision))
	case prev.Revision != rec.Revision:
		out = append(out, "Commit "+shortCommit(prev.Revision)+" → "+shortCommit(rec.Revision))
	}
	version := func(r *hostdeploy.Record, id string) string { return cmp.Or(r.Versions[id], id) }
	for _, service := range slices.Sorted(maps.Keys(now)) {
		image, before := now[service], was[service]
		switch {
		case prev == nil:
			out = append(out, service+": "+shortDigestRef(image.Ref))
		case before.Ref == "":
			out = append(out, service+": added "+shortDigestRef(image.Ref))
		case before.Ref != image.Ref:
			out = append(out, service+": "+shortDigestRef(before.Ref)+" → "+shortDigestRef(image.Ref))
		case before.ID != "" && image.ID != "" && before.ID != image.ID:
			out = append(out, service+": "+shortDigestRef(image.Ref)+", image "+version(prev, before.ID)+" → "+version(rec, image.ID))
		}
	}
	for _, service := range slices.Sorted(maps.Keys(was)) {
		if _, ok := now[service]; !ok {
			out = append(out, service+": removed")
		}
	}
	if prev != nil && prev.VariableDigests != nil && rec.VariableDigests != nil {
		changed := map[string]bool{}
		for name, digest := range rec.VariableDigests {
			changed[name] = prev.VariableDigests[name] != digest
		}
		for name := range prev.VariableDigests {
			if _, ok := rec.VariableDigests[name]; !ok {
				changed[name] = true
			}
		}
		maps.DeleteFunc(changed, func(_ string, differs bool) bool { return !differs })
		if len(changed) > 0 {
			out = append(out, "Variables changed: "+strings.Join(slices.Sorted(maps.Keys(changed)), ", "))
		}
	}
	if prev != nil && len(out) == 0 && prev.VariablesDigest == rec.VariablesDigest {
		out = []string{"Same images, files and variables"}
	}
	return out
}

// namedImages gives containers that are named by an image ID the reference it
// was deployed as, for the pages to show. What no record names stays as it is.
func (h *Handler) namedImages(list []engine.ContainerInfo) []engine.ContainerInfo {
	out := list
	for i, c := range list {
		if c.Stack == "" || h.hostDeploy == nil || !deploys.BareImage(c.Image) {
			continue
		}
		// Records that cannot be read leave the ID, which is true.
		if ref := h.refsOf(c.Stack)[[2]string{deploys.ServiceOf(c, c.Stack), hostdeploy.ShortImageID(c.Image)}]; ref != "" {
			if &out[0] == &list[0] {
				out = slices.Clone(list)
			}
			out[i].Image = ref
		}
	}
	return out
}

// refsOf is deploys.ImageRefs of a stack, read again only when its records changed.
func (h *Handler) refsOf(stack string) map[[2]string]string {
	st, err := h.store.Get(stack)
	if err != nil {
		return nil
	}
	host, ok := h.deploys.Host(st)
	if !ok {
		return nil
	}
	read, _ := h.deploys.Facts(st, host)
	return read.Refs
}

// taggedImage is an image ID in a plan with what names it beside it.
func taggedImage(rec *hostdeploy.Record, ref, id string) string {
	shown := withVersion(rec, id)
	if ref == "" {
		return shown
	}
	if v := rec.Versions[hostdeploy.ShortImageID(id)]; v != "" && strings.HasSuffix(ref, ":"+v) {
		shown = id
	}
	return shortDigestRef(ref) + " · " + shown
}

// withVersion puts an image's version, where it says one, before its ID.
func withVersion(rec *hostdeploy.Record, id string) string {
	if v := rec.Versions[hostdeploy.ShortImageID(id)]; v != "" {
		return v + " · " + id
	}
	return id
}

// goBackName is what going back to a deploy goes to: its commit, else the
// images that differ from what runs now, else "this version": the button sits in
// the deploy's entry, which says when that was.
func goBackName(rec *hostdeploy.Record, records []*hostdeploy.Record) string {
	if rec.Revision != "" {
		return "commit " + shortCommit(rec.Revision)
	}
	var current map[string]deploys.Image
	if running := hostdeploy.RunningNow(records); running != nil {
		current = deploys.ImagesOf(running)
	}
	then := deploys.ImagesOf(rec)
	var names []string
	for _, service := range slices.Sorted(maps.Keys(then)) {
		image := then[service]
		if image == current[service] {
			continue
		}
		name := shortDigestRef(image.Ref)
		if v := rec.Versions[image.ID]; v != "" && !strings.HasSuffix(name, ":"+v) {
			name += " " + v
		}
		names = append(names, name)
	}
	if len(names) == 0 || len(names) > 2 {
		return "this version"
	}
	return strings.Join(names, ", ")
}
