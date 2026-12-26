package server

import (
	"context"
	"log"
	"path/filepath"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/metricshistory"
	"github.com/umayr/brine/internal/switches"
)

// historyRescan is how often the recorder looks for hosts that connected or
// went away. A revoked host's stream ends with its connection, sooner.
const historyRescan = 15 * time.Second

// openMetricsHistory opens the history, where it is on or can be switched on. It never keeps the server
// from starting: a history that cannot be opened is shown as such on the pages, and
// live metrics work either way.
func (s *Server) openMetricsHistory() {
	if state := s.switches.State(switches.MetricsHistory); state.By != "" && !state.On {
		return
	}
	folder, _ := s.Config.MetricsHistoryFolder() // validated by New
	path := filepath.Join(folder, metricshistory.FileName)
	store, err := metricshistory.Open(path, s.Config.MetricsHistoryMaxPages)
	if err != nil {
		log.Printf("metrics history is not recording: %v", err)
		s.history = metricshistory.Failed{Path: path, Reason: "Recording never began: " + err.Error() + ". Restart Brine once it is fixed."}
		return
	}
	s.history = store
}

// recordMetricsHistory records until stop, which waits for every stream to end. It
// goes on while a stopping Brine lets deploys finish.
func (s *Server) recordMetricsHistory() (stop func()) {
	store, ok := s.history.(*metricshistory.Store)
	if !ok {
		return func() {}
	}
	recorder := newWorkers()
	recorder.start("metrics history", func(ctx context.Context) {
		s.follow(ctx, switches.MetricsHistory, func(ctx context.Context) {
			store.Run(ctx, historyDirectory{s.Hosts}, metricshistory.Interval, historyRescan)
		})
	})
	return recorder.stop
}

// historyDirectory lists Brine's own agent and the paired hosts that are
// connected.
type historyDirectory struct{ d *deploys.Hosts }

func (h historyDirectory) Hosts() []string {
	var ids []string
	if h.d.Local != nil {
		ids = append(ids, hostdeploy.LocalHost)
	}
	if h.d.Paired != nil {
		for _, host := range h.d.Paired.List() {
			if host.Connected && host.Description != nil && host.ID != hostdeploy.LocalHost {
				ids = append(ids, host.ID)
			}
		}
	}
	return ids
}

func (h historyDirectory) Client(id string) (agentapi.HostServiceClient, error) {
	return h.d.Client(id)
}
