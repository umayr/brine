package web

import (
	"bytes"
	"cmp"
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
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/updates"
)

// metricPages is the page that Prometheus reads.
type metricPages struct {
	*Handler
	data metricsData
}

// The Prometheus page. A scrape reads what Brine already holds: its own files,
// what its connections and background reads last saw, and the last drift check.
// It asks no host or engine anything and takes no stack lock. What Brine does
// not know has no series, or says so in a label: never a zero that reads as
// fine. Metric names and labels are a public contract; see docs/metrics.md.

// metricsData is what the page keeps between scrapes.
type metricsData struct {
	mu    sync.Mutex // one scrape at a time
	cache map[store.StackID]cachedSummary
}

// localHostLabel is the host label of Brine's own machine.
const localHostLabel = hostdeploy.LocalHost

// WatchLocalContainers reads this machine's containers now and then every
// interval until ctx ends. A scrape asks no engine, and the Watcher of the
// paired hosts never reads this machine, so without this nothing would renew
// its reading while no page is open.
func (h *Handler) WatchLocalContainers(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for ctx.Err() == nil {
		h.metrics.lookLocal(ctx)
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
}

// KeepLocalContainers runs list, a read of this machine's containers, and keeps
// its reading, as every one is, for what judges without asking an engine.
func (h *Handler) KeepLocalContainers(list func() ([]engine.ContainerInfo, error)) ([]engine.ContainerInfo, error) {
	return h.engines.ReadApart(hostdeploy.LocalHost, list)
}

// HeldFindings judges, by what Brine holds, the facts that alerts are made of:
// the stacks with their containers, records and backups, the disks and Brine's
// own backup. No engine or host is asked for its containers.
func (h *Handler) HeldFindings(ctx context.Context) (findings.Facts, findings.Result) {
	see := sight{held: true, records: true, backups: true, hosts: h.fleet != nil, disks: true}
	in, _ := h.home.gather(ctx, see, h.inventory())
	// A warning that is off stops no alert: a destination has its own tick box
	// for what it is told.
	in.Off = nil
	return in.Facts, findings.Judge(in.Facts, in.Now)
}

// lookLocal reads them once. The fleet keeps what it gave, or that it failed.
func (h *metricPages) lookLocal(ctx context.Context) {
	_, _ = h.engines.ReadContainers(ctx, hostdeploy.LocalHost)
	// The findings name stacks by it. Asked and saved here, a scrape has no
	// need to ask.
	h.machineName(ctx)
}

// heldLocal is this machine's containers as a scrape judges them: the last
// reading, unless that is outdated or a read has failed since.
func (h *Handler) heldLocal(now time.Time) (fleet.Reading, findings.Read) {
	rows, at, ok := h.engines.Latest(localHostLabel)
	if ok && now.Sub(at) < fleet.Fresh {
		return fleet.Reading{State: fleet.Known, Containers: rows, At: at}, findings.Done
	}
	if read := h.engines.Containers(localHostLabel); read.Why != "" {
		return read, findings.Failed
	}
	return fleet.Reading{}, findings.Unread
}

// findingMetrics counts what Needs attention would list, and what of it could
// not be judged.
func (h *metricPages) findingMetrics(e exposition) {
	see := sight{held: true, records: true, triggers: true, alerts: true, deliveries: true, backups: true,
		hosts: h.fleet != nil, disks: true, audit: true}
	in, _ := h.home.gather(context.Background(), see, h.inventory())
	judged := findings.Judge(in.Facts, in.Now)

	type series struct{ kind, severity string }
	found := map[series]int64{}
	for _, f := range judged.Findings {
		if !f.Other {
			found[series{string(f.Kind), string(f.Severity)}]++
		}
	}
	for _, s := range slices.SortedFunc(maps.Keys(found), func(a, b series) int {
		return cmp.Or(cmp.Compare(a.kind, b.kind), cmp.Compare(a.severity, b.severity))
	}) {
		e.add("brine_findings", found[s], "kind", s.kind, "severity", s.severity)
	}

	unjudged := map[findings.Source]int64{}
	for _, n := range judged.NotJudged {
		if !h.switchedOff(n.Source) {
			unjudged[n.Source]++
		}
	}
	// The containers of a host that was removed while stacks are still on it.
	for _, n := range h.home.removedHosts(in) {
		unjudged[n.Source]++
	}
	for _, source := range slices.Sorted(maps.Keys(unjudged)) {
		e.add("brine_findings_not_judged", unjudged[source], "source", string(source))
	}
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
func (h *metricPages) summarize(st *store.Stack, host string) (stackSummary, error) {
	stamp, err := h.Deploys.Requests.Store.Stamp(st.ID)
	if errors.Is(err, fs.ErrNotExist) {
		delete(h.data.cache, st.ID)
		return stackSummary{}, nil
	}
	if err != nil {
		return stackSummary{}, err
	}
	if c, ok := h.data.cache[st.ID]; ok && c.host == host && c.born.Equal(st.CreatedAt) && c.stamp.Equal(stamp) {
		return c.summary, nil
	}
	recs, err := h.Deploys.Requests.Store.ListSince(st.ID, st.CreatedAt)
	if err != nil {
		return stackSummary{}, err
	}
	noted, err := h.Deploys.Requests.Store.Noted(st.ID)
	if err != nil {
		return stackSummary{}, err
	}
	s := summarizeRecords(recs, noted, host, st.CreatedAt, h.Deploys.PendingAfter())
	delete(h.data.cache, st.ID)
	// A folder changed this recently may change again within the same tick of
	// the file system's clock, so it is read again next time.
	if time.Since(stamp) > 2*time.Second {
		h.data.cache[st.ID] = cachedSummary{host: host, born: st.CreatedAt, stamp: stamp, summary: s}
	}
	return s, nil
}

func summarizeRecords(recs []*hostdeploy.Record, noted hostdeploy.Noted, host string, born time.Time, pendingAfter time.Duration) stackSummary {
	s := stackSummary{services: map[string]*serviceSaves{}}
	var newest, deployed *hostdeploy.Record // any request but a job or save; the newest deploy that succeeded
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
		if r.ActionName() != hostdeploy.ActionJob && r.ActionName() != hostdeploy.ActionSave && (newest == nil || at.After(newest.Sent())) {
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
	{"brine_findings", "Needs attention findings. Read it with brine_findings_not_judged."},
	{"brine_findings_not_judged", "Reads of a source that nothing was judged from."},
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

// ServeMetrics answers a scrape. It is 404 while metrics are off; who may ask
// is decided by the authentication middleware.
func (h *Handler) ServeMetrics(w http.ResponseWriter, r *http.Request, version string) {
	if !h.metricsOn() {
		http.NotFound(w, r)
		return
	}
	body := h.metrics.collectMetrics(version, time.Now())
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(body)
}

func (h *metricPages) collectMetrics(version string, now time.Time) []byte {
	h.data.mu.Lock()
	defer h.data.mu.Unlock()
	if h.data.cache == nil {
		h.data.cache = map[store.StackID]cachedSummary{}
	}
	e := exposition{}
	e.add("brine_build_info", 1, "version", version)

	labels := map[string]string{localHostLabel: localHostLabel}
	containers := map[string][]engine.ContainerInfo{} // by host, only where the last read is current
	// This machine's by whoever read it last, also without its engine's ID, which
	// is not known where Brine's own agent did not start.
	rows, at, ok := h.engines.Latest(localHostLabel)
	if !at.IsZero() {
		e.add("brine_host_containers_timestamp_seconds", at.Unix(), "host", localHostLabel)
	}
	if ok && now.Sub(at) < fleet.Fresh {
		containers[localHostLabel] = rows
	}
	if h.fleet != nil {
		paired := h.fleet.dir.List()
		names := pairedNames(h.machineName(context.Background()), paired)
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
			if at := h.fleet.engines.ReadAt(host.ID); !at.IsZero() {
				e.add("brine_host_containers_timestamp_seconds", at.Unix(), "host", label)
			}
			if read := h.fleet.engines.Containers(host.ID); host.Connected && host.Refused == "" && read.State == fleet.Known {
				containers[host.ID] = read.Containers
			}
		}
	}

	h.findingMetrics(e)

	stacks, err := h.Stacks.List()
	e.flag("brine_stacks_readable", err == nil)
	if err != nil {
		return e.bytes()
	}
	backups := h.backups.backupMetrics()
	present := map[store.StackID]bool{}
	for _, st := range stacks {
		hostID := st.Host
		if hostID == "" {
			hostID = localHostLabel
		}
		label, known := labels[hostID]
		if !known {
			continue // its host is no longer paired
		}
		present[st.ID] = true
		h.stackMetrics(e, st, hostID, label, containers, now)
		h.updateMetrics(e, st, "host", label, "stack", st.Name)
		backups(e, st, "host", label, "stack", st.Name)
	}
	for id := range h.data.cache {
		if !present[id] {
			delete(h.data.cache, id)
		}
	}
	return e.bytes()
}

func (h *metricPages) stackMetrics(e exposition, st *store.Stack, hostID, host string, containers map[string][]engine.ContainerInfo, now time.Time) {
	labels := []string{"host", host, "stack", st.Name}
	with := func(more ...string) []string { return append(slices.Clone(labels), more...) }
	e.add("brine_stack_info", 1, labels...)
	s, err := h.summarize(st, hostID)
	e.flag("brine_stack_records_readable", err == nil, labels...)

	pendingAfter := h.Deploys.PendingAfter()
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
	if v, ok := h.Deploys.LastDrift(st.ID, s.driftKey); ok {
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
func (h *metricPages) updateMetrics(e exposition, st *store.Stack, labels ...string) {
	r, ok := h.Deploys.CheckedUpdates(st)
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
