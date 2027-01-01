package web

import (
	"slices"

	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/switches"
)

// What Needs attention warns of and can be turned off: each of
// findings.Optional with its switch. internal/findings finds none of a kind that
// is off; this only says which are.
type warning struct {
	Kind        findings.Kind
	Switch      switches.Name
	Label, Help string
}

var warnings = []warning{
	{Kind: findings.StackNoBackup, Switch: switches.WarnNoBackup, Label: "No backup"},
	{Kind: findings.ChangedOutside, Switch: switches.WarnChangedOutside, Label: "Changed outside Brine"},
	{Kind: findings.DiskFull, Switch: switches.WarnDiskFull, Label: "Disk full", Help: "A destination’s Disk full alert is still sent."},
	{Kind: findings.TriggerExpired, Switch: switches.WarnTriggerExpired, Label: "Trigger expired"},
	{Kind: findings.NotNowForADay, Switch: switches.WarnNotNow, Label: "Not now for a day", Help: "A destination’s alert of it is still sent."},
}

// warns is whether findings of kind are not turned off.
func (h *Handler) warns(kind findings.Kind) bool {
	i := slices.IndexFunc(warnings, func(w warning) bool { return w.Kind == kind })
	return i < 0 || h.Switches.On(warnings[i].Switch)
}

// warningsOff are the kinds that are turned off.
func (h *Handler) warningsOff() map[findings.Kind]bool {
	off := map[findings.Kind]bool{}
	for _, w := range warnings {
		if !h.warns(w.Kind) {
			off[w.Kind] = true
		}
	}
	return off
}

// warningSwitch is whether name turns one of warnings on or off.
func warningSwitch(name switches.Name) bool {
	return slices.ContainsFunc(warnings, func(w warning) bool { return w.Switch == name })
}
