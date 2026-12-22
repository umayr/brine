package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/umayr/brine/internal/backup"
	"github.com/umayr/brine/internal/legacybroker"
	"github.com/umayr/brine/internal/metricshistory"
	"github.com/umayr/brine/internal/web"
)

// backupSource lists the state this process owns and how to capture it.
func (s *Server) backupSource(broker *legacybroker.State) backup.Source {
	cfg := s.cfg
	source := backup.Source{Databases: map[string]func(context.Context, string) error{}, Lock: s.lockStacksForBackup}
	dir := func(role, path string) {
		if path != "" {
			source.Dirs = append(source.Dirs, backup.Dir{Role: role, Path: path})
		}
	}
	key := func(name, path string) {
		if path != "" {
			source.Keys = append(source.Keys, backup.Key{Name: name, Path: path})
		}
	}
	dir("data", cfg.DataDir)
	// The old HTTPS targets are kept as they are, in backups too.
	dir("registry", cfg.RemoteRegistryDir)
	// The append-only audit log is copied under its own lock, never by the
	// directory walk, so a concurrent append cannot make the snapshot inconsistent.
	if s.audit != nil {
		auditDir := cfg.EffectiveAuditDir()
		if auditDir != filepath.Join(cfg.DataDir, "audit") {
			dir("audit", auditDir)
		}
		source.Databases[s.audit.Path()] = s.audit.BackupTo
		source.Databases[s.audit.OlderPath()] = s.audit.BackupOlderTo
	}
	dir("source-history", cfg.SourceHistoryDir)
	key("source history key", cfg.SourceHistoryKey)
	if cfg.WebhooksEnabled {
		dir("webhooks", cfg.WebhooksDir)
		key("webhook encryption key", cfg.WebhooksKeyFile)
		if s.webhooks != nil {
			source.Databases[filepath.Join(cfg.WebhooksDir, "webhooks.db")] = s.webhooks.BackupTo
		}
	}
	if broker != nil {
		source.Databases[filepath.Join(cfg.DataDir, "broker-state", "references.db")] = broker.BackupTo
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
	keys := backup.Keys{Webhooks: cfg.WebhooksKeyFile, SourceHistory: cfg.SourceHistoryKey}
	source.Inventory = func(ctx context.Context, manifest backup.Manifest, target string) (backup.Inventory, error) {
		return backup.Load(ctx, manifest, target, keys)
	}
	return source
}

// lockStacksForBackup holds every stack's operation lock so no deploy, Git pull
// or editor save is part-way through while state is captured.
func (s *Server) lockStacksForBackup(ctx context.Context) (func(), error) {
	stacks, err := s.store.List()
	if err != nil {
		return nil, errors.New("the stack inventory is unavailable")
	}
	names := make([]string, 0, len(stacks))
	for _, stack := range stacks {
		names = append(names, stack.Name)
	}
	slices.Sort(names)
	var held []func()
	release := func() {
		for _, unlock := range held {
			unlock()
		}
	}
	runner := s.agent.Dill()
	if runner == nil {
		return release, nil
	}
	wait, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for _, name := range names {
		unlock, err := runner.LockStackContext(wait, name)
		if wait.Err() != nil {
			release()
			return nil, errors.New("stack " + name + " is busy; try again when its operation ends")
		}
		// A refused admission (quarantine) means no operation can start on it.
		if err == nil {
			held = append(held, unlock)
		}
	}
	return release, nil
}

// backupRoutes exposes the manual trigger and outcome history to the owner.
// Member sessions and scoped keys are refused by authentication middleware.
func (s *Server) backupRoutes(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.backup == nil {
		http.Error(w, "backup unavailable", http.StatusServiceUnavailable)
		return
	}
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
	record, err := s.backup.Run(s.backupContext, "manual")
	switch {
	case errors.Is(err, backup.ErrBusy):
		reply(http.StatusConflict, record)
	case record.Result != backup.Succeeded:
		reply(http.StatusInternalServerError, record)
	default:
		reply(http.StatusOK, record)
	}
}

// startBackups returns a function that stops scheduled and manual runs and
// waits for the scheduler before the stores they read are closed.
func (s *Server) startBackups(ctx context.Context, broker *legacybroker.State) func() {
	if s.cfg.BackupDir == "" {
		return func() {}
	}
	life, cancel := context.WithCancel(ctx)
	runner := backup.Runner{Destination: s.cfg.BackupDir, Keep: s.cfg.BackupKeep, Source: s.backupSource(broker)}
	runner.Source.Version = s.Version
	s.backup, s.backupContext = &runner, life
	s.web.EnableBackup(webBackup{s: s})
	done := make(chan struct{})
	go func() {
		defer close(done)
		if s.cfg.BackupInterval > 0 {
			runner.Schedule(life, s.cfg.BackupInterval)
		}
	}()
	return func() { cancel(); <-done }
}

// webBackup lets the Backup settings page read and start snapshots through the
// same runner and server-bound context as /api/backup.
type webBackup struct{ s *Server }

func (b webBackup) Settings() web.BackupSettings {
	return web.BackupSettings{Destination: b.s.backup.Destination, Keep: b.s.backup.Keep, Interval: b.s.cfg.BackupInterval}
}
func (b webBackup) History() ([]backup.Record, error) { return backup.History(b.s.backup.Destination) }
func (b webBackup) Run(trigger string) (backup.Record, error) {
	return b.s.backup.Run(b.s.backupContext, trigger)
}
