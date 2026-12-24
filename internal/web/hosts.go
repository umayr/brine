package web

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/store"
)

// The navigation label and base path of the hosts pages are defined here and
// nowhere else. Templates, the palette and the keyboard layer read them from
// the page, so renaming the section is one edit.
const (
	hostsLabel = "Hosts"
	hostsPath  = "/hosts"
)

// hostsAccess is what the pages need from the agent connection.
type hostsAccess struct {
	dir     hosts.Directory
	pairing hosts.Pairing
	now     func() time.Time
	engines *hostEngines
}

// EnableHosts is startup-only. It turns on the Hosts pages, which list the
// paired hosts and add or remove them. Until it is called, with both values,
// the pages answer 404 and the navigation has no Hosts entry.
func (h *Handler) EnableHosts(dir hosts.Directory, pairing hosts.Pairing) {
	if dir == nil || pairing == nil {
		h.hosts = nil
		return
	}
	h.hosts = &hostsAccess{dir: dir, pairing: pairing, now: time.Now, engines: newHostEngines(dir)}
	h.hosts.engines.serviceOK = h.hostServiceOK
}

func (h *Handler) hostsOn() bool { return h.hosts != nil }

// SetPairingOff is startup-only: no host can be paired or edited, for reason, one
// sentence that the Hosts page shows.
func (h *Handler) SetPairingOff(reason string) { h.pairingOff = reason }

// SetLoopbackOnly is startup-only: Brine listens on this computer only, which
// the Hosts page says while no host is paired.
func (h *Handler) SetLoopbackOnly() { h.loopbackOnly = true }

// pairingOffReason is why no host can be paired, or "" when one can.
func (h *Handler) pairingOffReason() string {
	if h.hosts == nil {
		return "Pairing needs sign-in: restart Brine without --no-auth."
	}
	return h.pairingOff
}

// mountHosts registers the routes. They are always registered so that the audit
// table is the same whether or not hosts are enabled; a handler answers 404
// while they are off.
func (h *Handler) mountHosts(r chi.Router, timeouts httpx.Timeouts) {
	// The stream must not be cut by a request timeout.
	r.Get("/web/hosts/stream", h.hostsStream)
	r.Get("/web/hosts/{host}/containers/{id}/logs", h.hostContainerLogs)
	r.Group(func(r chi.Router) {
		r.Use(httpx.Timeout(timeouts.Default))
		r.Get(hostsPath, h.hostsList)
		r.Get(hostsPath+"/{id}", h.hostDetail)
		r.Post(hostsPath+"/join", h.hostsJoin)
		r.Post(hostsPath+"/{id}/revoke", h.hostRevoke)
		r.Get(hostsPath+"/{id}/containers/{cid}", h.hostContainerDetail)
		r.Get("/web/host-groups/{host}", h.containerGroup)
		r.Get("/web/hosts/{host}/summary", h.hostSummaryPage)
		r.Get("/web/attention/hosts", h.attentionHosts)
		r.Get("/web/hosts/{host}/containers/{id}/metrics", h.hostContainerMetrics)
		r.Get("/web/hosts/{host}/history", h.hostMetricsHistory)
	})
}

// hostsReadAllowed lets only the owner read host pages. They show addresses and
// versions of machines that run Brine's agent.
func (h *Handler) hostsReadAllowed(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Cache-Control", "no-store")
	if h.hosts == nil {
		http.NotFound(w, r)
		return false
	}
	return hostsOwner(w, r)
}

// hostsOwner lets only a signed-in account in; the role table says which.
func hostsOwner(w http.ResponseWriter, r *http.Request) bool {
	if !auth.Authenticated(r) {
		http.Error(w, "Authentication is required", http.StatusUnauthorized)
		return false
	}
	if !auth.IsAccount(r) {
		http.Error(w, "Only the owner can open Hosts", http.StatusForbidden)
		return false
	}
	return true
}

// hostsWriteAllowed is for changes: an interactive owner session, which has
// passed the CSRF check. API tokens, members and scoped keys are refused.
func (h *Handler) hostsWriteAllowed(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Cache-Control", "no-store")
	if h.hosts == nil {
		http.NotFound(w, r)
		return false
	}
	if !auth.CookieAuthenticated(r) {
		writeHostJSON(w, http.StatusForbidden, map[string]any{"error": "Adding and removing hosts needs the owner signed in with a browser session."})
		return false
	}
	return true
}

// ---------------------------------------------------------------- view models

// fact is one reported value. An unset value is unknown, never zero or empty.
type fact struct {
	Text  string
	Known bool
}

func known(text string) fact { return fact{Text: text, Known: text != ""} }

// Render shows the value, or a dash that says it was not reported.
func (f fact) Render() template.HTML {
	if f.Known {
		return template.HTML(template.HTMLEscapeString(f.Text))
	}
	return `<span class="hosts-unknown" title="not reported">—</span>`
}

// hostStamp is a time shown relative, with the exact time on hover and focus.
type hostStamp struct {
	ISO, Exact string
}

func hostStampOf(t time.Time) (hostStamp, bool) {
	if t.IsZero() {
		return hostStamp{}, false
	}
	return hostStamp{ISO: t.UTC().Format(time.RFC3339), Exact: t.UTC().Format("2006-01-02 15:04:05 UTC")}, true
}

// Hosts page state labels. Each is a different situation and keeps its own tone.
const (
	hostConnected    = "Connected"
	hostEngineDown   = "Engine unavailable"
	hostDisconnected = "Disconnected"
	hostRefused      = "Refused"
)

type hostView struct {
	ID, Name, Href string
	// Title is Name as lists and headings show it, told apart from another
	// host of the same name. Here marks the machine Brine runs on.
	Title string
	Here  bool
	// Last is what a silent host last reported, or nil.
	Last *hostLast
	// RowHref is where the list's row opens. Socket and Location are of Brine's
	// own machine; Location is empty when its engine is a local one.
	RowHref, Socket, Location string

	Tone, Label, Note string
	// Reason is the full reason a host was refused, for its own page; Note
	// is the short form the list shows.
	Reason    string
	Connected bool
	Described bool
	// LastKnown marks details read from an earlier connection.
	LastKnown bool
	// Local is Brine's own machine: it is not paired, so it has no address,
	// pairing time, Edit or Revoke.
	Local bool

	Access, AccessTone string // "" tone is normal text
	AccessKnown        bool

	Engine, EngineNote string
	EngineKnown        bool
	EngineDown         bool

	// Metrics says what the CPU, Memory and Disk cells can show: live, off,
	// waiting or none.
	Metrics     string
	MetricsNote string

	LastSeen    hostStamp
	HasLastSeen bool
	Paired      hostStamp
	// Joined is when the host last used a join command, for the dialog that
	// waits for one to be run.
	Joined     string
	HasPaired  bool
	RemoteAddr fact

	// EditAccess and EditEngine prefill the dialog that changes the host. They
	// fall back to the safe choices when the host has not said.
	EditAccess, EditEngine string
	// EditConsole is whether the host's agent offers consoles now.
	EditConsole bool

	AgentVersion, DillVersion fact
	OS                        fact
	CPUs, Memory              fact
}

func accessView(a agentapi.Access) (label, tone string, ok bool) {
	switch a {
	case agentapi.Access_ACCESS_DEPLOY:
		return "Deploy", "", true
	case agentapi.Access_ACCESS_READ_ONLY:
		return "Read-only", "warn", true
	}
	return "Unknown", "", false
}

func engineName(kind agentapi.EngineKind) string {
	switch kind {
	case agentapi.EngineKind_ENGINE_KIND_DOCKER:
		return "Docker"
	case agentapi.EngineKind_ENGINE_KIND_PODMAN:
		return "Podman"
	}
	return "Engine"
}

func hostBytes(n uint64) string {
	const gib = 1 << 30
	const mib = 1 << 20
	switch {
	case n >= gib:
		v := float64(n) / gib
		if v >= 100 || v == float64(uint64(v)) {
			return fmt.Sprintf("%.0f GiB", v)
		}
		return fmt.Sprintf("%.1f GiB", v)
	case n >= mib:
		return fmt.Sprintf("%.0f MiB", float64(n)/mib)
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

func hasFeature(d *agentapi.DescribeResponse, f agentapi.Feature) bool {
	return d != nil && slices.Contains(d.GetFeatures(), f)
}

// hostDownText says why a host that is not usable cannot be reached: a refusal
// with its reason, or that it is disconnected.
func hostDownText(host hosts.Host) string {
	if host.Refused != "" {
		return host.Name + " was refused: " + host.Refused
	}
	return host.Name + " is disconnected."
}

func buildHostView(host hosts.Host) hostView {
	v := hostView{ID: host.ID, Name: host.Name, Title: host.Name, Href: hostsPath + "/" + host.ID, Connected: host.Connected, Local: host.ID == hostdeploy.LocalHost}
	v.RowHref = v.Href
	d := host.Description
	v.Described = d != nil
	v.LastKnown = d != nil && !host.Connected
	v.LastSeen, v.HasLastSeen = hostStampOf(host.LastSeen)
	v.Paired, v.HasPaired = hostStampOf(host.PairedAt)
	v.RemoteAddr = known(host.RemoteAddr)
	if !host.JoinedAt.IsZero() {
		v.Joined = host.JoinedAt.UTC().Format(time.RFC3339Nano)
	}

	v.Access, v.AccessTone, v.AccessKnown = "Unknown", "", false
	v.EditAccess, v.EditEngine = "read-only", "docker"
	if d != nil {
		v.Access, v.AccessTone, v.AccessKnown = accessView(d.GetAccess())
		if d.GetAccess() == agentapi.Access_ACCESS_DEPLOY {
			v.EditAccess = "deploy"
		}
		v.EditConsole = hasFeature(d, agentapi.Feature_FEATURE_CONSOLE)
		if d.GetEngine().GetKind() == agentapi.EngineKind_ENGINE_KIND_PODMAN {
			v.EditEngine = "podman"
			if d.GetEngine().GetRootless() {
				v.EditEngine = "podman-rootless"
			}
		}
		v.AgentVersion, v.DillVersion = known(d.GetAgentVersion()), known(d.GetDillVersion())
		info := d.GetHost()
		v.OS = known(info.GetOperatingSystem())
		if info != nil && info.CpuCount != nil {
			v.CPUs = known(fmt.Sprintf("%d CPUs", info.GetCpuCount()))
			if info.GetCpuCount() == 1 {
				v.CPUs.Text = "1 CPU"
			}
		}
		if info != nil && info.MemoryTotalBytes != nil {
			v.Memory = known(hostBytes(info.GetMemoryTotalBytes()))
		}
		if e := d.GetEngine(); e != nil {
			v.EngineKnown = true
			v.Engine = engineName(e.GetKind())
			if e.GetVersion() != "" {
				v.Engine += " " + e.GetVersion()
			}
			if e.GetRootless() {
				v.Engine += ", rootless"
			}
		} else {
			v.EngineDown = true
			v.Engine, v.EngineNote = "Unavailable", "The agent could not reach its container engine."
		}
	}

	switch {
	case host.Refused != "":
		v.Tone, v.Label, v.Note, v.Reason = "err", hostRefused, cmp.Or(host.RefusedNote, "On the engine Brine itself uses"), host.Refused
		v.Metrics, v.MetricsNote = "none", "Refused"
	case !host.Connected:
		v.Tone, v.Label = "unknown", hostDisconnected
		if host.LastSeen.IsZero() {
			v.Note = "Not seen since Brine started."
		}
		v.Metrics, v.MetricsNote = "none", "Not connected"
	case d == nil:
		v.Tone, v.Label, v.Note = "unknown", hostConnected, "Waiting for the agent to describe itself."
		v.Metrics, v.MetricsNote = "waiting", "Not reported yet"
	case host.Checking:
		v.Tone, v.Label, v.Note = "unknown", hostConnected, "Checking whether this host's engine is the one Brine itself uses. It is not used until Brine can tell."
	case v.EngineDown:
		v.Tone, v.Label, v.Note = "err", hostEngineDown, "The agent is connected but cannot reach its container engine."
	default:
		v.Tone, v.Label = "ok", hostConnected
	}
	if host.Connected && d != nil && host.Refused == "" {
		if hasFeature(d, agentapi.Feature_FEATURE_HOST_METRICS) {
			v.Metrics = "live"
		} else {
			v.Metrics, v.MetricsNote = "off", "This host's agent does not report metrics"
		}
	}
	return v
}

// ---------------------------------------------------------------- pages

type hostsListData struct {
	pageData
	// Hosts lists Brine's own machine first, then the paired hosts.
	Hosts []hostRow
	// PairingOff says why no host can be paired, or is empty.
	PairingOff   string
	LoopbackOnly bool
	// Paired counts the paired hosts.
	Paired   int
	Headline string
	// Reading is set when a host has not answered yet: the page asks again.
	Reading bool
	// Alerts are the news about hosts.
	Alerts []dashAlert
	// History is whether metrics history is on, for the sparklines.
	History bool
}

// localRow is Brine's own machine in the list: as its agent describes it, and
// without that agent, as one listing of the engine's containers finds it.
func (h *Handler) localRow(ctx context.Context) hostView {
	var v hostView
	if local, ok := h.localHost(ctx); ok {
		v = buildHostView(local)
	} else {
		v = hostView{ID: hostdeploy.LocalHost, Name: h.machineName(ctx), Local: true,
			Tone: "unknown", Label: "Unknown", Note: h.localDeploysOffReason(),
			Metrics: "none", MetricsNote: "Brine's own agent is not running"}
		if h.agent != nil && h.agent.Engine() != nil {
			var err error
			live := liveOf(ctx)
			if live != nil {
				err = live.containersErr
			} else {
				ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
				defer cancel()
				_, err = h.agent.Engine().ListContainers(ctx)
			}
			switch {
			case live != nil && live.reading:
				v.Tone, v.Label = "unknown", hostStillReading
			case err != nil:
				v.Tone, v.Label = "err", "Unavailable"
			default:
				v.Tone, v.Label = "ok", "Reachable"
			}
		}
		v.Href = "/containers"
	}
	if !v.EngineKnown && !v.EngineDown {
		v.EngineKnown, v.Engine = true, "Docker"
		if h.engine == "podman" {
			v.Engine = "Podman"
		}
	}
	if h.agent != nil {
		if d := h.agent.Dill(); d != nil {
			id := d.TargetIdentity()
			v.Socket = id.Socket
			if location := id.Location(); location != "Local" {
				v.Location = location
			}
		}
	}
	v.RowHref, v.Title, v.Here = "/containers", v.Name, h.machineIsHere()
	return v
}

// pairedView is a paired host as the lists show it.
func (h *Handler) pairedView(ctx context.Context, host hosts.Host, names map[string]string) hostView {
	v := buildHostView(host)
	v.Title = names[host.ID]
	if !v.Connected {
		v.Last = h.lastLoad(ctx, host.ID)
	}
	return v
}

func (h *Handler) hostsList(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	// Without sign-in there is no owner to require: the page then shows only
	// Brine's own host, and links to no page that needs one.
	signIn := h.auth == nil || h.auth.Enabled()
	if signIn && !hostsOwner(w, r) {
		return
	}
	scope, ok := h.scoped(w, r)
	if !ok {
		return
	}
	if _, ok := h.localHost(r.Context()); !ok {
		wait, stop := liveContext(r)
		defer stop()
		r = withLive(r, h.readLive(wait, nil, false))
	}
	data := &hostsListData{pageData: pageData{Page: "hosts"}, PairingOff: h.pairingOffReason(), LoopbackOnly: h.loopbackOnly}
	if h.hosts != nil {
		data.Paired = len(h.hosts.dir.List())
	}
	var stacks []*store.Stack
	var err error
	if h.store != nil {
		stacks, err = h.store.List()
	}
	data.Hosts = h.hostRowViews(r, scope, signIn, stacks, err != nil || h.store == nil)
	data.Headline, data.History = hostsHeadline(data.Hosts), h.metricsHistory != nil
	data.Reading = slices.ContainsFunc(data.Hosts, func(row hostRow) bool { return row.Kind == levelReading })
	data.Alerts = h.hostAlerts(r, scope)
	h.render(w, r, "hosts/index.html", data)
}

// hostAlerts is the queue's news about hosts, from what Brine already knows:
// nothing here asks a host anything.
func (h *Handler) hostAlerts(r *http.Request, scope hostScope) []dashAlert {
	if !h.fleetOn(r) {
		return nil
	}
	in := attentionInput{Now: time.Now().UTC(), Hosts: h.hosts.dir.List(), HostContainers: map[string]hostContainers{}, StacksUnavailable: true}
	names := h.hostNames(r.Context())
	for i := range in.Hosts {
		in.Hosts[i].Name = names[in.Hosts[i].ID]
		in.HostContainers[in.Hosts[i].ID] = h.hosts.engines.lastContainers(in.Hosts[i])
	}
	var out []dashAlert
	for _, item := range attentionOn(hostAttention(in), scope, nil) {
		out = append(out, alertOf(item))
	}
	return out
}

// hostRows are the rows of a list of hosts: Brine's own machine first, then the
// paired hosts, as the filter allows. live is whether the reader may be sent
// metrics at all.
func (h *Handler) hostRows(r *http.Request, scope hostScope, live bool) []hostView {
	ctx := r.Context()
	var out []hostView
	if scope.Covers(hostdeploy.LocalHost) {
		local := h.localRow(ctx)
		local.RowHref = pageData{Scope: scope}.At("/containers")
		if !live {
			local.Href, local.Metrics, local.MetricsNote = local.RowHref, "none", "Live charts need sign-in"
		} else if local.Href == "/containers" {
			local.Href = local.RowHref
		}
		out = append(out, local)
	}
	// Paired hosts are an account's to see. Without sign-in the Hosts page has
	// always listed them.
	if h.hosts != nil && (auth.IsAccount(r) || h.auth != nil && !h.auth.Enabled()) {
		names := h.hostNames(ctx)
		for _, host := range h.hosts.dir.List() {
			if scope.Covers(host.ID) {
				out = append(out, h.pairedView(ctx, host, names))
			}
		}
	}
	return out
}

type hostDetailData struct {
	pageData
	Host    hostView
	History historyView
	// PairingOff says why the host cannot be edited, or is empty.
	PairingOff string
	Crumbs     []Crumb
	// Bound names the stacks that deploy to this host, which Revoke would leave
	// without one. BoundUnknown is set when the stacks cannot be read.
	Bound        []string
	BoundUnknown bool
}

func (h *Handler) hostDetail(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if !h.hostPageAllowed(w, r, id) {
		return
	}
	host, ok := h.hostDirectory(r.Context()).Get(id)
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		h.render(w, r, "hosts/missing.html", &missingHostData{pageData: pageData{Page: "hosts"}, Back: hostsPath})
		return
	}
	view := h.pairedView(r.Context(), host, h.hostNames(r.Context()))
	if view.Local {
		view.Title, view.Here = view.Name, h.machineIsHere()
	}
	data := &hostDetailData{pageData: pageData{Page: "hosts"}, Host: view, History: h.historyView(), PairingOff: h.pairingOffReason()}
	data.Crumbs = []Crumb{{Label: hostsLabel, Href: hostsPath}, {Label: view.Title}}
	if h.store != nil {
		stacks, err := h.store.List()
		data.BoundUnknown = err != nil
		for _, st := range stacks {
			if st.Host == id {
				data.Bound = append(data.Bound, st.Name)
			}
		}
	}
	h.render(w, r, "hosts/detail.html", data)
}

// ---------------------------------------------------------------- changes

func writeHostJSON(w http.ResponseWriter, status int, body map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

const maxHostForm = 8 << 10

// hostsJoin creates a join command. The command holds a one-time secret: it is
// in this response only, which is never cached, and it is never logged, audited
// or put in a URL.
func (h *Handler) hostsJoin(w http.ResponseWriter, r *http.Request) {
	if !h.hostsWriteAllowed(w, r) {
		return
	}
	if h.pairingOff != "" {
		writeHostJSON(w, http.StatusBadRequest, map[string]any{"error": h.pairingOff})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxHostForm)
	if err := r.ParseForm(); err != nil {
		writeHostJSON(w, http.StatusBadRequest, map[string]any{"error": "The request could not be read."})
		return
	}
	req := hosts.JoinRequest{Name: strings.TrimSpace(r.PostFormValue("name")), BrineURL: strings.TrimSpace(r.PostFormValue("brine_url"))}
	req.Console = r.PostFormValue("console") == "1"
	// Only the edit dialog replaces a running agent.
	req.Replace = r.PostFormValue("replace") == "1"
	switch r.PostFormValue("access") {
	case "read-only":
		req.Access = agentapi.Access_ACCESS_READ_ONLY
	case "deploy":
		req.Access = agentapi.Access_ACCESS_DEPLOY
	default:
		writeHostJSON(w, http.StatusBadRequest, map[string]any{"error": "Choose read-only or deploy access."})
		return
	}
	switch r.PostFormValue("engine") {
	case "docker":
		req.Engine = agentapi.EngineKind_ENGINE_KIND_DOCKER
	case "podman":
		req.Engine = agentapi.EngineKind_ENGINE_KIND_PODMAN
	case "podman-rootless":
		req.Engine, req.Rootless = agentapi.EngineKind_ENGINE_KIND_PODMAN, true
	default:
		writeHostJSON(w, http.StatusBadRequest, map[string]any{"error": "Choose Docker or Podman."})
		return
	}
	// The name is not secret, and it is what the owner asked for.
	audit.NoteObject(r.Context(), req.Name)
	join, err := h.hosts.pairing.CreateJoin(r.Context(), req)
	if err != nil {
		var invalid hosts.ErrInvalidJoin
		if errors.As(err, &invalid) {
			writeHostJSON(w, http.StatusBadRequest, map[string]any{"error": invalid.Error()})
			return
		}
		log.Printf("hosts: could not create a join command: %v", err)
		writeHostJSON(w, http.StatusInternalServerError, map[string]any{"error": "Couldn't create the command. Try again."})
		return
	}
	writeHostJSON(w, http.StatusOK, map[string]any{
		"command":    join.Command,
		"created_at": join.CreatedAt.UTC().Format(time.RFC3339Nano),
		"expires_at": join.ExpiresAt.UTC().Format(time.RFC3339),
		"name":       req.Name,
	})
}

// hostRevoke removes a host after the owner typed its name.
func (h *Handler) hostRevoke(w http.ResponseWriter, r *http.Request) {
	if !h.hostsWriteAllowed(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxHostForm)
	if err := r.ParseForm(); err != nil {
		writeHostJSON(w, http.StatusBadRequest, map[string]any{"error": "The request could not be read."})
		return
	}
	id := chi.URLParam(r, "id")
	host, ok := h.hosts.dir.Get(id)
	if !ok {
		writeHostJSON(w, http.StatusNotFound, map[string]any{"error": "This host is no longer paired."})
		return
	}
	if r.PostFormValue("confirm") != host.Name {
		writeHostJSON(w, http.StatusBadRequest, map[string]any{"error": "Type the host's name exactly to remove it."})
		return
	}
	if err := h.hosts.pairing.Revoke(r.Context(), id); err != nil {
		if errors.Is(err, hosts.ErrNotFound) {
			writeHostJSON(w, http.StatusNotFound, map[string]any{"error": "This host is no longer paired."})
			return
		}
		log.Printf("hosts: could not remove host %s: %v", id, err)
		writeHostJSON(w, http.StatusInternalServerError, map[string]any{"error": "Couldn't remove the host. Check the list before trying again."})
		return
	}
	h.hosts.engines.forget(id)
	writeHostJSON(w, http.StatusOK, map[string]any{"ok": true, "redirect": hostsPath})
}
