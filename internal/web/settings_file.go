package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/umayr/brine/internal/agents"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/destinations"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/jobclock"
	"github.com/umayr/brine/internal/routines"
	"github.com/umayr/brine/internal/settingsfile"
	"github.com/umayr/brine/internal/switches"
	"github.com/umayr/brine/internal/webhooks"
)

// setByFile says why a change to what the settings file names is refused.
var setByFile = sentence(settingsfile.ErrSet.Error()) + "."

// byFile puts in form what stands for the settings that the file names, whose
// disabled inputs send nothing, so that the rest of the form reads as before.
// The store keeps what is saved. It is false when the form sends one itself.
func byFile(form url.Values, named map[string][]string) bool {
	for name, now := range named {
		if form.Has(name) {
			return false
		}
		form[name] = now
	}
	return true
}

// checkbox is what a form sends for a checkbox.
func checkbox(on bool) []string {
	if on {
		return []string{"on"}
	}
	return nil
}

// exportSettings writes the present settings as a settings file, without
// secrets. It leaves out what is at its default.
func (h *settingsPages) exportSettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !auth.IsOwner(r) || !auth.CookieAuthenticated(r) {
		http.Error(w, "Sign in with a browser session to export the settings.", http.StatusForbidden)
		return
	}
	f, err := h.presentSettings(r.Context())
	if err != nil {
		// Nothing is written as a default that may only be unreadable.
		http.Error(w, "The settings were not exported: "+err.Error()+".", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="brine.pkl"`)
	_, _ = w.Write([]byte(f.Format()))
}

func days(n int) *settingsfile.Seconds {
	s := settingsfile.Seconds((time.Duration(n) * 24 * time.Hour).Seconds())
	return &s
}

func minutes(n int) *settingsfile.Seconds {
	s := settingsfile.Seconds((time.Duration(n) * time.Minute).Seconds())
	return &s
}

// changed is value where it is not the default.
func changed[T comparable](value, is T) *T {
	if value == is {
		return nil
	}
	return &value
}

// presentSettings is every setting that a file can hold, as it is in effect.
func (h *settingsPages) presentSettings(ctx context.Context) (*settingsfile.File, error) {
	out := h.Started
	f := &out

	checks := h.Deploys.Updates()
	if checks.Err() != nil {
		return nil, errors.New("the update checks cannot be read")
	}
	f.Updates.Check, f.Updates.WaitDays = changed(checks.Enabled(), true), changed(checks.DefaultWait(), 0)
	f.Updates.UpgradeAgents = changed(checks.UpgradesAgents(), true)

	saved, err := h.Git.Settings.Read()
	if err != nil {
		return nil, err
	}
	if every, err := time.ParseDuration(saved.PollInterval); err == nil && every != git.DefaultPoll {
		s := settingsfile.Seconds(every.Seconds())
		f.Git.PollInterval = &s
	}
	f.Git.Submodules = changed(saved.Submodules, false)
	if len(saved.SubmoduleHosts) > 0 {
		f.Git.SubmoduleHosts = &saved.SubmoduleHosts
	}

	network, err := h.objects.readNetworkRange()
	if err != nil {
		return nil, errors.New("the range for new networks cannot be read")
	}
	f.Networks.Range = changed(network, "")

	all, err := h.Groups.List()
	if err != nil {
		return nil, err
	}
	f.Groups = map[string][]string{}
	for _, g := range all {
		stacks := []string{}
		for _, m := range g.Stacks {
			stacks = append(stacks, m.Value())
		}
		// One of the file also names stacks that are not there yet.
		if g.FromFile {
			stacks = h.File.Groups[g.Name]
		}
		f.Groups[g.Name] = stacks
	}
	if h.Groups.FoundationsFromFile() {
		f.Foundations = slices.Clone(h.File.Foundations)
	} else {
		found, err := h.Groups.Foundations()
		if err != nil {
			return nil, errors.New("the foundations cannot be read")
		}
		f.Foundations = foundationStacks(found)
	}

	if err := h.presentRoutines(f); err != nil {
		return nil, err
	}

	places, err := h.Destinations.List()
	if err != nil {
		return nil, err
	}
	f.Destinations = map[string]settingsfile.Destination{}
	for _, d := range places {
		f.Destinations[d.Name] = exportedDestination(d)
	}

	now, err := h.Agents.Settings.Load()
	if err != nil {
		return nil, err
	}
	f.Agents.Enabled = changed(now.On, false)
	if !slices.Equal(now.Tools, agents.DefaultTools()) {
		f.Agents.Tools = &now.Tools
	}
	if n := h.Auth.TokenDays(); n != auth.DefaultTokenDays {
		f.Tokens.EndAfter = days(n)
	}
	h.presentSwitches(f)
	if h.History != nil {
		if n := h.History.Status().KeepDays; n > 0 {
			f.MetricsHistory.Keep = days(n)
		}
	}
	if err := h.presentLimits(f); err != nil {
		return nil, err
	}
	zone, from, err := h.Deploys.TimeZone()
	if err != nil {
		return nil, errors.New("the time zone of job schedules cannot be read")
	}
	if from == jobclock.FromFile || from == jobclock.FromSettings {
		f.JobSchedules.TimeZone = &zone
	}
	if h.Webhooks == nil {
		return f, nil
	}

	kept, err := h.Webhooks.Reliability(ctx)
	if err != nil {
		return nil, errors.New("the reliability settings cannot be read")
	}
	is := webhooks.DefaultReliability()
	f.Reliability.StartWhenStorageIsBack, f.Reliability.RestartUnhealthy = changed(kept.StartHeld, is.StartHeld), changed(kept.Restart, is.Restart)
	f.Reliability.Tries = changed(kept.Tries, is.Tries)
	if kept.AlertMinutes != is.AlertMinutes {
		f.Reliability.AlertAfter = minutes(kept.AlertMinutes)
	}
	if kept.Minutes != is.Minutes {
		f.Reliability.UnhealthyFor = minutes(kept.Minutes)
	}
	return f, h.exportAlerts(ctx, f)
}

// presentRoutines puts in f every routine, those of the file as it writes them.
func (h *settingsPages) presentRoutines(f *settingsfile.File) error {
	all, err := h.Routines.List()
	if err != nil {
		return err
	}
	f.Routines = map[string]settingsfile.Routine{}
	for _, v := range all {
		if v.FromFile {
			f.Routines[v.Name] = h.File.Routines[v.Name]
			continue
		}
		var out settingsfile.Routine
		if at := v.Schedule; at != nil {
			out.Schedule = &settingsfile.Schedule{At: at.At, Day: at.Day, Zone: at.Zone}
		}
		for _, step := range h.stepRefs(v.Routine).Steps {
			next := settingsfile.Step{}
			if step.OnFailure != routines.StopHere {
				next.OnFailure = step.OnFailure
			}
			i := slices.Index(routines.Actions, step.Action)
			if i < 0 {
				return errors.New("a saved routine has an action that is not known")
			}
			*next.Lists()[i] = step.On
			out.Steps = append(out.Steps, next)
		}
		f.Routines[v.Name] = out
	}
	return nil
}

// presentLimits puts in f the limits that differ from the defaults.
func (h *settingsPages) presentLimits(f *settingsfile.File) error {
	store := h.Deploys.Requests.Limits
	if store == nil {
		return nil
	}
	now, err := store.For("")
	if err != nil {
		return errors.New("the limits cannot be read")
	}
	f.Limits.MemoryPercent, f.Limits.Processes = changed(now.MemoryPercent, 0), changed(now.Processes, 0)
	f.Limits.LogSizeMiB, f.Limits.LogFiles = changed(now.LogSizeMiB, 0), changed(now.LogFiles, 0)
	f.Limits.FreeDiskGiB = changed(now.FreeDiskGiB, hostdeploy.DefaultFreeDiskGiB)
	return nil
}

// presentSwitches puts in f the switches that differ from the defaults.
func (h *settingsPages) presentSwitches(f *settingsfile.File) {
	if h.Switches == nil {
		return
	}
	differs := func(name switches.Name) *bool { return changed(h.Switches.On(name), switches.Default(name)) }
	f.Webhooks, f.MetricsHistory.Enabled = differs(switches.Webhooks), differs(switches.MetricsHistory)
	f.Metrics, f.Console = differs(switches.Metrics), differs(switches.Console)
	f.GitAccess = differs(switches.GitAccess)
	f.Warnings = settingsfile.Warnings{NoBackup: differs(switches.WarnNoBackup), ChangedOutside: differs(switches.WarnChangedOutside),
		DiskFull: differs(switches.WarnDiskFull), TriggerExpired: differs(switches.WarnTriggerExpired),
		NotNow: differs(switches.WarnNotNow)}
	now := h.Switches.Schedule()
	f.Backup.Enabled, f.Backup.Keep, f.Backup.Every = differs(switches.Backup), changed(now.Keep, switches.DefaultKeep), nil
	// A folder and a number to keep in a file are by hand only unless it also
	// says how often.
	every := switches.DefaultEvery
	if f.Backup.Folder != nil && f.Backup.Keep != nil {
		every = 0
	}
	if now.Every != every {
		seconds := settingsfile.Seconds(now.Every.Seconds())
		f.Backup.Every = &seconds
	}
}

func exportedDestination(d destinations.Destination) settingsfile.Destination {
	out := settingsfile.Destination{Kind: d.Kind, Address: d.Address, Variables: map[string]settingsfile.SecretReference{}}
	if d.Keep != 7 {
		out.Keep = d.Keep
	}
	if d.ReadDays != 30 {
		out.ReadBackEvery = *days(d.ReadDays)
	}
	for _, c := range d.Credentials {
		ref := settingsfile.SecretReference{Connection: c.Connection, Path: c.Path + c.Folder, Key: c.Key, Version: c.Version}
		if c.Variable == "" {
			out.Secret = ref
		} else {
			out.Variables[c.Variable] = ref
		}
	}
	return out
}

func (h *settingsPages) exportAlerts(ctx context.Context, f *settingsfile.File) error {
	list, err := h.Webhooks.AlertDestinations(ctx)
	if err != nil {
		return errors.New("the alert destinations cannot be read")
	}
	var usual []string
	for _, k := range webhooks.AlertKinds() {
		if k.Default {
			usual = append(usual, k.ID)
		}
	}
	f.Alerts = map[string]settingsfile.Alert{}
	for _, d := range list {
		if d.Broken {
			return errors.New("an alert destination cannot be read")
		}
		// Names need not differ here, as they must in the file.
		name := d.Name
		for n := 2; ; n++ {
			if _, taken := f.Alerts[name]; !taken {
				break
			}
			suffix := " " + strconv.Itoa(n)
			name = d.Name[:min(len(d.Name), 60-len(suffix))] + suffix
		}
		if d.FromFile {
			f.Alerts[name] = h.File.Alerts[d.Name]
			continue
		}
		a := settingsfile.Alert{Kind: d.Kind, Private: d.Private}
		if kinds := slices.Sorted(slices.Values(d.Kinds)); !slices.Equal(kinds, slices.Sorted(slices.Values(usual))) {
			a.TellMeWhen = &d.Kinds
		}
		// needed is the line for a secret that is kept here.
		needed := ""
		if d.HasKey {
			needed = settingsfile.NotWritten
		}
		switch d.Kind {
		case webhooks.AlertEmail:
			m := d.Mail
			a.Server, a.Encryption, a.User, a.From, a.To, a.PasswordFile = d.Address, m.Encryption, m.User, m.From, m.To, needed
			a.Port, _ = strconv.Atoi(m.PortField())
			if a.Encryption == webhooks.MailStartTLS {
				a.Encryption = ""
			}
		case webhooks.AlertPushover:
			a.UserKeyFile, a.TokenFile = settingsfile.NotWritten, settingsfile.NotWritten
		case webhooks.AlertDiscord, webhooks.AlertSlack:
			a.WebhookURLFile = settingsfile.NotWritten
		default:
			a.Address, a.TokenFile = d.Address, needed
		}
		f.Alerts[name] = a
	}
	return nil
}
