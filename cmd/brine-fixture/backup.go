package main

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/umayr/brine/internal/backup"
	"github.com/umayr/brine/internal/web"
)

// fixtureBackup is a synthetic snapshot runner: it never reads or writes a real
// destination. Modes: ok (runs succeed), failing (runs answer busy, then failed,
// alternating; the newest scheduled run failed and the last success is overdue)
// and unreadable (the history cannot be read).
type fixtureBackup struct {
	mode string
	mu   sync.Mutex
	recs []backup.Record
	runs int
}

func newFixtureBackup(mode string) (*fixtureBackup, error) {
	now := time.Now().UTC()
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	f := &fixtureBackup{mode: mode}
	switch mode {
	case "ok":
		f.recs = []backup.Record{
			{At: ago(75 * time.Hour), Trigger: "schedule", Result: backup.Succeeded, Snapshot: "brine-20260101T020000.000000000Z"},
			{At: ago(51 * time.Hour), Trigger: "schedule", Result: backup.Failed, Reason: "the destination is not writable"},
			{At: ago(27 * time.Hour), Trigger: "schedule", Result: backup.Succeeded, Snapshot: "brine-20260102T020000.000000000Z"},
			{At: ago(5 * time.Hour), Trigger: "manual", Result: backup.Succeeded, Snapshot: "brine-20260103T210000.000000000Z", Removed: []string{"brine-20251225T020000.000000000Z"}},
			{At: ago(3 * time.Hour), Trigger: "schedule", Result: backup.Succeeded, Snapshot: "brine-20260103T230000.000000000Z"},
		}
	case "failing":
		f.recs = []backup.Record{
			{At: ago(100 * time.Hour), Trigger: "schedule", Result: backup.Succeeded, Snapshot: "brine-20251228T020000.000000000Z"},
			{At: ago(76 * time.Hour), Trigger: "schedule", Result: backup.Failed, Reason: "stack alpha is busy; try again when its operation ends"},
			{At: ago(2 * time.Hour), Trigger: "schedule", Result: backup.Failed, Reason: "the destination is not writable"},
		}
	case "unreadable":
	default:
		return nil, fmt.Errorf("synthetic backup mode must be ok, failing or unreadable")
	}
	return f, nil
}

func (f *fixtureBackup) Settings() web.BackupSettings {
	return web.BackupSettings{Destination: "/srv/backups/brine (synthetic)", Keep: 7, Interval: 24 * time.Hour}
}

func (f *fixtureBackup) History() ([]backup.Record, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.mode == "unreadable" {
		return nil, errors.New("backup history is unreadable")
	}
	return append([]backup.Record(nil), f.recs...), nil
}

func (f *fixtureBackup) Run(trigger string) (backup.Record, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs++
	if f.mode == "failing" {
		if f.runs%2 == 1 {
			return backup.Record{Trigger: trigger, Result: backup.Failed}, backup.ErrBusy
		}
		rec := backup.Record{At: time.Now().UTC(), Trigger: trigger, Result: backup.Failed, Reason: "the destination is not writable"}
		f.recs = append(f.recs, rec)
		return rec, nil
	}
	rec := backup.Record{At: time.Now().UTC(), Trigger: trigger, Result: backup.Succeeded, Snapshot: fmt.Sprintf("brine-synthetic-%d", f.runs)}
	if f.mode == "ok" {
		f.recs = append(f.recs, rec)
	}
	return rec, nil
}
