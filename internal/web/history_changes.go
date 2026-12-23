package web

import (
	"cmp"
	"maps"
	"slices"
	"strings"

	"github.com/umayr/brine/internal/hostdeploy"
)

// What a request changed, read from the records alone: each against the last
// deploy that succeeded before it on the same host.

type deployedImage struct{ ref, id string }

// imagesOf is the image of each service a deploy was to run, and then what Dill
// reported its containers to run.
func imagesOf(rec *hostdeploy.Record) map[string]deployedImage {
	plan, err := hostdeploy.PlanOf(rec)
	if err != nil {
		return nil
	}
	out := map[string]deployedImage{}
	for _, image := range plan.GetImages().GetItems() {
		for _, service := range image.GetServices() {
			out[service] = deployedImage{image.GetReference(), hostdeploy.ShortImageID(image.GetId())}
		}
	}
	for _, r := range hostdeploy.ResultOf(rec).GetResources() {
		service := r.GetResource().GetService()
		if image, ok := out[service]; ok && r.GetResource().GetKind() == "container" && r.GetState() == "done" && r.GetImageId() != "" {
			image.id = hostdeploy.ShortImageID(r.GetImageId())
			out[service] = image
		}
	}
	return out
}

func deployedBefore(rec *hostdeploy.Record, records []*hostdeploy.Record) *hostdeploy.Record {
	var last *hostdeploy.Record
	for _, r := range records {
		if r.Succeeded() && r.Host == rec.Host {
			if r.CreatedAt.Before(rec.CreatedAt) && (last == nil || r.CreatedAt.After(last.CreatedAt)) && len(imagesOf(r)) > 0 {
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
	now := imagesOf(rec)
	if len(now) == 0 {
		return nil
	}
	prev := deployedBefore(rec, records)
	var was map[string]deployedImage
	var out []string
	if prev != nil {
		was = imagesOf(prev)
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
			out = append(out, service+": "+shortDigestRef(image.ref))
		case before.ref == "":
			out = append(out, service+": added "+shortDigestRef(image.ref))
		case before.ref != image.ref:
			out = append(out, service+": "+shortDigestRef(before.ref)+" → "+shortDigestRef(image.ref))
		case before.id != "" && image.id != "" && before.id != image.id:
			out = append(out, service+": "+shortDigestRef(image.ref)+", image "+version(prev, before.id)+" → "+version(rec, image.id))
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
	var current map[string]deployedImage
	if running := hostdeploy.RunningNow(records); running != nil {
		current = imagesOf(running)
	}
	then := imagesOf(rec)
	var names []string
	for _, service := range slices.Sorted(maps.Keys(then)) {
		image := then[service]
		if image == current[service] {
			continue
		}
		name := shortDigestRef(image.ref)
		if v := rec.Versions[image.id]; v != "" && !strings.HasSuffix(name, ":"+v) {
			name += " " + v
		}
		names = append(names, name)
	}
	if len(names) == 0 || len(names) > 2 {
		return "this version"
	}
	return strings.Join(names, ", ")
}
