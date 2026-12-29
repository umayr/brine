package server

import (
	"context"
	"log"
	"path/filepath"
	"slices"

	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/settingsfile"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/switches"
	"github.com/umayr/brine/internal/webhooks"
)

// switchStart is what the options and the settings file set of the switches.
func switchStart(cfg *config.Config, f *settingsfile.File, noAuth bool) switches.Start {
	// by says what set a value. One that is not the flag's own default was set,
	// also where nothing lists the flags that were given.
	by := func(option string, set, inFile bool) switches.By {
		switch {
		case cfg.Given[option]:
			return switches.ByOption
		case inFile:
			return switches.ByFile
		case set:
			return switches.ByOption
		}
		return ""
	}
	start := switches.Start{On: map[switches.Name]switches.Set[bool]{}, NoAuth: noAuth, Dev: cfg.Dev}
	on := func(name switches.Name, option string, value bool, file *bool) {
		if set := by(option, value, file != nil); set != "" {
			start.On[name] = switches.Set[bool]{Is: value, By: set}
		}
	}
	on(switches.Webhooks, "webhooks-enabled", cfg.WebhooksEnabled, f.Webhooks)
	on(switches.MetricsHistory, "metrics-history-enabled", cfg.MetricsHistoryEnabled, f.MetricsHistory.Enabled)
	on(switches.Metrics, "metrics", cfg.Metrics, f.Metrics)
	on(switches.Console, "console", cfg.Console, f.Console)
	// No option names a warning.
	for name, file := range map[switches.Name]*bool{switches.WarnNoBackup: f.Warnings.NoBackup, switches.WarnChangedOutside: f.Warnings.ChangedOutside,
		switches.WarnDiskFull: f.Warnings.DiskFull, switches.WarnTriggerExpired: f.Warnings.TriggerExpired} {
		if file != nil {
			start.On[name] = switches.Set[bool]{Is: *file, By: switches.ByFile}
		}
	}

	folder := by("backup-dir", cfg.BackupDir != "", f.Backup.Folder != nil)
	keep := by("backup-keep", cfg.BackupKeep != 0, f.Backup.Keep != nil)
	start.Keep = switches.Set[int]{Is: cfg.BackupKeep, By: keep}
	start.Every = switches.Set[switches.Every]{Is: cfg.BackupInterval, By: by("backup-interval", cfg.BackupInterval != 0, f.Backup.Every != nil)}
	// A folder and a number to keep were what turned backups on, by hand only
	// without an interval.
	start.Manual = cfg.BackupDir != "" && keep != ""
	switch {
	case cfg.Given["backup-dir"] && cfg.BackupDir == "":
		start.On[switches.Backup] = switches.Set[bool]{By: switches.ByOption}
	case start.Manual && folder == switches.ByOption && keep == switches.ByOption:
		start.On[switches.Backup] = switches.Set[bool]{Is: true, By: switches.ByOption}
	case f.Backup.Enabled != nil:
		start.On[switches.Backup] = switches.Set[bool]{Is: *f.Backup.Enabled, By: switches.ByFile}
	case start.Manual:
		start.On[switches.Backup] = switches.Set[bool]{Is: true, By: folder}
	}
	return start
}

func (s *Server) openSwitches() {
	s.switches = switches.Open(filepath.Join(s.Config.DataDir, switches.File),
		switchStart(s.Config, s.Settings, s.Config.NoAuth || !s.Auth.Enabled()))
	if err := s.switches.Damaged(); err != nil {
		log.Printf("%v, so webhooks, the console and the Prometheus page are off and no backup is removed until they are saved again in Settings or the file is restored. %s", err, config.StateAdvice)
	}
}

// on is whether a feature is on now.
func (s *Server) on(name switches.Name) bool { return s.switches.On(name) }

// hooks are the webhooks while they are on, and nil while they are off.
func (s *Server) hooks() *webhooks.Service {
	if s.webhooks == nil || !s.on(switches.Webhooks) {
		return nil
	}
	return s.webhooks
}

// watchesApps is whether a stack of this machine could be started again, which
// takes samples although nothing else is set up.
func (s *Server) watchesApps() bool {
	stacks, err := s.Stacks.List()
	return err != nil || slices.ContainsFunc(stacks, func(st *store.Stack) bool { return st.Host == "" })
}

// switched does what a change of a switch needs at once.
func (s *Server) switched() {
	if s.webhooks == nil {
		return
	}
	if s.hooks() == nil && s.keeper != nil {
		s.keeper.forgetAll()
	}
	s.webhooks.Wake()
}

// follow runs run for as long as name is on, again after each time it was off,
// until ctx ends.
func (s *Server) follow(ctx context.Context, name switches.Name, run func(context.Context)) {
	for ctx.Err() == nil {
		changed := s.switches.Changed()
		if !s.on(name) {
			select {
			case <-ctx.Done():
			case <-changed:
			}
			continue
		}
		while, stop := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			run(while)
		}()
		for ctx.Err() == nil && s.on(name) {
			select {
			case <-ctx.Done():
			case <-changed:
				changed = s.switches.Changed()
			}
		}
		stop()
		<-done
	}
}
