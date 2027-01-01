package host

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/plan"
)

// pinned reports an Up that runs recorded images.
func pinned(r Request) bool { return len(r.Images) > 0 }

// pullPolicy is what a request says of pulls: one that runs recorded images
// pulls nothing.
func pullPolicy(r Request) string {
	if pinned(r) {
		return string(PullNever)
	}
	return string(r.Pull)
}

// imageIDForm is a recorded image ID as this engine writes it. ok is false for
// anything that is not a whole ID.
func imageIDForm(kind EngineKind, raw string) (string, bool) {
	id := strings.TrimPrefix(raw, "sha256:")
	if len(id) != 64 || strings.Trim(id, "0123456789abcdef") != "" {
		return "", false
	}
	if kind == Docker {
		return "sha256:" + id, true
	}
	return id, true
}

// checkPins refuses the image fields of a request that cannot use them.
func checkPins(r Request) error {
	refuse := func(why string) error { return &Error{Reason: ReasonInvalidRequest, Detail: why} }
	switch {
	case len(r.TakeOver) > 0 && (r.Action != Up || r.Draft || r.Prune || len(r.Restore)+len(r.AcceptData) > 0):
		return refuse("TakeOver applies to a plain up, without Prune, Restore or AcceptData")
	case r.Draft && (r.Action != Up || r.Rollback || r.RemoveSnapshots || len(r.Images)+len(r.JobImages)+len(r.Restore)+len(r.AcceptData)+len(r.SkipSnapshots) > 0):
		return refuse("Draft applies to a plain up only")
	case len(r.SkipSnapshots) > 0 && r.Action != Up:
		return refuse("SkipSnapshots applies to up only")
	case r.RemoveSnapshots && r.Action != Up && r.Action != Save:
		return refuse("RemoveSnapshots applies to up and save only")
	case r.RemoveSnapshots && len(r.Restore)+len(r.AcceptData) > 0:
		return refuse("RemoveSnapshots takes neither Restore nor AcceptData: nothing is deleted while data is recovered")
	case len(r.Restore) > 0 && r.Action != Up:
		return refuse("Restore applies to up only")
	case len(r.AcceptData) > 0 && r.Action != Up && r.Action != Start:
		return refuse("AcceptData applies to up and start only")
	case len(r.Restore) > 0 && (r.Rollback || r.NoDeps):
		return refuse("Restore takes neither Rollback nor NoDeps")
	case len(r.Restore) > 0 && len(r.Images) == 0:
		return refuse("Restore needs Images")
	}
	switch {
	case len(r.Images) == 0 && len(r.JobImages) == 0:
		return nil
	case r.Action != Up:
		return refuse("Images and JobImages apply to up only")
	case len(r.Images) == 0:
		return refuse("JobImages needs Images")
	case r.Pull != PullAsConfigured && r.Pull != PullNever:
		return refuse("Images are run as they are: Pull must be empty or never")
	}
	return nil
}

// pin puts the recorded images into the configuration. Every service that is
// deployed needs one: the others would run whatever their tags name now.
func (h *Host) pin(ev *evaluated) error {
	r := ev.request
	if !pinned(r) {
		return nil
	}
	refuse := func(why string) error { return &Error{Reason: ReasonInvalidRequest, Detail: detail(why, ev.values)} }
	var bad []string
	id := func(name, raw string) string {
		out, ok := imageIDForm(h.kind, raw)
		if !ok {
			bad = append(bad, name)
		}
		return out
	}
	deployed := deployedServices(ev.cfg, r)
	for _, name := range slices.Sorted(maps.Keys(r.Images)) {
		service := ev.cfg.Services[name]
		if service == nil {
			return refuse("Images names a service the recipe does not have: " + name)
		}
		if pin := id(name, r.Images[name]); deployed[name] {
			service.PinnedImage = pin
		}
	}
	for _, name := range slices.Sorted(maps.Keys(r.JobImages)) {
		job := ev.cfg.Jobs[name]
		if job == nil {
			return refuse("JobImages names a job the recipe does not have: " + name)
		}
		job.PinnedImage = id(name, r.JobImages[name])
	}
	if bad != nil {
		return refuse("not a whole image ID: " + strings.Join(bad, ", "))
	}
	var missing []string
	for name := range deployed {
		if ev.cfg.Services[name].PinnedImage == "" {
			missing = append(missing, name)
		}
	}
	if missing != nil {
		slices.Sort(missing)
		return refuse("Images needs an entry for every service that is deployed: " + strings.Join(missing, ", "))
	}
	return nil
}

// checkPinned refuses, before anything is changed, a hook job that would run
// without a recorded image, and recorded images that are not here.
func checkPinned(ctx context.Context, engine orchestrator.Engine, ev *evaluated, p *plan.Plan) error {
	if !pinned(ev.request) {
		return nil
	}
	var unnamed []string
	jobs := map[string]*config.Job{}
	var run func(string)
	run = func(name string) {
		job := ev.cfg.Jobs[name]
		if job == nil || job.Manual() || job.RunIn != "" || jobs[name] != nil {
			return
		}
		jobs[name] = job
		if job.PinnedImage == "" {
			unnamed = append(unnamed, name)
		}
		for _, dep := range job.AfterJobs {
			run(dep)
		}
	}
	for _, hook := range p.Hooks {
		if !hook.Manual {
			run(hook.Job)
		}
	}
	if unnamed != nil {
		slices.Sort(unnamed)
		return &Error{Reason: ReasonInvalidRequest, Detail: "JobImages needs an entry for every hook job that runs: " + strings.Join(unnamed, ", ")}
	}
	var gone []string
	here := func(what, image, platform string) error {
		id, err := engine.LocalImageID(ctx, image, platform)
		if err == nil && id == "" {
			if platform != "" {
				image += " for " + platform
			}
			gone = append(gone, what+" ("+image+")")
		}
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(ev.cfg.Services)) {
		if s := ev.cfg.Services[name]; s.PinnedImage != "" {
			if err := here("service "+name, s.PinnedImage, s.Platform); err != nil {
				return err
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(jobs)) {
		if err := here("job "+name, jobs[name].PinnedImage, ""); err != nil {
			return err
		}
	}
	if gone != nil {
		return &Error{Reason: ReasonImageUnavailable, Detail: cut("these images are not here: "+strings.Join(gone, ", "), MaxDetailBytes)}
	}
	return nil
}
