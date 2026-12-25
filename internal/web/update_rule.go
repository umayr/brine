package web

import (
	"context"
	"errors"
	"log"
	"slices"
	"strings"
	"sync"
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

func (e *RuleStop) Error() string { return ruleReason(e.Reason) }

func ruleStop(reason string) error { return &RuleStop{reason} }

var ruleReasons = map[string]string{
	"approval_needed":           "The stack needs a second person, and a rule is not one.",
	"from_git":                  "The stack is from Git, so the change belongs in the repository.",
	"undeployed_changes":        "The stack holds changes that are not deployed, or its containers were changed outside Brine. Plan it to see them.",
	"last_deploy_failed":        "The last deploy did not succeed. Deploy the stack once.",
	"agent_source_not_planned":  "An agent wrote the stack's source, and nobody has applied a plan of it yet. Press Plan.",
	"repository_moved":          "The stack's repository has another address, branch or folder, and nobody has applied a plan of the stack since. Press Plan.",
	"agent_source_unknown":      "Whether an agent wrote the stack's source cannot be read.",
	"went_back":                 "The stack was taken back to an earlier deploy. Deploy it once for updates to go on.",
	webhooks.ReasonStackStopped: "The stack is stopped or has no containers, so it was left as it is. Press Update on the stack's page.",
	"check_cannot_tell":         "The check cannot tell whether an image is newer.",
	"registry_unavailable":      "The registry could not be asked again before the pull.",
	"image_not_plain":           "The stack file does not write this image as one string of this service alone, so change it by hand.",
	"plan_has_more":             "The plan would change more than this service's image and container.",
	"image_not_pulled":          "The host's agent cannot pull this image beforehand, so what would change is not known.",
	"rollback_unsupported":      "The host cannot roll this deploy back, and the stack asks for it.",
	"unresolved_request":        "An earlier request on this stack has no confirmed outcome. Inspect it below.",
	"plan_refused":              "Dill refused the plan. Press Update on the stack's page to see why.",
	"deploy_refused":            "It was refused before anything was sent. Press Update on the stack's page to see why.",
	"admission_denied":          "The stack or its target did not admit it. Save the rule again.",
	"trigger_target_changed":    "The stack's target changed. Save the rule again.",
}

func ruleReason(reason string) string {
	if why, ok := ruleReasons[reason]; ok {
		return why
	}
	return backupReason(&webhooks.IncomingRequest{Reason: reason})
}

// waitingUpdate is a version a rule has not taken yet, as it has not been out
// long enough.
type waitingUpdate struct {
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
// checker whether to ask about versions offered before the newest.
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
	// confirm is, for a change made after a wait, what the registry has to still
	// say of each of its images, by the change's Key.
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
	out = ruleOffers{confirm: map[string][]updates.Service{}, waiting: []waitingUpdate{}}
	wait := h.waitDays(t.WaitDays)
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
		if wait == 0 {
			return true
		}
		since := c.FirstSeen(ref, digest)
		until := since.AddDate(0, 0, wait)
		if !time.Now().Before(until) {
			return true
		}
		if show {
			out.waiting = append(out.waiting, waitingUpdate{Service: service, Step: step, Image: ref, Since: since.UTC(), Until: until.UTC()})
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
			// The newest, else one offered before it that has waited.
			earlier := slices.DeleteFunc(slices.Clone(s.Versions.Past), func(n updates.Newer) bool { return !n.Listed })
			for i, n := range slices.Concat(s.Versions.Newer, earlier) {
				to, ok := retag(s.Image, n.Tag, n.Digest)
				if n.Step != step || !ok || !ripe(s.Service, step, to, n.Digest, i < len(s.Versions.Newer)) {
					continue
				}
				change := webhooks.UpdateChange{Step: step, Service: s.Service, From: s.Image, To: to, Images: []string{s.Service + " " + to}}
				out.due = append(out.due, change)
				// A pinned digest is written with the tag, so it cannot move.
				if wait > 0 && !strings.Contains(to, "@") {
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
		if wait > 0 {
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

// AutomateRuleUpdate makes one change of a stack's rule as its unattended
// update, or refuses with a RuleStop. before is run once the plan is made, as in
// AutomateUnattendedUpdate.
func (h *Handler) AutomateRuleUpdate(ctx context.Context, name, actor string, rule webhooks.Trigger, change webhooks.UpdateChange, before func() error) (hostdeploy.AutomateResult, error) {
	var none hostdeploy.AutomateResult
	st, err := h.store.Get(name)
	if err != nil {
		return none, err
	}
	offers := h.ruleOffers(st, rule)
	switch {
	case st.Approval != nil && st.Approval.Required:
		return none, ruleStop("approval_needed")
	case st.Git != nil:
		return none, ruleStop("from_git")
	case !slices.ContainsFunc(offers.due, func(c webhooks.UpdateChange) bool { return c.Key() == change.Key() }):
		return none, hostdeploy.ErrNothingToUpdate
	case change.Step == webhooks.StepUnclear:
		return none, ruleStop("check_cannot_tell")
	}
	switch why, _ := h.UpdateState(ctx, st); why {
	case StackNotRead:
		return none, ruleStop("host_unavailable")
	case StackStopped, StackNoContainers:
		return none, ruleStop(webhooks.ReasonStackStopped)
	}
	// A tag that moved since the check has not waited, so it is asked once more.
	// A host or a registry that does not answer is tried again in the same
	// window.
	confirm := offers.confirm[change.Key()]
	for _, s := range confirm {
		switch still, err := h.imageUpdates.checker.Still(ctx, updateStack(st), s.Service, s.Image, s.Digest, s.ImageID); {
		case errors.Is(err, updates.ErrHost):
			return none, ruleStop("host_unavailable")
		case errors.Is(err, updates.ErrRegistry):
			return none, ruleStop("registry_unavailable")
		case !still:
			return none, hostdeploy.ErrNothingToUpdate
		}
	}
	edit := recipeEdit{h: h, stack: st, actor: actor, change: change}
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
	out, err := h.automateUpdate(ctx, name, actor, func(probe *hostdeploy.Record, in *hostdeploy.PlanInput, pulls *hostdeploy.UpdatePulls) error {
		if err := h.ruleMayStart(st, in.Host, probe); err != nil {
			return err
		}
		if len(pulls.Platform) > 0 {
			return ruleStop("image_not_pulled")
		}
		if change.Step != webhooks.StepSame {
			if err := edit.plan(probe, in, pulls); err != nil {
				return err
			}
		} else if len(confirm) > 0 {
			onlyPull(pulls, confirm)
		}
		in.Check = func(rec *hostdeploy.Record) error {
			edit.planned = rec
			return rulePlan(rec, change.Service)
		}
		return nil
	}, send)
	if edit.written && !out.Sent {
		edit.release()
		h.PutBackUpdate(ctx, name, actor, change)
	}
	return out, err
}

// ruleMayStart refuses a stack whose last deploy did not succeed or went back,
// and one the plan of which, as it is, is not empty: a tag that moved on the host
// is no change of the stack's.
func (h *Handler) ruleMayStart(st *store.Stack, host string, probe *hostdeploy.Record) error {
	records, err := h.hostDeploy.Store.ListSince(st.Name, st.CreatedAt)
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

// recipeEdit is the change of one image in a stack's recipe that is planned
// before it is written.
type recipeEdit struct {
	h       *Handler
	stack   *store.Stack
	actor   string
	change  webhooks.UpdateChange
	planned *hostdeploy.Record

	file, old, new string
	written        bool
	unlock         func()
}

// plan has in read the recipe as changed, and pulls only the new image.
func (e *recipeEdit) plan(probe *hostdeploy.Record, in *hostdeploy.PlanInput, pulls *hostdeploy.UpdatePulls) error {
	plan, err := hostdeploy.PlanOf(probe)
	if err != nil {
		return err
	}
	var used []string
	for _, image := range plan.GetImages().GetItems() {
		if image.GetReference() == e.change.From {
			used = append(append(used, image.GetServices()...), image.GetJobs()...)
			// A service's own data is saved with it, before the update.
			for _, s := range image.GetSnapshots() {
				if s != e.change.Service {
					used = append(used, s)
				}
			}
		}
	}
	at := slices.IndexFunc(pulls.Images, func(p hostdeploy.Pull) bool { return p.Ref == e.change.From })
	files, err := e.h.pklFiles(e.stack)
	if err != nil {
		return ErrHostSource
	}
	places, one := imageString(files, e.change.From)
	// Written twice, it could not be told apart to be put back.
	there, _ := imageString(files, e.change.To)
	if !one || len(there) > 0 || at < 0 || !slices.Equal(used, []string{e.change.Service}) {
		return ruleStop("image_not_plain")
	}
	e.file = places[0].File
	e.old = files[e.file]
	e.new = strings.Replace(e.old, `"`+e.change.From+`"`, `"`+e.change.To+`"`, 1)
	in.Source = e.source()
	in.WriteSource = e.write
	*pulls = hostdeploy.UpdatePulls{Images: []hostdeploy.Pull{{Ref: e.change.To, Platform: pulls.Images[at].Platform}}, Users: map[string][]string{e.change.To: {e.change.Service}}}
	return nil
}

func (e *recipeEdit) source() hostdeploy.Source {
	return hostdeploy.Source{Kind: "workspace", Archive: e.h.workspaceArchive(e.stack, nil, map[string]string{e.file: e.new})}
}

// hold takes the stack from other changes until the recipe is written, and
// refuses when its files are no longer those that were planned.
func (e *recipeEdit) hold(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	unlock, err := e.h.LockStack(ctx, e.stack.Name)
	if err != nil {
		return err
	}
	e.unlock = sync.OnceFunc(unlock)
	now, err := e.h.editorReadFile(e.stack.Name, e.file)
	if err != nil {
		return ErrHostSource
	}
	digest, err := hostdeploy.ArchiveDigest(e.source())
	if err != nil {
		return err
	}
	if now != e.old || digest != e.planned.ArchiveDigest {
		return ruleStop("undeployed_changes")
	}
	return nil
}

func (e *recipeEdit) release() {
	if e.unlock != nil {
		e.unlock()
	}
}

func (e *recipeEdit) write() (string, error) {
	defer e.release()
	e.written = true
	return e.h.saveRecipe(e.stack.Name, e.file, e.new, e.actor)
}

// saveRecipe writes one file of a stack for actor, and keeps the source as a
// saved change of version does. It returns the revision that holds it, if any.
// The caller holds the stack.
func (h *Handler) saveRecipe(name, file, content, actor string) (string, error) {
	if err := h.editorWriteFile(name, file, content); err != nil {
		return "", err
	}
	st, err := h.store.Get(name)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if status := h.checkpointSaved(ctx, st, actor); status != "" {
		log.Printf("update rule of %s: %s", name, checkpointWarning(status))
	}
	return h.RetainedRevisionOf(ctx, st), nil
}

// PutBackUpdate writes the image that a rule's change replaced into the recipe
// again. A recipe that no longer holds the change is left as it is.
func (h *Handler) PutBackUpdate(ctx context.Context, name, actor string, change webhooks.UpdateChange) {
	if change.To == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	err := func() error {
		unlock, err := h.LockStack(ctx, name)
		if err != nil {
			return err
		}
		defer unlock()
		st, err := h.store.Get(name)
		if err != nil || st.Git != nil {
			return err
		}
		files, err := h.pklFiles(st)
		if err != nil {
			return err
		}
		places, one := imageString(files, change.To)
		if !one {
			return errors.New("the recipe was changed since")
		}
		file := places[0].File
		_, err = h.saveRecipe(name, file, strings.Replace(files[file], `"`+change.To+`"`, `"`+change.From+`"`, 1), actor)
		return err
	}()
	// The stack then holds a change that is not deployed, which its rule stops at.
	if err != nil {
		log.Printf("update rule of %s: the recipe was not put back: %v", name, err)
	}
}

// SettleRuleUpdate puts the recipe back when a rule's deploy left the containers
// as they were.
func (h *Handler) SettleRuleUpdate(ctx context.Context, actor string, rec *hostdeploy.Record, change webhooks.UpdateChange) {
	if rec != nil && rec.LeftNoChange() {
		h.PutBackUpdate(ctx, rec.Stack, actor, change)
	}
}
