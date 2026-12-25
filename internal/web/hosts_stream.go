package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
)

const (
	// hostStreamLife bounds one browser connection. The page connects again,
	// keeping its chart, so a stalled connection cannot live forever.
	hostStreamLife = 10 * time.Minute
	// hostStreamOnce is how long a one-off refresh waits for its two samples.
	hostStreamOnce  = 15 * time.Second
	hostStreamPing  = 10 * time.Second
	maxStreamHosts  = 128 // as many as fit in the address through a proxy
	hostStreamQueue = 128
)

// hostEvent is one server-sent event. A sample carries what the agent reported,
// unmodified: the browser decides how to draw it and what is stale, from when
// it received each sample. Unset optional values stay unset (null).
type hostEvent struct {
	Host string `json:"host"`
	// Kind is "sample" or "state".
	Kind string `json:"kind"`

	// State: streaming, disconnected, off, unavailable, ended or done. Reason is
	// the agent's fixed reason code, or empty.
	State  string `json:"state,omitempty"`
	Reason string `json:"reason,omitempty"`

	SampledAtMS      int64    `json:"sampled_at,omitempty"`
	CPU              *float64 `json:"cpu,omitempty"`
	MemoryTotal      *uint64  `json:"memory_total,omitempty"`
	MemoryAvailable  *uint64  `json:"memory_available,omitempty"`
	Load             *float64 `json:"load,omitempty"`
	DiskTotal        *uint64  `json:"disk_total,omitempty"`
	DiskAvailable    *uint64  `json:"disk_available,omitempty"`
	EngineID         string   `json:"engine_id,omitempty"`
	EngineSet        bool     `json:"engine_set,omitempty"`
	EngineChanged    bool     `json:"engine_changed,omitempty"`
	ServerReceivedMS int64    `json:"received_at,omitempty"`
}

// hostsStream relays StreamHostMetrics for the hosts named in ?host=, as
// server-sent events. The agent samples only while this request is open.
func (h *Handler) hostsStream(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	ids := slices.Compact(slices.Sorted(slices.Values(query["host"])))
	// Brine's own machine needs its agent; any other host needs pairing on.
	paired := len(ids) == 0 || slices.ContainsFunc(ids, func(id string) bool { return id != hostdeploy.LocalHost })
	if paired && !h.hostsReadAllowed(w, r) || !paired && !h.hostPageAllowed(w, r, hostdeploy.LocalHost) {
		return
	}
	if len(ids) == 0 || len(ids) > maxStreamHosts {
		http.Error(w, fmt.Sprintf("Name between 1 and %d hosts", maxStreamHosts), http.StatusBadRequest)
		return
	}
	once := query.Get("once") == "1"
	interval := uint32(5)
	if !once {
		n, err := strconv.Atoi(query.Get("interval"))
		if err != nil || !slices.Contains([]int{5, 10, 30, 60}, n) {
			http.Error(w, "interval must be 5, 10, 30 or 60", http.StatusBadRequest)
			return
		}
		interval = uint32(n)
	} else {
		interval = 1
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	ctx := r.Context()
	if auth.CookieAuthenticated(r) && h.auth != nil {
		live, release, ok := h.auth.SessionContext(r)
		if !ok {
			http.Error(w, "Session unavailable", http.StatusForbidden)
			return
		}
		defer release()
		ctx = live
	}
	life := hostStreamLife
	if once {
		life = hostStreamOnce
	}
	ctx, cancel := context.WithTimeout(ctx, life)
	defer cancel()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	fmt.Fprint(w, ": ok\n\n")
	flusher.Flush()

	dir := h.hostDirectory(ctx)
	events := make(chan hostEvent, hostStreamQueue)
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			relayHost(ctx, dir, id, interval, once, events)
		}()
	}
	go func() { wg.Wait(); close(events) }()

	ping := time.NewTicker(hostStreamPing)
	defer ping.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n")
		case ev, open := <-events:
			if !open {
				return
			}
			if ev.Kind == "sample" {
				h.noteSample(ev)
			}
			data, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Kind, data)
		}
		flusher.Flush()
	}
}

// relayHost sends one host's samples to out until the stream, the connection or
// ctx ends. It always says why it stopped.
func relayHost(ctx context.Context, dir hosts.Directory, id string, interval uint32, once bool, out chan<- hostEvent) {
	send := func(ev hostEvent) bool {
		ev.Host = id
		select {
		case out <- ev:
			return true
		case <-ctx.Done():
			return false
		}
	}
	state := func(state string, err error) {
		reason := ""
		if err != nil {
			reason = string(agentapi.ReasonOf(err))
		}
		send(hostEvent{Kind: "state", State: state, Reason: reason})
	}
	host, found := dir.Get(id)
	if !found {
		state("gone", nil)
		return
	}
	if !hasFeature(host.Description, agentapi.Feature_FEATURE_HOST_METRICS) {
		if host.Description == nil {
			state("unknown", nil)
		} else {
			state("off", nil)
		}
		return
	}
	client, err := dir.Client(id)
	if err != nil {
		state("disconnected", nil)
		return
	}
	stream, err := client.StreamHostMetrics(ctx, &agentapi.StreamHostMetricsRequest{IntervalSeconds: interval})
	if err != nil {
		state("unavailable", err)
		return
	}
	if !send(hostEvent{Kind: "state", State: "streaming"}) {
		return
	}
	engine := ""
	if e := host.Description.GetEngine(); e != nil {
		engine = e.GetId()
	}
	samples := 0
	for {
		msg, err := stream.Recv()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if errors.Is(err, io.EOF) {
				state("ended", nil)
			} else if status.Code(err) == codes.Canceled {
				state("ended", nil)
			} else {
				state("ended", err)
			}
			return
		}
		ev := hostEvent{Kind: "sample", ServerReceivedMS: time.Now().UnixMilli()}
		if t := msg.GetSampledAt(); t != nil {
			ev.SampledAtMS = t.AsTime().UnixMilli()
		}
		ev.CPU = msg.CpuUsedRatio
		ev.MemoryTotal, ev.MemoryAvailable = msg.MemoryTotalBytes, msg.MemoryAvailableBytes
		ev.Load = msg.LoadPerCore
		if msg.EngineId != nil && *msg.EngineId != "" {
			ev.EngineSet, ev.EngineID = true, *msg.EngineId
			if d := msg.GetEngineDisk(); d != nil && d.GetTotalBytes() > 0 {
				total, avail := d.GetTotalBytes(), d.GetAvailableBytes()
				ev.DiskTotal, ev.DiskAvailable = &total, &avail
			}
			// A different engine answered: earlier readings do not describe it.
			if engine != "" && engine != ev.EngineID {
				ev.EngineChanged = true
			}
			engine = ev.EngineID
		}
		if !send(ev) {
			return
		}
		samples++
		if once && samples >= 2 {
			state("done", nil)
			return
		}
	}
}
