package web

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/metricshistory"
)

// SetMetricsHistory is startup-only: the host pages chart what it recorded.
// Without it they say history is off.
func (h *Handler) SetMetricsHistory(history metricshistory.History) { h.metricsHistory = history }

// historyRanges are the ranges a host page charts, each with its step.
var historyRanges = map[string]struct{ span, step time.Duration }{
	"1h":  {time.Hour, time.Minute},
	"24h": {24 * time.Hour, 5 * time.Minute},
	"7d":  {7 * 24 * time.Hour, 30 * time.Minute},
}

// historyView is what a host page says about history.
type historyView struct {
	On        bool
	Recording bool
	Reason    string
}

func (h *Handler) historyView() historyView {
	if h.metricsHistory == nil {
		return historyView{}
	}
	st := h.metricsHistory.Status()
	return historyView{On: true, Recording: st.Recording, Reason: st.Reason}
}

// hostMetricsHistory answers a host page's chart: the steps of one range, oldest
// first. A step with nothing recorded has no values, never zeros.
func (h *Handler) hostMetricsHistory(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "host")
	if !h.hostPageAllowed(w, r, id) {
		return
	}
	if h.metricsHistory == nil {
		http.Error(w, "Metrics history is off", http.StatusNotFound)
		return
	}
	if _, ok := h.hostDirectory(r.Context()).Get(id); !ok {
		http.NotFound(w, r)
		return
	}
	span, ok := historyRanges[r.URL.Query().Get("range")]
	if !ok {
		http.Error(w, "range must be 1h, 24h or 7d", http.StatusBadRequest)
		return
	}
	to := time.Now().Truncate(span.step).Add(span.step)
	from := to.Add(-span.span)
	status := h.metricsHistory.Status()
	body := map[string]any{"from": from.UTC(), "to": to.UTC(), "step_ms": span.step.Milliseconds(), "recording": status.Recording, "reason": status.Reason}
	points, err := h.metricsHistory.Read(r.Context(), id, from, to, span.step)
	if err != nil {
		body["error"] = "The metrics history cannot be read."
		points = []metricshistory.Point{}
	}
	body["points"] = points
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(body)
}

// localDescribeFor is how long a description of Brine's own machine is reused:
// the Hosts list refreshes every few seconds, and a description asks the engine.
const localDescribeFor = 10 * time.Second

// localHostCache holds the last description of Brine's own machine.
type localHostCache struct {
	mu   sync.Mutex
	host hosts.Host
	at   time.Time
}

// localHost is Brine's own machine as a host, when its agent runs.
func (h *Handler) localHost(ctx context.Context) (hosts.Host, bool) {
	if !h.deploys.LocalOn() {
		return hosts.Host{}, false
	}
	h.localCache.mu.Lock()
	defer h.localCache.mu.Unlock()
	if !h.localCache.at.IsZero() && time.Since(h.localCache.at) < localDescribeFor {
		return h.localCache.host, true
	}
	// A failed description is kept as long as a good one, so an agent that is
	// down does not make every refresh wait for the timeout under the lock.
	host := hosts.Host{ID: hostdeploy.LocalHost, Name: thisHost}
	h.localCache.host, h.localCache.at = host, time.Now()
	client, err := h.deploys.Client(hostdeploy.LocalHost)
	if err != nil {
		return host, true
	}
	// Kept for others too, so a reader that leaves does not make it a failure.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	d, err := client.Describe(ctx, &agentapi.DescribeRequest{})
	if err != nil {
		return host, true
	}
	now := time.Now()
	host.Connected, host.ConnectedAt, host.LastSeen = true, now, now
	host.Description, host.DescribedAt = d, now
	host.Name = machineNameOf(d.GetHost().GetHostname())
	h.localCache.host, h.localCache.at = host, now
	return host, true
}

// hostDirectory is the paired hosts with Brine's own machine as LocalHost, for
// the pages that show either: a host page, its metrics stream and its history.
func (h *Handler) hostDirectory(ctx context.Context) hosts.Directory {
	d := withLocalHost{h: h, ctx: ctx}
	if h.hosts != nil {
		d.paired = h.hosts.dir
	}
	return d
}

type withLocalHost struct {
	h      *Handler
	ctx    context.Context
	paired hosts.Directory
}

func (d withLocalHost) List() []hosts.Host {
	var list []hosts.Host
	if d.paired != nil {
		list = d.paired.List()
	}
	return list
}

func (d withLocalHost) Get(id string) (hosts.Host, bool) {
	if id == hostdeploy.LocalHost {
		return d.h.localHost(d.ctx)
	}
	if d.paired == nil {
		return hosts.Host{}, false
	}
	return d.paired.Get(id)
}

func (d withLocalHost) Client(id string) (agentapi.HostServiceClient, error) {
	if id == hostdeploy.LocalHost {
		if !d.h.deploys.LocalOn() {
			return nil, hosts.ErrNotFound
		}
		return d.h.deploys.Client(id)
	}
	if d.paired == nil {
		return nil, hosts.ErrNotFound
	}
	return d.paired.Client(id)
}

// hostPageAllowed lets the owner read a host page: a paired host's while
// pairing is on, and Brine's own machine's while its agent runs.
func (h *Handler) hostPageAllowed(w http.ResponseWriter, r *http.Request, id string) bool {
	if id == hostdeploy.LocalHost {
		w.Header().Set("Cache-Control", "no-store")
		if !h.deploys.LocalOn() {
			http.NotFound(w, r)
			return false
		}
		return hostsOwner(w, r)
	}
	return h.hostsReadAllowed(w, r)
}
