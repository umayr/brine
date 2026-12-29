package host

import (
	"slices"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/plan"
)

// Limits on [Plan.Commands].
const (
	MaxCommandBytes = 4096
	MaxPlanCommands = 100
)

// PlanCommand is one command of a job or of a service's snapshot block that is
// not the one this host last deployed or ran. It is as written in the recipe,
// as a service's command is in [Field]: nothing is hidden in it.
type PlanCommand struct {
	// Job or Service is whose it is.
	Job     string `json:",omitempty"`
	Service string `json:",omitempty"`
	// Name is "entrypoint", "command", "save", "restore" or "remove".
	Name string
	// Before is empty when the host recorded none, and After when the recipe
	// no longer has it.
	Before string `json:",omitempty"`
	After  string `json:",omitempty"`
	// Cut means Before or After is only its first [MaxCommandBytes].
	Cut bool `json:",omitempty"`
}

// commandRecord is a command as last deployed or run: the start of its text,
// and a keyed hash of all of it, which says whether it changed.
type commandRecord struct {
	Job     string `json:"job,omitempty"`
	Service string `json:"service,omitempty"`
	Name    string `json:"name"`
	Text    string `json:"text"`
	Sum     string `json:"sum"`
	Cut     bool   `json:"cut,omitempty"`
}

func (c commandRecord) is(job, service, name string) bool {
	return c.Job == job && c.Service == service && c.Name == name
}

func (h *Host) commandRecord(c plan.Command) commandRecord {
	text := cut(c.Text, MaxCommandBytes)
	return commandRecord{Job: c.Job, Service: c.Service, Name: c.Name, Text: text, Sum: h.state.Sign([]byte(c.Text)), Cut: len(text) < len(c.Text)}
}

// planCommands compares the commands of the jobs that include accepts, and of
// the snapshot blocks if services is set, with what was recorded. It returns at
// most [MaxPlanCommands] and how many more there are.
func (h *Host) planCommands(cfg *config.DillConfig, recorded []commandRecord, include func(job string) bool, services bool) ([]PlanCommand, int) {
	wanted := func(job string) bool {
		if job == "" {
			return services
		}
		return include(job)
	}
	var out []PlanCommand
	now := plan.Commands(cfg)
	for _, c := range now {
		if !wanted(c.Job) {
			continue
		}
		next := h.commandRecord(c)
		item := PlanCommand{Job: c.Job, Service: c.Service, Name: c.Name, After: next.Text, Cut: next.Cut}
		if i := slices.IndexFunc(recorded, func(r commandRecord) bool { return r.is(c.Job, c.Service, c.Name) }); i >= 0 {
			if recorded[i].Sum == next.Sum {
				continue
			}
			item.Before = recorded[i].Text
			item.Cut = item.Cut || recorded[i].Cut
		}
		out = append(out, item)
	}
	// Those taken out of a job or a block that stays.
	for _, r := range recorded {
		stays := slices.ContainsFunc(now, func(c plan.Command) bool { return c.Job == r.Job && c.Service == r.Service })
		if stays && wanted(r.Job) && !slices.ContainsFunc(now, func(c plan.Command) bool { return r.is(c.Job, c.Service, c.Name) }) {
			out = append(out, PlanCommand{Job: r.Job, Service: r.Service, Name: r.Name, Before: r.Text, Cut: r.Cut})
		}
	}
	more := max(0, len(out)-MaxPlanCommands)
	return out[:len(out)-more], more
}

// noteCommands records what a successful up of the whole stack deployed, or a
// job run ran, for later plans to compare with. Failing to only shows more.
func (a *applyRun) noteCommands() {
	var ran func(job string) bool
	switch r := a.req.Request; {
	case r.Action == Up && len(r.Services) == 0:
	case (r.Action == Job || r.Action == JobStart) && a.jobbing != nil:
		ran = func(job string) bool {
			return slices.ContainsFunc(a.jobbing.plan.Changes, func(c Change) bool { return c.Verb == VerbRun && c.Resource.Name == job })
		}
	default:
		return
	}
	var next []commandRecord
	for _, c := range plan.Commands(a.ev.cfg) {
		if ran == nil || ran(c.Job) {
			next = append(next, a.h.commandRecord(c))
		}
	}
	file, err := a.h.readSnapshots(a.engineID, a.stack)
	if err != nil || (len(next) == 0 && len(file.Commands) == 0) {
		return
	}
	if ran != nil {
		// A run says nothing of the other jobs and blocks.
		next = append(next, slices.DeleteFunc(file.Commands, func(r commandRecord) bool { return ran(r.Job) })...)
	}
	file.Commands = next
	// The stack's lock is still held, so nothing else writes the file.
	if data := marshal(file); data != nil {
		_ = a.h.state.WriteSnapshots(a.engineID, a.stack, data)
	}
}
