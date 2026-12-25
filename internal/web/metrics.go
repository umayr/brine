package web

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/updates"
)

// The Prometheus page. A scrape reads what Brine already holds: its own files,
// what its connections and background reads last saw, and the last drift check.
// It asks no host or engine anything and takes no stack lock. What Brine does
// not know has no series, or says so in a label: never a zero that reads as
// fine. Metric names and labels are a public contract; see docs/metrics.md.

// metricsData is what the page keeps between scrapes.
type metricsData struct {
	records *hostdeploy.Store // nil while metrics are off

	mu    sync.Mutex // one scrape at a time
	cache map[string]cachedSummary

	lookMu sync.Mutex
	look   localLook
}

// localLook is the newest background read of this machine's containers.
type localLook struct {
	at     time.Time // of the newest read that succeeded
	failed bool      // the newest read did not
	rows   []engine.ContainerInfo
}

// localHostLabel is the host label of Brine's own machine.
const localHostLabel = hostdeploy.LocalHost

// EnableMetrics is startup-only: serves the Prometheus page from records.
func (h *Handler) EnableMetrics(records *hostdeploy.Store) { h.metrics.records = records }

// WatchLocalContainers reads this machine's containers now and then every
// interval until ctx ends, so that a scrape never has to.
func (h *Handler) WatchLocalContainers(ctx context.Context, every time.Duration) {
	if h.agent == nil || h.agent.Engine() == nil {
		return
	}
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for ctx.Err() == nil {
		h.lookLocal(ctx)
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
}

func (h *Handler) lookLocal(ctx context.Context) {
	read, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	rows, err := h.agent.Engine().ListContainers(read)
	if ctx.Err() != nil {
		return
	}
	h.metrics.lookMu.Lock()
	defer h.metrics.lookMu.Unlock()
	if err != nil {
		h.metrics.look.failed, h.metrics.look.rows = true, nil
		return
	}
	h.metrics.look = localLook{at: time.Now(), rows: rows}
}

// stackSummary is what the records of one stack say. Times that decide whether
// a request is still running are kept, and judged at each scrape.
type stackSummary struct {
	lastSent    time.Time // of the newest deploy or update; zero when none
	lastOutcome hostdeploy.Outcome
	// unanswered is when the oldest request without an answer was sent, and
	// newestOpen when the newest request was, if it has no answer yet.
	unanswered, newestOpen time.Time
	outcomeUnknown         bool
	dataUnknown            int
	// Expired snapshots whose removal failed, or has no known end.
	removalsFailed, removalsUnknown int
	services                        map[string]*serviceSaves
	driftKey                        string // as h.drift keys a check; empty when there is nothing to compare
}

type serviceSaves struct {
	saved  time.Time // the newest save that succeeded; zero when none did
	tried  time.Time
	result string // of the newest save attempted: saved, failed or unknown
}

type cachedSummary struct {
	host        string
	born, stamp time.Time
	summary     stackSummary
}

// summarize is the stack's summary, read again only when its records changed.
func (h *Handler) summarize(st *store.Stack, host string) (stackSummary, error) {
	stamp, err := h.metrics.records.Stamp(st.Name)
	if errors.Is(err, fs.ErrNotExist) {
		delete(h.metrics.cache, st.Name)
		return stackSummary{}, nil
	}
	if err != nil {
		return stackSummary{}, err
	}
	if c, ok := h.metrics.cache[st.Name]; ok && c.host == host && c.born.Equal(st.CreatedAt) && c.stamp.Equal(stamp) {
		return c.summary, nil
	}
	recs, err := h.metrics.records.ListSince(st.Name, st.CreatedAt)
	if err != nil {
		return stackSummary{}, err
	}
	noted, err := h.metrics.records.Noted(st.Name)
	if err != nil {
		return stackSummary{}, err
	}
	s := summarizeRecords(recs, noted, host, st.CreatedAt, h.deploys.PendingAfter())
	delete(h.metrics.cache, st.Name)
	// A folder changed this recently may change again within the same tick of
	// the file system's clock, so it is read again next time.
	if time.Since(stamp) > 2*time.Second {
		h.metrics.cache[st.Name] = cachedSummary{host: host, born: st.CreatedAt, stamp: stamp, summary: s}
	}
	return s, nil
}

func summarizeRecords(recs []*hostdeploy.Record, noted hostdeploy.Noted, host string, born time.Time, pendingAfter time.Duration) stackSummary {
	s := stackSummary{services: map[string]*serviceSaves{}}
	var newest, deployed *hostdeploy.Record // any request but a job; the newest deploy that succeeded
	for _, r := range recs {
		if r.Host != host || r.State == hostdeploy.StateReviewed {
			continue
		}
		at := r.Sent()
		open := !r.Fenced && (r.Outcome == "" || r.Outcome == hostdeploy.OutcomeRunning)
		if open && (s.unanswered.IsZero() || at.Before(s.unanswered)) {
			s.unanswered = at
		}
		if r.Outcome == hostdeploy.OutcomeUnknown && r.Unresolved() {
			s.outcomeUnknown = true
		}
		if r.ActionName() != hostdeploy.ActionJob && (newest == nil || at.After(newest.Sent())) {
			newest = r
		}
		if hostdeploy.IsDeploy(r.ActionName()) && !r.Fenced {
			if at.After(s.lastSent) {
				s.lastSent, s.lastOutcome = at, r.Outcome
			}
			if r.Succeeded() && len(r.Services()) == 0 && (deployed == nil || at.After(deployed.Sent())) {
				deployed = r
			}
		}
		for _, x := range hostdeploy.SnapshotResults(r) {
			if x.Operation != "save" || x.State != "saved" && x.State != "failed" && x.State != "unknown" {
				continue
			}
			v := s.services[x.Service]
			if v == nil {
				v = &serviceSaves{}
				s.services[x.Service] = v
			}
			if x.State == "saved" && at.After(v.saved) {
				v.saved = at
			}
			if at.After(v.tried) {
				v.tried, v.result = at, x.State
			}
		}
	}
	if newest != nil && !newest.Fenced && (newest.Outcome == "" || newest.Outcome == hostdeploy.OutcomeRunning) {
		s.newestOpen = newest.Sent()
	}
	// A service the newest deploy no longer has keeps no series.
	if kept := planServices(deployed); len(kept) > 0 {
		for name := range s.services {
			if !kept[name] {
				delete(s.services, name)
			}
		}
	}
	s.dataUnknown = len(noted.With(hostdeploy.DataUnknown(recs, host), recs, host, born))
	for _, x := range hostdeploy.StuckRemovals(recs, host) {
		if x.State == "remove_unknown" {
			s.removalsUnknown++
		} else {
			s.removalsFailed++
		}
	}
	if d := deploys.StateFrom(recs, host, pendingAfter); d.Last != nil {
		s.driftKey = d.Last.RequestID + " " + d.Newest
	}
	return s
}

// planServices are the services with a container in the record's plan, or none
// when there is no plan to read.
func planServices(r *hostdeploy.Record) map[string]bool {
	var plan agentapi.DeployPlan
	if r == nil || protojson.Unmarshal(r.Plan, &plan) != nil {
		return nil
	}
	out := map[string]bool{}
	for _, c := range plan.GetChanges() {
		if c.GetResource().GetKind() == "container" && c.GetVerb() != "remove" && c.GetResource().GetService() != "" {
			out[c.GetResource().GetService()] = true
		}
	}
	return out
}

// deployResult is the bounded word for a deploy's outcome.
func deployResult(outcome hostdeploy.Outcome, sent, now time.Time, pendingAfter time.Duration) string {
	switch outcome {
	case hostdeploy.OutcomeSucceeded, hostdeploy.OutcomeFailed, hostdeploy.OutcomeDeclined, hostdeploy.OutcomeCancelled:
		return string(outcome)
	case "", hostdeploy.OutcomeRunning:
		if now.Sub(sent) <= pendingAfter {
			return "running"
		}
		return "no_answer"
	}
	return "unknown"
}

// The families of the page, in the order it lists them.
var metricFamilies = []struct{ name, help string }{
	{"brine_build_info", "Brine's version."},
	{"brine_stacks_readable", "Whether Brine could list its stacks (1) or not (0)."},
	{"brine_stack_info", "One series for each stack."},
	{"brine_stack_records_readable", "Whether the stack's deploy records could be read (1) or not (0)."},
	{"brine_stack_last_deploy_info", "Result of the newest deploy or update."},
	{"brine_stack_last_deploy_timestamp_seconds", "When the newest deploy or update was sent."},
	{"brine_stack_operation_unanswered", "Whether a request has had no answer for longer than the deploy timeout."},
	{"brine_stack_operation_outcome_unknown", "Whether an unacknowledged request has an unknown outcome."},
	{"brine_stack_update_interrupted", "Whether containers an update set aside were there at the last look."},
	{"brine_stack_data_unknown_services", "Services whose data a restore left unknown."},
	{"brine_stack_snapshot_removals_unfinished", "Expired snapshots whose removal failed or has no known end."},
	{"brine_stack_drift_info", "What the last drift check since the newest request found."},
	{"brine_stack_drift_check_timestamp_seconds", "When that drift check ran."},
	{"brine_service_last_save_info", "Result of the newest save of the service's data."},
	{"brine_service_snapshot_timestamp_seconds", "When the request that made the newest saved snapshot was sent."},
	{"brine_service_update_info", "Whether the registry has a newer image for the service, at the last check."},
	{"brine_stack_update_check_timestamp_seconds", "When the oldest of the stack's answers about newer images was asked for."},
	{"brine_stack_backup_readable", "Whether the stack's backup schedule and runs could be read (1) or not (0)."},
	{"brine_stack_last_backup_info", "Result of the newest recorded backup."},
	{"brine_stack_last_backup_timestamp_seconds", "When the newest recorded backup was queued, or was due."},
	{"brine_stack_last_backup_success_timestamp_seconds", "When the newest successful backup was queued."},
	{"brine_host_connected", "Whether the paired host's agent is connected."},
	{"brine_host_refused", "Whether Brine refuses to use the paired host."},
	{"brine_host_agent_version_match", "Whether the agent last reported the same release as Brine."},
	{"brine_host_last_seen_timestamp_seconds", "When the agent last answered."},
	{"brine_host_containers_timestamp_seconds", "When Brine last read the host's containers."},
}

// exposition collects samples by family, in the Prometheus text format.
type exposition map[string]*bytes.Buffer

var labelEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

// add adds one sample; labels are name, value pairs.
func (e exposition) add(name string, value int64, labels ...string) {
	b := e[name]
	if b == nil {
		b = &bytes.Buffer{}
		e[name] = b
	}
	b.WriteString(name)
	sep := byte('{')
	for i := 0; i+1 < len(labels); i += 2 {
		b.WriteByte(sep)
		sep = ','
		b.WriteString(labels[i] + `="` + labelEscaper.Replace(strings.ToValidUTF8(labels[i+1], "\uFFFD")) + `"`)
	}
	if sep == ',' {
		b.WriteByte('}')
	}
	b.WriteString(" " + strconv.FormatInt(value, 10) + "\n")
}

func (e exposition) flag(name string, on bool, labels ...string) {
	var v int64
	if on {
		v = 1
	}
	e.add(name, v, labels...)
}

func (e exposition) bytes() []byte {
	var out bytes.Buffer
	for _, f := range metricFamilies {
		if b := e[f.name]; b != nil {
			out.WriteString("# HELP " + f.name + " " + f.help + "\n# TYPE " + f.name + " gauge\n")
			out.Write(b.Bytes())
		}
	}
	return out.Bytes()
}

// hostLabels names each paired host. Names need not be unique, and two series
// with the same labels would fail the whole scrape, so a repeated name (or the
// name of Brine's own machine) gets a number, in the order they were paired.
func hostLabels(paired []hosts.Host) map[string]string {
	paired = slices.Clone(paired)
	slices.SortStableFunc(paired, func(a, b hosts.Host) int { return a.PairedAt.Compare(b.PairedAt) })
	out, taken := map[string]string{}, map[string]bool{localHostLabel: true}
	for _, host := range paired {
		label := host.Name
		for n := 2; taken[label]; n++ {
			label = host.Name + "#" + strconv.Itoa(n)
		}
		out[host.ID], taken[label] = label, true
	}
	return out
}

// ServeMetrics answers a scrape. It is 404 while metrics are off; who may ask
// is decided by the authentication middleware.
func (h *Handler) ServeMetrics(w http.ResponseWriter, r *http.Request, version string) {
	if h.metrics.records == nil {
		http.NotFound(w, r)
		return
	}
	body := h.collectMetrics(version, time.Now())
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(body)
}

func (h *Handler) collectMetrics(version string, now time.Time) []byte {
	h.metrics.mu.Lock()
	defer h.metrics.mu.Unlock()
	if h.metrics.cache == nil {
		h.metrics.cache = map[string]cachedSummary{}
	}
	e := exposition{}
	e.add("brine_build_info", 1, "version", version)

	h.metrics.lookMu.Lock()
	local := h.metrics.look
	h.metrics.lookMu.Unlock()
	if !local.at.IsZero() {
		e.add("brine_host_containers_timestamp_seconds", local.at.Unix(), "host", localHostLabel)
	}

	labels := map[string]string{localHostLabel: localHostLabel}
	containers := map[string][]engine.ContainerInfo{} // by host, only where the last look is current
	if !local.failed && !local.at.IsZero() && now.Sub(local.at) < attentionHostFresh {
		containers[localHostLabel] = local.rows
	}
	if h.hosts != nil {
		paired := h.hosts.dir.List()
		names := hostLabels(paired)
		for _, host := range paired {
			label := names[host.ID]
			labels[host.ID] = label
			e.flag("brine_host_connected", host.Connected, "host", label)
			e.flag("brine_host_refused", host.Refused != "", "host", label)
			if agent := host.Description.GetAgentVersion(); hosts.IsRelease(agent) && hosts.IsRelease(version) {
				e.flag("brine_host_agent_version_match", agent == version, "host", label)
			}
			if !host.LastSeen.IsZero() {
				e.add("brine_host_last_seen_timestamp_seconds", host.LastSeen.Unix(), "host", label)
			}
			if at := h.hosts.engines.containersReadAt(host.ID); !at.IsZero() {
				e.add("brine_host_containers_timestamp_seconds", at.Unix(), "host", label)
			}
			if read := h.hosts.engines.lastContainers(host); host.Connected && host.Refused == "" && read.Read {
				containers[host.ID] = read.Rows
			}
		}
	}

	stacks, err := h.store.List()
	e.flag("brine_stacks_readable", err == nil)
	if err != nil {
		return e.bytes()
	}
	backups := h.backupMetrics()
	present := map[string]bool{}
	for _, st := range stacks {
		hostID := st.Host
		if hostID == "" {
			hostID = localHostLabel
		}
		label, known := labels[hostID]
		if !known {
			continue // its host is no longer paired
		}
		present[st.Name] = true
		h.stackMetrics(e, st, hostID, label, containers, now)
		h.updateMetrics(e, st, "host", label, "stack", st.Name)
		backups(e, st, "host", label, "stack", st.Name)
	}
	for name := range h.metrics.cache {
		if !present[name] {
			delete(h.metrics.cache, name)
		}
	}
	return e.bytes()
}

func (h *Handler) stackMetrics(e exposition, st *store.Stack, hostID, host string, containers map[string][]engine.ContainerInfo, now time.Time) {
	labels := []string{"host", host, "stack", st.Name}
	with := func(more ...string) []string { return append(slices.Clone(labels), more...) }
	e.add("brine_stack_info", 1, labels...)
	s, err := h.summarize(st, hostID)
	e.flag("brine_stack_records_readable", err == nil, labels...)

	pendingAfter := h.deploys.PendingAfter()
	// A request still within its time is the update at work, not one interrupted.
	if rows, ok := containers[hostID]; ok && (s.newestOpen.IsZero() || now.Sub(s.newestOpen) > pendingAfter) {
		e.flag("brine_stack_update_interrupted", slices.ContainsFunc(rows, func(c engine.ContainerInfo) bool {
			return c.Stack == st.Name && engine.SetAside(c)
		}), labels...)
	}
	if err != nil {
		return
	}
	if !s.lastSent.IsZero() {
		e.add("brine_stack_last_deploy_info", 1, with("result", deployResult(s.lastOutcome, s.lastSent, now, pendingAfter))...)
		e.add("brine_stack_last_deploy_timestamp_seconds", s.lastSent.Unix(), labels...)
	}
	e.flag("brine_stack_operation_unanswered", !s.unanswered.IsZero() && now.Sub(s.unanswered) > pendingAfter, labels...)
	e.flag("brine_stack_operation_outcome_unknown", s.outcomeUnknown, labels...)
	e.add("brine_stack_data_unknown_services", int64(s.dataUnknown), labels...)
	e.add("brine_stack_snapshot_removals_unfinished", int64(s.removalsFailed), with("result", "failed")...)
	e.add("brine_stack_snapshot_removals_unfinished", int64(s.removalsUnknown), with("result", "unknown")...)
	if v, ok := h.driftCache.seen(st.Name, s.driftKey); ok {
		e.add("brine_stack_drift_info", 1, with("state", v.Running)...)
		e.add("brine_stack_drift_check_timestamp_seconds", v.At.Unix(), labels...)
	}
	for _, name := range slices.Sorted(maps.Keys(s.services)) {
		v := s.services[name]
		e.add("brine_service_last_save_info", 1, with("service", name, "result", v.result)...)
		if !v.saved.IsZero() {
			e.add("brine_service_snapshot_timestamp_seconds", v.saved.Unix(), with("service", name)...)
		}
	}
}

// updateMetrics has no series for what was not checked.
func (h *Handler) updateMetrics(e exposition, st *store.Stack, labels ...string) {
	if h.imageUpdates.checker == nil {
		return
	}
	r, ok := h.imageUpdates.checker.Result(updateStack(st))
	if !ok {
		return
	}
	for _, s := range r.Services {
		if s.State != updates.NotRunning {
			e.add("brine_service_update_info", 1, append(slices.Clone(labels), "service", s.Service, "state", s.State)...)
		}
	}
	if at := r.Asked(); at != nil {
		e.add("brine_stack_update_check_timestamp_seconds", at.Unix(), labels...)
	}
}
