package web

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
)

// What a plan would change, and what a request that was sent was to change, as
// ui/plan-diff shows it.

type hostField struct {
	Name, Before, After string
	Redacted            bool
	// IDs are the image IDs behind Before and After, where those name images.
	IDs []string
	// Default is the host's default that After is, in words. Same marks one the
	// plan does not change, of which only that is shown.
	Default string
	Same    bool
	// BeforeExact and AfterExact are what the host reported, where Before and
	// After say a size as people write it.
	BeforeExact, AfterExact string
}

type hostChange struct {
	Verb, Kind, Name, Service string
	External                  bool
	// Detail is why a teardown keeps a volume or a network, or the file a
	// service is restarted for.
	Detail string
	Fields []hostField
	// File is set on a review, for a file that it changes.
	File *planFile
	// Container is the container as it is now, which only a recover's plan has.
	Container *hostContainer
}

// hostContainer tells containers of one service apart. Image is empty and
// Created zero when the engine did not say.
type hostContainer struct {
	Image, ID string
	Created   time.Time
}

// jobChanges are the jobs and save schedules that plan changes. They change no container.
func jobChanges(plan *agentapi.DeployPlan) []hostChange {
	var out []hostChange
	for _, j := range plan.GetJobs() {
		out = append(out, hostChange{Verb: j.Verb(), Kind: "job", Name: j.GetJob()})
	}
	for _, s := range plan.GetSaveSchedules() {
		out = append(out, hostChange{Verb: s.Verb(), Kind: "save schedule", Name: s.GetService()})
	}
	return out
}

// hostCommands are the commands of one job or snapshot block that differ from
// what the host last deployed or ran.
type hostCommands struct {
	Title string
	Items []*agentapi.PlannedCommand
}

// commandsOf groups a plan's commands by whose they are.
func commandsOf(plan *agentapi.DeployPlan) []hostCommands {
	var out []hostCommands
	for _, c := range plan.GetCommands().GetItems() {
		title := "job " + c.GetJob()
		if c.GetJob() == "" {
			title = "snapshot of service " + c.GetService()
		}
		i := slices.IndexFunc(out, func(g hostCommands) bool { return g.Title == title })
		if i < 0 {
			i, out = len(out), append(out, hostCommands{Title: title})
		}
		out[i].Items = append(out[i].Items, c)
	}
	return out
}

type hostHook struct {
	Phase, Job string
	Manual     bool
}

type hostAsk struct{ Service, Jobs string }

// First is whether the job runs before the containers change.
func (h hostHook) First() bool { return strings.HasPrefix(h.Phase, "before") }

// Check is whether the job checks the service before the old containers go.
func (h hostHook) Check() bool { return h.Phase == "check" }

// When is said in place of the status of a job around a stop or a start.
func (h hostHook) When() string { return hostdeploy.HookWhen(h.Phase) }

type planDiff struct {
	// ID starts the IDs of its parts.
	ID      string
	Changes []hostChange
	// Kept are resources the host leaves in place on purpose: those it plans
	// as keep, and the networks of a down.
	Kept   []hostChange
	Action hostdeploy.Action
	// Commands are of jobs and snapshot blocks.
	Commands        []hostCommands
	CommandsLeftOut uint32
	Hooks           []hostHook
	// Asks are the services that will be asked whether they may be stopped.
	Asks []hostAsk
	// Quiet counts what stays as it is.
	Quiet int
}

// planDiff is what plan, the plan of rec, changes. An image is named by its tag
// and version, as refs (deploys.ImageRefs of the stack's records) tell them;
// without them it is its ID.
func (h *deployPages) planDiff(rec *hostdeploy.Record, plan *agentapi.DeployPlan, refs map[[2]string]string) *planDiff {
	d := &planDiff{ID: "plan-" + rec.RequestID, Action: rec.ActionName(), Commands: commandsOf(plan), CommandsLeftOut: plan.GetCommands().GetLeftOut()}
	planned := deploys.ImagesOf(rec)
	// refOf is what the service's image with this ID was deployed as.
	refOf := func(service, id string) string {
		short := hostdeploy.ShortImageID(id)
		if image := planned[service]; short != "" && image.ID == short && !deploys.BareImage(image.Ref) {
			return image.Ref
		}
		return refs[[2]string{service, short}]
	}
	for _, c := range plan.GetChanges() {
		if c.GetVerb() == "none" {
			d.Quiet++
			continue
		}
		ch := hostChange{Verb: c.GetVerb(), Kind: c.GetResource().GetKind(), Name: c.GetResource().GetName(), Service: c.GetResource().GetService(), External: c.GetExternal(), Detail: c.GetDetail()}
		// A restart for bound files names them in place of the reason.
		named := ch.Kind == "container" && ch.Verb != "keep" && ch.Detail != ""
		for _, f := range c.GetFields() {
			if f.GetName() == "reason" && named {
				continue
			}
			field := hostField{Name: fieldLabel(f.GetName()), Before: f.GetBefore(), After: f.GetAfter(), Redacted: f.GetRedacted()}
			if f.GetName() == "image_id" || f.GetName() == "image" {
				field.nameImages(rec, func(id string) string { return refOf(ch.Service, id) })
			}
			field.sizes(f.GetName())
			ch.Fields = append(ch.Fields, field)
		}
		ch.addDefaults(c)
		ch.oneImage()
		if info := c.GetContainer(); info != nil {
			ch.Container = &hostContainer{Image: info.GetImage(), ID: info.GetId()}
			if ref := refOf(ch.Service, info.GetImage()); deploys.BareImage(info.GetImage()) && ref != "" {
				ch.Container.Image = ref
			}
			if info.GetCreated() != nil {
				ch.Container.Created = info.GetCreated().AsTime()
			}
		}
		// keep is retained on purpose. A recover's kept containers are its choice,
		// and are listed with the rest.
		if ch.Verb == "keep" && rec.Recover() == "" {
			d.Kept = append(d.Kept, ch)
		} else {
			d.Changes = append(d.Changes, ch)
		}
	}
	d.Changes = append(d.Changes, jobChanges(plan)...)
	for _, hk := range plan.GetHooks() {
		d.Hooks = append(d.Hooks, hostHook{Phase: hk.GetPhase(), Job: hk.GetJob(), Manual: hk.GetManual()})
	}
	for _, a := range plan.GetAsks() {
		d.Asks = append(d.Asks, hostAsk{Service: a.GetService(), Jobs: strings.Join(a.GetJobs(), ", ")})
	}
	return d
}

// nameImages puts the tag and version of each image in place of its ID, which
// IDs keeps. Two images of one name are told apart by the start of their ID.
func (f *hostField) nameImages(rec *hostdeploy.Record, refOf func(id string) string) {
	name := func(value string) string {
		short := hostdeploy.ShortImageID(value)
		if !deploys.BareImage(value) && f.Name == "image" {
			return value
		}
		ref, version := shortDigestRef(refOf(value)), rec.Versions[short]
		if strings.HasSuffix(ref, ":"+version) {
			version = ""
		}
		return cmp.Or(strings.Trim(ref+" · "+version, " ·"), short)
	}
	before, after := name(f.Before), name(f.After)
	for _, side := range []struct {
		shown *string
		name  string
	}{{&f.Before, before}, {&f.After, after}} {
		id := *side.shown
		if side.name == "" || side.name == id {
			continue
		}
		f.IDs = append(f.IDs, id)
		*side.shown = side.name
		if before == after {
			*side.shown += " · " + hostdeploy.ShortImageID(id)
		}
	}
}

// addDefaults says which of the change's settings are the host's defaults, and
// lists those of a new container that no field tells.
func (c *hostChange) addDefaults(planned *agentapi.PlannedChange) {
	if c.Verb != "create" && c.Verb != "recreate" && c.Verb != "run" {
		return
	}
	for _, d := range planned.GetDefaults() {
		i := slices.IndexFunc(planned.GetFields(), func(f *agentapi.PlannedField) bool { return f.GetName() == d.GetName() && f.GetHostDefault() })
		if i >= 0 {
			c.Fields[i].Default = d.GetAfter()
			continue
		}
		c.Fields = append(c.Fields, hostField{Name: fieldLabel(d.GetName()), Default: d.GetAfter(), Same: true})
	}
}

// oneImage leaves out the image's ID where the image itself is told to change:
// both have the same names.
func (c *hostChange) oneImage() {
	image := slices.IndexFunc(c.Fields, func(f hostField) bool { return f.Name == "image" })
	id := slices.IndexFunc(c.Fields, func(f hostField) bool { return f.Name == "image_id" })
	if image >= 0 && id >= 0 && len(c.Fields[id].IDs) > 0 && c.Fields[id].Before != c.Fields[id].After && c.Fields[image].Before != c.Fields[image].After {
		c.Fields[image].IDs = c.Fields[id].IDs
		c.Fields = slices.Delete(c.Fields, id, id+1)
	}
}

// sizes says the bytes of a memory setting, named as Dill does, in words.
func (f *hostField) sizes(name string) {
	if name == "memLimit" || name == "memReservation" {
		f.Before, f.BeforeExact = sizeWords(f.Before)
		f.After, f.AfterExact = sizeWords(f.After)
	}
}

// sizeWords says a number of bytes in the largest unit that holds it with at
// most two decimals, so that it is never rounded, and gives the number itself as
// the exact value. What is no such number stays as reported.
func sizeWords(reported string) (words, exact string) {
	n, err := strconv.ParseInt(reported, 10, 64)
	if err != nil || n < 1<<10 {
		return reported, ""
	}
	for i, unit := range []string{"GiB", "MiB", "KiB"} {
		size := int64(1) << (30 - 10*i)
		if n >= size && n%size*100%size == 0 {
			return strconv.FormatFloat(float64(n)/float64(size), 'f', -1, 64) + " " + unit, reported + " bytes"
		}
	}
	return reported + " bytes", ""
}
