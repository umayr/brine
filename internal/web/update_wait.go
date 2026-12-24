package web

// How long an update rule waits before it takes a new version: its own number
// of days, else the default in Settings.

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/updates"
	"github.com/umayr/brine/internal/webhooks"
)

// waitingUpdate is a version a rule has not taken yet, as it has not been out
// long enough.
type waitingUpdate struct {
	Service string `json:"service"`
	// Step is "same" for a newer image of the tag the service runs, else the
	// step to the later tag in Image.
	Step  string `json:"step"`
	Image string `json:"image"`
	// Since is when the image says it was made where Published, else when Brine
	// first saw it.
	Since     time.Time `json:"since"`
	Published bool      `json:"published"`
	Until     time.Time `json:"until"`
}

// Tag is the later tag that waits, or "" for a newer image of the same one.
func (w waitingUpdate) Tag() string {
	if w.Step == webhooks.StepSame {
		return ""
	}
	return imageTag(w.Image)
}

// waitDays is how long the rule waits.
func (h *Handler) waitDays(own *int) int {
	if own != nil {
		return *own
	}
	if c := h.imageUpdates.checker; c != nil {
		return c.DefaultWait()
	}
	return 0
}

// stackWait is how long the stack's rule waits, 0 without one. It tells the
// checker whether to ask when images were made.
func (h *Handler) stackWait(ctx context.Context, s updates.Stack) int {
	if h.webhooks == nil {
		return 0
	}
	t, err := h.webhooks.UpdateRule(ctx, webhooks.StackID(s.Name, s.Created))
	if err != nil || t == nil {
		return 0
	}
	return h.waitDays(t.WaitDays)
}

// ruleOffers is what the last check of a stack holds for its rule.
type ruleOffers struct {
	due     []webhooks.UpdateChange
	waiting []waitingUpdate
	// wait is the rule's days. confirm is, for a change made after a wait, what
	// the registry has to still say of each of its images, by the change's Key.
	wait    int
	confirm map[string][]updates.Service
}

// DueUpdates are what the stack's last check offers the rule, best first: a
// later tag before a newer image of the same one, and a minor step before a
// patch. It asks nobody. Nothing is due while checks are off or the stack's
// current deploy has not been checked.
func (h *Handler) DueUpdates(st *store.Stack, t webhooks.Trigger) []webhooks.UpdateChange {
	return h.ruleOffers(st, t).due
}

func (h *Handler) ruleOffers(st *store.Stack, t webhooks.Trigger) (out ruleOffers) {
	out = ruleOffers{wait: h.waitDays(t.WaitDays), confirm: map[string][]updates.Service{}, waiting: []waitingUpdate{}}
	c := h.imageUpdates.checker
	if c == nil || !c.Enabled() || c.Err() != nil {
		return out
	}
	r, ok := c.Result(updateStack(st))
	deployed, err := updateSource{h}.Deploy(updateStack(st))
	if !ok || r.Note != "" || err != nil {
		return out
	}
	// ripe says whether ref's digest has waited long enough, and lists it as
	// waiting when show and it has not.
	ripe := func(service, step, ref, digest string, show bool) bool {
		if out.wait == 0 {
			return true
		}
		since, published, seen := c.Age(ref, digest)
		if !seen {
			return false
		}
		until := since.AddDate(0, 0, out.wait)
		if !time.Now().Before(until) {
			return true
		}
		if show {
			out.waiting = append(out.waiting, waitingUpdate{Service: service, Step: step, Image: ref, Since: since.UTC(), Published: published, Until: until.UTC()})
		}
		return false
	}
	// The recipe says that these stay as they are.
	kept := map[string]bool{}
	for _, image := range deployed.Images {
		_, _, tagged := updates.Tagged(image.Reference)
		kept[image.Service] = image.Never || !tagged
	}
	steps := t.Steps
	same := webhooks.UpdateChange{Step: webhooks.StepSame}
	var sameImages []updates.Service
	unclear := webhooks.UpdateChange{Step: webhooks.StepUnclear}
	blind := false
	for _, s := range r.Services {
		if kept[s.Service] || s.State == updates.NotRunning {
			continue
		}
		if slices.Contains(steps, webhooks.StepSame) {
			switch {
			case s.State == updates.Available:
				if ripe(s.Service, webhooks.StepSame, s.Image, s.Digest, true) {
					same.Images = append(same.Images, s.Service+" "+s.Image+"@"+s.Digest)
					sameImages = append(sameImages, s)
				}
			case s.State == updates.CannotTell:
				blind = true
				if !s.Passing() {
					unclear.Images = append(unclear.Images, s.Service+" "+s.Image)
				}
			}
		}
		if s.Versions == nil {
			continue
		}
		later := []string{webhooks.StepMinor, webhooks.StepPatch}
		if s.Versions.State == updates.CannotTell && !s.Versions.Passing() && (slices.Contains(steps, later[0]) || slices.Contains(steps, later[1])) {
			unclear.Images = append(unclear.Images, s.Service+" "+s.Image+" versions")
		}
		for _, step := range later {
			if !slices.Contains(steps, step) {
				continue
			}
			// The newest, else the one offered before it that has waited.
			for i, n := range slices.Concat(s.Versions.Newer, s.Versions.Also) {
				to, ok := retag(s.Image, n.Tag, n.Digest)
				if n.Step != step || !ok || !ripe(s.Service, step, to, n.Digest, i < len(s.Versions.Newer)) {
					continue
				}
				change := webhooks.UpdateChange{Step: step, Service: s.Service, From: s.Image, To: to, Images: []string{s.Service + " " + to}}
				out.due = append(out.due, change)
				// A pinned digest is written with the tag, so it cannot move.
				if out.wait > 0 && !strings.Contains(to, "@") {
					out.confirm[change.Key()] = []updates.Service{{Service: s.Service, Image: to, Digest: n.Digest, ImageID: s.ImageID}}
				}
				break
			}
		}
	}
	// An update of the same tags pulls for every service, or after a wait for
	// those that have waited.
	if len(same.Images) > 0 && !blind {
		out.due = append(out.due, same)
		if out.wait > 0 {
			out.confirm[same.Key()] = sameImages
		}
	}
	if len(unclear.Images) > 0 {
		out.due = append(out.due, unclear)
	}
	return out
}

// onlyPull leaves of pulls the images that have waited, so that none is fetched
// that has not.
func onlyPull(pulls *hostdeploy.UpdatePulls, ripe []updates.Service) {
	held := func(ref string) bool {
		return !slices.ContainsFunc(ripe, func(s updates.Service) bool { return s.Image == ref })
	}
	pulls.Images = slices.DeleteFunc(pulls.Images, func(p hostdeploy.Pull) bool { return held(p.Ref) })
	for ref := range pulls.Users {
		if held(ref) {
			delete(pulls.Users, ref)
		}
	}
}
