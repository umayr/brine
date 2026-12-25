package server

import (
	"context"
	"log"
	"path/filepath"
	"slices"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/metricshistory"
)

// historyRescan is how often the recorder looks for hosts that connected or
// went away. A revoked host's stream ends with its connection, sooner.
const historyRescan = 15 * time.Second

// startMetricsHistory opens the history and starts recording, when it is on.
// It never stops the server: a history that cannot be opened is shown as such
// on the pages, and live metrics work either way. stop ends every stream and
// waits for them before it closes the file.
func (s *Server) startMetricsHistory() (stop func()) {
	folder, _ := s.cfg.MetricsHistoryFolder() // validated at startup
	if folder == "" {
		return func() {}
	}
	path := filepath.Join(folder, metricshistory.FileName)
	store, err := metricshistory.Open(path, s.cfg.MetricsHistoryMaxPages)
	if err != nil {
		log.Printf("metrics history is not recording: %v", err)
		failed := metricshistory.Failed{Path: path, Reason: "Recording never began: " + err.Error() + ". Restart Brine once it is fixed."}
		s.web.SetMetricsHistory(failed)
		s.history = failed
		return func() {}
	}
	s.web.SetMetricsHistory(store)
	s.history = store
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		store.Run(ctx, historyDirectory{s.hosts}, metricshistory.Interval, historyRescan)
	}()
	return func() {
		cancel()
		<-done
		store.Close()
	}
}

// historyDirectory lists Brine's own agent and the paired hosts that are
// connected and offer metrics.
type historyDirectory struct{ d *deploys.Hosts }

func (h historyDirectory) Hosts() []string {
	var ids []string
	if h.d.Local != nil {
		ids = append(ids, hostdeploy.LocalHost)
	}
	if h.d.Paired != nil {
		for _, host := range h.d.Paired.List() {
			if host.Connected && host.ID != hostdeploy.LocalHost && slices.Contains(host.Description.GetFeatures(), agentapi.Feature_FEATURE_HOST_METRICS) {
				ids = append(ids, host.ID)
			}
		}
	}
	return ids
}

func (h historyDirectory) Client(id string) (agentapi.HostServiceClient, error) {
	return h.d.Client(id)
}
