//go:build linux || darwin

package host

import (
	"context"
	"slices"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// HostDefaults are the limits a host gives a service or job whose recipe sets
// none: see [Request.Defaults].
type HostDefaults = config.HostDefaults

// MemoryStep is what a default memory limit is rounded down to.
const MemoryStep = config.MemoryStep

// checkHostLimits refuses host defaults and a disk limit that the request's
// action does not take, or that nothing can hold.
func checkHostLimits(r Request) error {
	refuse := func(why string) error { return &Error{Reason: ReasonInvalidRequest, Detail: why} }
	switch {
	case r.Defaults != (HostDefaults{}) && !slices.Contains([]Action{Up, Job, Down, Teardown}, r.Action):
		return refuse("Defaults apply where containers are created: up, job, down and teardown")
	case r.MinFreeDisk != 0 && r.Action != Up:
		return refuse("MinFreeDisk applies to up only")
	case r.MinFreeDisk < 0:
		return refuse("negative MinFreeDisk")
	}
	if err := r.Defaults.Validate(); err != nil {
		return refuse(err.Error())
	}
	return nil
}

// giveDefaults puts the host's defaults into the evaluated recipe, so that
// planning, comparing and creating see the same services. It reads the engine,
// and only when a default is on.
func (h *Host) giveDefaults(ctx context.Context, ev *evaluated) error {
	if ev.request.Defaults == (HostDefaults{}) {
		return nil
	}
	engine, err := h.connect(ctx)
	if err != nil {
		return err
	}
	defer engine.Close()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	facts, err := engine.HostFacts(ctx)
	if err != nil {
		return &Error{Reason: ReasonEngineUnavailable}
	}
	ev.given = config.ApplyHostDefaults(ev.cfg, ev.request.Defaults, facts.EngineLimits)
	return nil
}

// markDefaults says on each change which of its settings are the host's.
func markDefaults(changes []Change, given config.GivenDefaults) {
	for i := range changes {
		c := &changes[i]
		var got []config.Given
		switch {
		case c.Verb == VerbNone || c.Verb == VerbRemove:
		case c.Resource.Kind == Container:
			got = given.Services[c.Resource.Service]
		case c.Resource.Kind == JobRun:
			got = given.Jobs[c.Resource.Name]
		}
		for _, g := range got {
			c.Defaults = append(c.Defaults, Field{Name: g.Name, After: g.Value})
			for j := range c.Fields {
				c.Fields[j].HostDefault = c.Fields[j].HostDefault || c.Fields[j].Name == g.Name
			}
		}
	}
}

// defaultChecks says why a default that is on was not used.
func defaultChecks(given config.GivenDefaults) []Check {
	var out []Check
	for _, why := range given.Left {
		out = append(out, Check{ID: CheckHostDefaults, Status: CheckUnknown, Resource: Resource{Kind: Container}, Detail: why})
	}
	return out
}

// EngineDiskPath is a path on the filesystem that holds the data of an engine
// whose data folder is dataRoot, as this process sees it.
func EngineDiskPath(dataRoot string) string { return orchestrator.EngineDiskPath(dataRoot) }

// diskCheck is the engine's data disk as a check: nil when there is room.
func diskCheck(dataRoot string, minFree int64) *Check {
	switch short, unknown, text := orchestrator.DiskShort(dataRoot, minFree); {
	case short:
		return &Check{ID: CheckDiskFree, Status: CheckFail, Detail: text, Remedy: orchestrator.DiskRemedy}
	case unknown:
		return &Check{ID: CheckDiskFree, Status: CheckUnknown, Detail: text}
	}
	return nil
}

// CheckDisk is [diskCheck] for a pull made on its own: nil when the image may
// be pulled, a [ReasonCheckFailed] error when the disk is too full. unknown is
// true when the free space could not be read.
func (h *Host) CheckDisk(ctx context.Context, minFree int64) (unknown bool, err error) {
	if minFree <= 0 {
		return false, nil
	}
	engine, err := h.connect(ctx)
	if err != nil {
		return false, err
	}
	defer engine.Close()
	facts, err := engine.HostFacts(ctx)
	if err != nil {
		return false, &Error{Reason: ReasonEngineUnavailable}
	}
	c := diskCheck(facts.DataRoot, minFree)
	switch {
	case c == nil:
		return false, nil
	case c.Status == CheckUnknown:
		return true, nil
	}
	return false, checkFailure([]Check{*c})
}
