package web

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/metricshistory"
)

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

func (h *hostPages) historyView() historyView {
	if h.history() == nil {
		return historyView{}
	}
	st := h.history().Status()
	return historyView{On: true, Recording: st.Recording, Reason: st.Reason}
}

// hostMetricsHistory answers a host page's chart: the steps of one range, oldest
// first. A step with nothing recorded has no values, never zeros.
func (h *hostPages) hostMetricsHistory(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "host")
	if !h.hostPageAllowed(w, r, id) {
		return
	}
	if h.history() == nil {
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
	status := h.history().Status()
	body := map[string]any{"from": from.UTC(), "to": to.UTC(), "step_ms": span.step.Milliseconds(), "recording": status.Recording, "reason": status.Reason}
	points, err := h.history().Read(r.Context(), id, from, to, span.step)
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
	// engineID is the engine's in the last description the agent gave. It is read
	// without mu, which a description in progress holds.
	engineID atomic.Value // string
}

// localEngineID is the ID of this machine's engine, as Brine's own agent last
// described it, or "" while it has not. It asks nothing.
func (h *Handler) localEngineID() string {
	id, _ := h.localCache.engineID.Load().(string)
	return id
}

// localReadTimeout is how long a read of this machine's containers may take: as
// long as a read that open pages share (engine.SharedRead) may, which each page
// that lists them has had.
const localReadTimeout = 15 * time.Second

// newFleet reads this machine and the hosts of dir, which may be nil. This
// machine is read from its engine, whether or not Brine's agent started.
func (h *Handler) newFleet(dir hosts.Directory) *fleet.Fleet {
	f := fleet.New(dir)
	f.Here = &fleet.Here{ID: hostdeploy.LocalHost, EngineID: h.localEngineID, Timeout: localReadTimeout,
		Engine: func() engine.Engine { return h.Agent.Engine() }}
	return f
}

// localHost is Brine's own machine as a host, when its agent runs.
func (h *Handler) localHost(ctx context.Context) (hosts.Host, bool) {
	if !h.Deploys.LocalOn() {
		return hosts.Host{}, false
	}
	host := h.describedLocal(ctx)
	// The name is read each time, so that a new one shows at once.
	host.Name = h.ownName.first(machineNameOf(host.Description.GetHost().GetHostname()))
	return host, true
}

// describedLocal is what Brine's own agent last said of its host.
func (h *Handler) describedLocal(ctx context.Context) hosts.Host {
	h.localCache.mu.Lock()
	defer h.localCache.mu.Unlock()
	if !h.localCache.at.IsZero() && time.Since(h.localCache.at) < localDescribeFor {
		return h.localCache.host
	}
	// A failed description is kept as long as a good one, so an agent that is
	// down does not make every refresh wait for the timeout under the lock.
	host := hosts.Host{ID: hostdeploy.LocalHost}
	h.localCache.host, h.localCache.at = host, time.Now()
	client, err := h.Deploys.Client(hostdeploy.LocalHost)
	if err != nil {
		return host
	}
	// Kept for others too, so a reader that leaves does not make it a failure.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	d, err := client.Describe(ctx, &agentapi.DescribeRequest{})
	if err != nil {
		return host
	}
	h.localCache.engineID.Store(d.GetEngine().GetId())
	now := time.Now()
	host.Connected, host.ConnectedAt, host.LastSeen = true, now, now
	host.Description, host.DescribedAt = d, now
	h.localCache.host, h.localCache.at = host, now
	return host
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
		if !d.h.Deploys.LocalOn() {
			return nil, hosts.ErrNotFound
		}
		return d.h.Deploys.Client(id)
	}
	if d.paired == nil {
		return nil, hosts.ErrNotFound
	}
	return d.paired.Client(id)
}

// hostPageAllowed lets the owner read a host page: a paired host's while
// pairing is on, and Brine's own machine's while its agent runs.
func (h *hostPages) hostPageAllowed(w http.ResponseWriter, r *http.Request, id string) bool {
	if id == hostdeploy.LocalHost {
		w.Header().Set("Cache-Control", "no-store")
		if !h.Deploys.LocalOn() {
			http.NotFound(w, r)
			return false
		}
		return hostsOwner(w, r)
	}
	return h.hostsReadAllowed(w, r)
}
