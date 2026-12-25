package server

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/backup"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/metricshistory"
	"github.com/umayr/brine/internal/testutil"
)

type listedHosts struct {
	hosts.Directory
	list []hosts.Host
}

func (l listedHosts) List() []hosts.Host { return l.list }

// The recorder follows Brine's own agent and every connected paired host that
// offers metrics; a disconnected host, or one without metrics, has no stream.
func TestHistoryRecordsLocalAndConnectedHostsWithMetrics(t *testing.T) {
	metrics := &agentapi.DescribeResponse{Features: []agentapi.Feature{agentapi.Feature_FEATURE_HOST_METRICS}}
	d := &deploys.Hosts{Paired: listedHosts{list: []hosts.Host{
		{ID: "00000000000000a1", Connected: true, Description: metrics},
		{ID: "00000000000000a2", Connected: true, Description: &agentapi.DescribeResponse{}},
		{ID: "00000000000000a3", Connected: false, Description: metrics},
		{ID: "00000000000000a4", Connected: true},
	}}}
	if got := (historyDirectory{d}).Hosts(); !slices.Equal(got, []string{"00000000000000a1"}) {
		t.Fatalf("without Brine's own agent: %v", got)
	}
	d.Local = struct{ agentapi.HostServiceClient }{}
	if got := (historyDirectory{d}).Hosts(); !slices.Equal(got, []string{hostdeploy.LocalHost, "00000000000000a1"}) {
		t.Fatalf("with it: %v", got)
	}
}

func historyServer(t *testing.T) *Server {
	t.Helper()
	cfg := config.Default()
	cfg.DataDir, cfg.MetricsHistoryEnabled = t.TempDir(), true
	return newServer(t, Deps{Config: cfg})
}

// History opens in the data folder, stops with the server, and is in backups,
// also when a later run has it off.
func TestMetricsHistoryRunsAndIsBackedUp(t *testing.T) {
	s := historyServer(t)
	stop := s.recordMetricsHistory()
	file := filepath.Join(s.Config.DataDir, metricshistory.FileName)
	if info, err := os.Lstat(file); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("history file: %v", err)
	}
	stopped := make(chan struct{})
	go func() { stop(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("history did not stop")
	}
	stop() // a second stop is harmless

	s.Config.MetricsHistoryEnabled = false
	source := s.backupSource()
	copyTo, ok := source.Databases[file]
	if !ok {
		t.Fatal("a history left from an earlier run is not in backups")
	}
	dest := filepath.Join(t.TempDir(), "copy.db")
	testutil.OK(t, copyTo(context.Background(), dest))
	if h, err := metricshistory.Open(dest, 0); err != nil {
		t.Fatalf("the copy does not open: %v", err)
	} else {
		h.Close()
	}

	// No history file, no database entry; a named folder is captured.
	empty := newServer(t, Deps{})
	empty.Config.MetricsHistoryEnabled, empty.Config.MetricsHistoryDir = true, t.TempDir()
	source = empty.backupSource()
	for file := range source.Databases {
		if filepath.Base(file) == metricshistory.FileName {
			t.Fatalf("databases %v", source.Databases)
		}
	}
	if !slices.ContainsFunc(source.Dirs, func(d backup.Dir) bool {
		return d.Role == "metrics-history" && d.Path == empty.Config.MetricsHistoryDir
	}) {
		t.Fatalf("dirs %v", source.Dirs)
	}
}

// A history that cannot be opened does not stop Brine.
func TestAHistoryThatCannotOpenDoesNotStopBrine(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir, cfg.MetricsHistoryEnabled = t.TempDir(), true
	testutil.OK(t, os.Mkdir(filepath.Join(cfg.DataDir, metricshistory.FileName), 0o700))
	s := newServer(t, Deps{Config: cfg})
	s.recordMetricsHistory()()
	if s.history.Status().Reason == "" {
		t.Fatal("the pages do not say why")
	}
}
