package deploys

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/updates"
	"github.com/umayr/brine/internal/webhooks"
)

// A stack's images updated by its rule. The schedule queue starts each change
// (internal/webhooks/autoupdate.go), which is the stack's ordinary unattended
// update. One to a later tag plans the recipe with that tag in it, and writes it
// only when the plan holds nothing else and is about to be sent.

// RuleStop is why a rule left an update to a person. Reason is a fixed word.
type RuleStop struct{ Reason string }

func (e *RuleStop) Error() string { return "the update is left to a person: " + e.Reason }

func ruleStop(reason string) error { return &RuleStop{reason} }

// WaitingUpdate is a version a rule has not taken yet, as it has not been out
// long enough.
type WaitingUpdate struct {
	Service string `json:"service"`
	// Step is "same" for a newer image of the tag the service runs, else the
	// step to the later tag in Image.
	Step  string `json:"step"`
	Image string `json:"image"`
	// Since is when Brine first saw it.
	Since time.Time `json:"since"`
	Until time.Time `json:"until"`
}

// Tag is the later tag that waits, or "" for a newer image of the same one.
func (w WaitingUpdate) Tag() string {
	if w.Step == webhooks.StepSame {
		return ""
	}
	_, tag, _ := updates.Tagged(w.Image)
	return tag
}

// WaitDays is how long the rule waits.
func (s *Service) WaitDays(own *int) int {
	if own != nil {
		return *own
	}
	if c := s.Updates(); c != nil {
		return c.DefaultWait()
	}
	return 0
}

// ruleWait is how long the stack's rule waits, 0 without one. It tells the
// checker whether to ask about versions offered before the newest.
func (s *Service) ruleWait(ctx context.Context, st updates.Stack) int {
	hooks := s.webhooks()
	if hooks == nil {
		return 0
	}
	t, err := hooks.UpdateRule(ctx, webhooks.StackID(st.Name, st.Created))
	if err != nil || t == nil {
		return 0
	}
	return s.WaitDays(t.WaitDays)
}

// Offers is what the last check of a stack holds for its rule.
type Offers struct {
	// Due are best first: a later tag before a newer image of the same one, and
	// a minor step before a patch.
	Due     []webhooks.UpdateChange
	Waiting []WaitingUpdate
	// confirm is, for a change made after a wait, what the registry has to still
	// say of each of its images, by the change's Key.
	confirm map[string][]updates.Service
}

// Offers reads the stack's last check for its rule. It asks nobody. Nothing is due
// while checks are off or the stack's current deploy has not been checked.
func (s *Service) Offers(st *store.Stack, t webhooks.Trigger) (out Offers) {
	out = Offers{confirm: map[string][]updates.Service{}, Waiting: []WaitingUpdate{}}
	wait := s.WaitDays(t.WaitDays)
	c := s.Updates()
	if c == nil || !c.Enabled() || c.Err() != nil {
		return out
	}
	r, ok := c.Result(checkedStack(st))
	deployed, err := s.DeployedImages(st)
	if !ok || r.Note != "" || err != nil {
		return out
	}
	// ripe says whether ref's digest has waited long enough, and lists it as
	// waiting when show and it has not.
	ripe := func(service, step, ref, digest string, show bool) bool {
		if wait == 0 {
			return true
		}
		since := c.FirstSeen(ref, digest)
		until := since.AddDate(0, 0, wait)
		if !time.Now().Before(until) {
			return true
		}
		if show {
			out.Waiting = append(out.Waiting, WaitingUpdate{Service: service, Step: step, Image: ref, Since: since.UTC(), Until: until.UTC()})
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
	for _, found := range r.Services {
		if kept[found.Service] || found.State == updates.NotRunning {
			continue
		}
		if slices.Contains(steps, webhooks.StepSame) {
			switch {
			case found.State == updates.Available:
				if ripe(found.Service, webhooks.StepSame, found.Image, found.Digest, true) {
					same.Images = append(same.Images, found.Service+" "+found.Image+"@"+found.Digest)
					sameImages = append(sameImages, found)
				}
			case found.State == updates.CannotTell:
				blind = true
				if !found.Passing() {
					unclear.Images = append(unclear.Images, found.Service+" "+found.Image)
				}
			}
		}
		if found.Versions == nil {
			continue
		}
		later := []string{webhooks.StepMinor, webhooks.StepPatch}
		if found.Versions.State == updates.CannotTell && !found.Versions.Passing() && (slices.Contains(steps, later[0]) || slices.Contains(steps, later[1])) {
			unclear.Images = append(unclear.Images, found.Service+" "+found.Image+" versions")
		}
		for _, step := range later {
			if !slices.Contains(steps, step) {
				continue
			}
			// The newest, else one offered before it that has waited.
			earlier := slices.DeleteFunc(slices.Clone(found.Versions.Past), func(n updates.Newer) bool { return !n.Listed })
			for i, n := range slices.Concat(found.Versions.Newer, earlier) {
				to, ok := Retag(found.Image, n.Tag, n.Digest)
				if n.Step != step || !ok || !ripe(found.Service, step, to, n.Digest, i < len(found.Versions.Newer)) {
					continue
				}
				change := webhooks.UpdateChange{Step: step, Service: found.Service, From: found.Image, To: to, Images: []string{found.Service + " " + to}}
				out.Due = append(out.Due, change)
				// A pinned digest is written with the tag, so it cannot move.
				if wait > 0 && !strings.Contains(to, "@") {
					out.confirm[change.Key()] = []updates.Service{{Service: found.Service, Image: to, Digest: n.Digest, ImageID: found.ImageID}}
				}
				break
			}
		}
	}
	// An update of the same tags pulls for every service, or after a wait for
	// those that have waited.
	if len(same.Images) > 0 && !blind {
		out.Due = append(out.Due, same)
		if wait > 0 {
			out.confirm[same.Key()] = sameImages
		}
	}
	if len(unclear.Images) > 0 {
		out.Due = append(out.Due, unclear)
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

// RuleUpdate makes one change of a stack's rule as its unattended update, or
// refuses with a RuleStop. before is run once the plan is made.
func (s *Service) RuleUpdate(ctx context.Context, name, by string, rule webhooks.Trigger, change webhooks.UpdateChange, before func() error) (hostdeploy.AutomateResult, error) {
	var none hostdeploy.AutomateResult
	st, err := s.stacks.Get(name)
	if err != nil {
		return none, err
	}
	offers := s.Offers(st, rule)
	switch {
	case st.Approval != nil && st.Approval.Required:
		return none, ruleStop("approval_needed")
	case st.Git != nil:
		return none, ruleStop("from_git")
	case !slices.ContainsFunc(offers.Due, func(c webhooks.UpdateChange) bool { return c.Key() == change.Key() }):
		return none, hostdeploy.ErrNothingToUpdate
	case change.Step == webhooks.StepUnclear:
		return none, ruleStop("check_cannot_tell")
	}
	if err := s.leaveStopped(ctx, st); err != nil {
		return none, err
	}
	// A tag that moved since the check has not waited, so it is asked once more.
	// A host or a registry that does not answer is tried again in the same
	// window.
	confirm := offers.confirm[change.Key()]
	for _, c := range confirm {
		switch still, err := s.updates.Still(ctx, checkedStack(st), c.Service, c.Image, c.Digest, c.ImageID); {
		case errors.Is(err, updates.ErrHost):
			return none, ruleStop("host_unavailable")
		case errors.Is(err, updates.ErrRegistry):
			return none, ruleStop("registry_unavailable")
		case !still:
			return none, hostdeploy.ErrNothingToUpdate
		}
	}
	edit := recipeEdit{s: s, stack: st, change: change}
	defer edit.release()
	send := before
	if change.Step != webhooks.StepSame {
		send = func() error {
			if err := edit.hold(ctx); err != nil {
				return err
			}
			return before()
		}
	}
	out, err := s.unattendedUpdate(ctx, name, by, func(u *Update) error {
		if err := s.ruleMayStart(st, u.In.Host, u.probe); err != nil {
			return err
		}
		if len(u.Pulls.Platform) > 0 {
			return ruleStop("image_not_pulled")
		}
		if change.Step != webhooks.StepSame {
			if err := edit.plan(u); err != nil {
				return err
			}
		} else if len(confirm) > 0 {
			onlyPull(&u.Pulls, confirm)
		}
		u.In.Check = func(rec *hostdeploy.Record) error {
			edit.planned = rec
			return rulePlan(rec, change.Service)
		}
		return nil
	}, send)
	if edit.written && !out.Sent {
		edit.release()
		s.PutBackUpdate(ctx, name, change)
	}
	return out, err
}

// ruleMayStart refuses a stack whose last deploy did not succeed or went back,
// and one the plan of which, as it is, is not empty: a tag that moved on the host
// is no change of the stack's.
func (s *Service) ruleMayStart(st *store.Stack, host string, probe *hostdeploy.Record) error {
	records, err := s.Requests.Store.ListSince(st.Name, st.CreatedAt)
	if err != nil {
		return err
	}
	last := hostdeploy.RunningNow(records)
	switch {
	case last == nil || last.Host != host || !last.Succeeded():
		return ruleStop("last_deploy_failed")
	case last.GoBack != "" || last.Base != "":
		return ruleStop("went_back")
	}
	plan, err := hostdeploy.PlanOf(probe)
	if err != nil {
		return err
	}
	if !plansOnly(plan, "") {
		return ruleStop("undeployed_changes")
	}
	return nil
}

// rulePlan refuses a plan that holds more than the update explains. The expired
// snapshots it deletes are no more than that: the recipe says how many to keep.
func rulePlan(rec *hostdeploy.Record, service string) error {
	plan, err := hostdeploy.PlanOf(rec)
	if err != nil {
		return err
	}
	if !plansOnly(plan, service) {
		return ruleStop("plan_has_more")
	}
	return nil
}

// plansOnly reports whether the plan changes nothing but images: with a service,
// that service's container for another image reference, and without one,
// containers whose tag names another image and what depends on them. Jobs the
// recipe runs with every deploy are no change.
func plansOnly(plan *agentapi.DeployPlan, service string) bool {
	return !slices.ContainsFunc(plan.GetChanges(), func(c *agentapi.PlannedChange) bool {
		res, verb := c.GetResource(), c.GetVerb()
		switch {
		case verb == "none", verb == "keep", res.GetKind() == "image" && verb == "pull":
			return false
		case res.GetKind() != "container" || len(c.GetFields()) == 0:
			return true
		case service != "" && (res.GetService() != service || verb != "recreate"):
			return true
		case verb != "recreate" && verb != "restart":
			return true
		}
		return slices.ContainsFunc(c.GetFields(), func(f *agentapi.PlannedField) bool {
			switch name := f.GetName(); name {
			case "image_id":
				return false
			case "reason":
				return service != ""
			// Dill's hash of the configuration covers the reference. The plan of
			// the stack as it was has shown that nothing else differs.
			case "image", "config_hash", "secret_references":
				return service == ""
			default:
				return service == "" || !strings.HasPrefix(name, "secret.")
			}
		})
	})
}

// SettleRuleUpdate puts the recipe back when a rule's deploy left the containers
// as they were.
func (s *Service) SettleRuleUpdate(ctx context.Context, rec *hostdeploy.Record, change webhooks.UpdateChange) {
	if rec != nil && rec.LeftNoChange() {
		s.PutBackUpdate(ctx, rec.Stack, change)
	}
}
