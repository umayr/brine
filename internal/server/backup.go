package server

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/internal/backup"
	"github.com/umayr/brine/internal/metricshistory"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/switches"
	"github.com/umayr/brine/internal/web"
	"github.com/umayr/brine/internal/webhooks"
)

// backupSource lists the state this process owns and how to capture it.
func (s *Server) backupSource() backup.Source {
	cfg := s.Config
	source := backup.Source{Databases: map[string]func(context.Context, string) error{}, Lock: s.lockStacksForBackup}
	dir := func(role, path string) {
		if path != "" {
			source.Dirs = append(source.Dirs, backup.Dir{Role: role, Path: path})
		}
	}
	dir("data", cfg.DataDir)
	// The append-only audit log is copied under its own lock, never by the
	// directory walk, so a concurrent append cannot make the snapshot inconsistent.
	if auditDir := cfg.EffectiveAuditDir(); auditDir != filepath.Join(cfg.DataDir, "audit") {
		dir("audit", auditDir)
	}
	maps.Copy(source.Databases, s.audit.Backups())
	// The webhook database and its key are in the data directory. The database
	// is copied online, also when webhooks are off and it is left from a run
	// with them on.
	hooks := filepath.Join(cfg.WebhooksDir(), "webhooks.db")
	if s.webhooks != nil {
		source.Databases[hooks] = s.webhooks.BackupTo
	} else if info, err := os.Lstat(hooks); err == nil && info.Mode().IsRegular() {
		source.Databases[hooks] = func(ctx context.Context, destination string) error {
			return webhooks.BackupFile(ctx, hooks, destination)
		}
	}
	// Metrics history is copied online whether or not it is recording now: a
	// history left from a run with it on is kept, in backups too.
	historyFolders := []string{cfg.DataDir}
	if folder, _ := cfg.MetricsHistoryFolder(); folder != "" && folder != cfg.DataDir {
		dir("metrics-history", folder)
		historyFolders = append(historyFolders, folder)
	}
	for _, folder := range historyFolders {
		file := filepath.Join(folder, metricshistory.FileName)
		if info, err := os.Lstat(file); err == nil && info.Mode().IsRegular() {
			source.Databases[file] = func(ctx context.Context, destination string) error {
				return metricshistory.Backup(ctx, file, destination)
			}
		}
	}
	source.Inventory = backup.Load
	return source
}

// lockStacksForBackup holds every stack's operation lock so no deploy, Git pull
// or editor save is part-way through while state is captured.
func (s *Server) lockStacksForBackup(ctx context.Context) (func(), error) {
	stacks, err := s.Stacks.List()
	if err != nil {
		return nil, errors.New("the stack inventory is unavailable")
	}
	// In the order of their names, as every holder of several takes them.
	slices.SortFunc(stacks, func(a, b *store.Stack) int { return strings.Compare(a.Name, b.Name) })
	var held []func()
	release := func() {
		for _, unlock := range held {
			unlock()
		}
	}
	runner := s.Agent.Dill()
	wait, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for _, stack := range stacks {
		unlock, err := runner.RunStackContext(wait, stack.ID)
		if wait.Err() != nil {
			release()
			return nil, errors.New("stack " + stack.Name + " is busy; try again when its operation ends")
		}
		// A refused admission means no operation can start on it.
		if err == nil {
			held = append(held, unlock)
		}
	}
	return release, nil
}

// backupRoutes exposes the manual trigger and outcome history to the owner.
// Member sessions and scoped keys are refused by authentication middleware.
func (s *Server) backupRoutes(w http.ResponseWriter, r *http.Request) {
	// Off is as without it.
	if !s.on(switches.Backup) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	reply := func(status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	if r.Method == http.MethodGet {
		records, err := backup.History(s.backup.Destination)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		reply(http.StatusOK, records)
		return
	}
	// Bound to the server, not the request: a dropped client does not abort it.
	record, err := s.backup.Run(s.workers.ctx, "manual")
	switch {
	case errors.Is(err, backup.ErrBusy):
		reply(http.StatusConflict, record)
	case record.Result != backup.Succeeded:
		reply(http.StatusInternalServerError, record)
	default:
		reply(http.StatusOK, record)
	}
}

// openBackups makes what takes snapshots of Brine's own state, where that is on or
// can be switched on. It comes after every store there is to snapshot.
func (s *Server) openBackups() {
	if s.switches.State(switches.Backup).Unavailable {
		return
	}
	s.backup = &backup.Runner{Destination: s.Config.BackupFolder(), Retain: s.switches.Retain, Source: s.backupSource(), Done: s.alertBackup}
	s.backup.Source.Version = s.Config.Version
}

// nextBackup is how long there is between scheduled backups now, 0 for none, and
// when to ask again.
func (s *Server) nextBackup() (time.Duration, <-chan struct{}) {
	changed := s.switches.Changed()
	if !s.on(switches.Backup) {
		return 0, changed
	}
	return s.switches.Schedule().Every, changed
}

// webBackup lets the Backup settings page read and start snapshots through the
// same runner and server-bound context as /api/backup.
type webBackup struct{ s *Server }

func (b webBackup) Settings() web.BackupSettings {
	now := b.s.switches.Schedule()
	return web.BackupSettings{Destination: b.s.backup.Destination, Keep: now.Keep, Interval: now.Every,
		SameDisk: b.s.Config.BackupDir == ""}
}
func (b webBackup) History() ([]backup.Record, error) { return backup.History(b.s.backup.Destination) }
func (b webBackup) Run(trigger string) (backup.Record, error) {
	return b.s.backup.Run(b.s.workers.ctx, trigger)
}
