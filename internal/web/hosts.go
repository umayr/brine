package web

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/switches"
)

// hostPages are the hosts, and what is recorded of them over time.
type hostPages struct {
	*Handler
	// lastSamples are each host's newest live metrics.
	lastSamples sampleCache
}

func (h *hostPages) routes(r router) {
	// The stream must not be cut by a request timeout.
	r.Get("/web/hosts/stream", h.hostsStream)
	r.short.Get(hostsPath, h.hostsList)
	r.short.Get(hostsPath+"/{id}", h.hostDetail)
	r.short.Post(hostsPath+"/join", h.hostsJoin)
	r.short.Post(hostsPath+"/{id}/name", h.hostRename)
	r.short.Post(hostsPath+"/{id}/revoke", h.hostRevoke)
	r.short.Post(hostsPath+"/{id}/upgrade", h.hostUpgrade)
	r.short.Get("/web/hosts/{host}/summary", h.hostSummaryPage)
	r.short.Get("/web/hosts/{host}/history", h.hostMetricsHistory)
	r.short.Get("/web/hosts/{host}/usage", h.hostUsagePart)
	r.short.Get("/settings/metrics-history", h.settingsMetricsHistory)
	r.short.Post("/settings/metrics-history/keep", h.settingsMetricsHistoryKeep)
	r.short.Get("/settings/metrics-history/clear", h.settingsMetricsHistoryClear)
	r.short.Post("/settings/metrics-history/clear", h.settingsMetricsHistoryClearRun)
}

// The navigation label and base path of the hosts pages are defined here and
// nowhere else. Templates, the palette and the keyboard layer read them from
// the page, so renaming the section is one edit.
const (
	hostsPath = "/hosts"
)

// hostsAccess is what the pages need from the agent connection.
type hostsAccess struct {
	dir     hosts.Directory
	pairing hosts.Pairing
	now     func() time.Time
	engines *fleet.Fleet
}

// hostsAccessTo lets the pages list the paired hosts of dir, and add or remove
// them. They are read through h.engines.
func (h *hostPages) hostsAccessTo(dir hosts.Directory, pairing hosts.Pairing) *hostsAccess {
	return &hostsAccess{dir: dir, pairing: pairing, now: time.Now, engines: h.engines}
}

// pairingOffReason is why no host can be paired, or "" when one can.
func (h *hostPages) pairingOffReason() string {
	if h.fleet == nil {
		return "Adding a host needs sign-in: restart Brine without --no-auth."
	}
	return h.PairingOff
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
func (h *hostPages) hostsWriteAllowed(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Cache-Control", "no-store")
	if h.fleet == nil {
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

// hostNotConnected is the words of a host whose agent has no connection.
const hostNotConnected = "not connected"

// timeStamp is t for ui/time, where templates call it stamp.
func timeStamp(t time.Time) hostStamp {
	out, _ := hostStampOf(t)
	return out
}

// hostView is a host as the pages show it. An empty value was not reported.
type hostView struct {
	ID, Name, Href string
	// Title is Name as lists and headings show it, told apart from another
	// host of the same name. Here marks the machine Brine runs on.
	Title string
	Here  bool
	// Shared says that the name is not this host's alone, or is empty.
	Shared string
	// InSettings is set where the host's Settings show its access and agent,
	// which the rest of its page then leaves out.
	InSettings bool
	// Last is what a silent host last reported, or nil.
	Last *hostLast
	// Socket and Location are of Brine's own machine; Location is empty when
	// its engine is a local one.
	Socket, Location string

	// Level is the mark, Words what is wrong in a few words, and Why the
	// reason, known at WhyAt where that matters.
	Level, Words, Why string
	WhyAt             hostStamp
	// Refused is why Brine does not use the host, and Upgrade the command that
	// gives one refused for its version the right agent.
	Refused, Upgrade string
	Connected        bool
	// Upgrading is the version its agent is being replaced with. CanUpgrade,
	// UpgradeFailed, UpgradeRetries and UpgradeNote are of one refused for its
	// version: see hosts.Host.
	Upgrading, UpgradeFailed, UpgradeNote string
	CanUpgrade, UpgradeRetries            bool
	// Wrong and Todo are the two lines about an agent of another version: what
	// is wrong and what to do.
	Wrong, Todo string
	// EditSelfUpgrade prefills the dialog for a read-only host.
	EditSelfUpgrade bool
	// LastKnown marks details read from an earlier connection.
	LastKnown bool
	// Local is Brine's own machine: it is not paired, so it has no address,
	// pairing time, Edit or Remove.
	Local bool

	// Access is "deploy" or "read-only".
	Access string
	Engine string
	// EngineKnown is whether the agent named its engine, and EngineDown
	// whether it said it has none.
	EngineKnown, EngineDown bool

	// Metrics says what the figures can show: live, waiting or none.
	Metrics string

	LastSeen hostStamp
	Paired   hostStamp
	// Joined is when the host last used a join command, for the dialog that
	// waits for one to be run.
	Joined     string
	RemoteAddr string

	// EditEngine prefills the dialog that changes the host, with the usual
	// choice when the host has not said.
	EditEngine string
	// EditConsole is whether the host's agent offers consoles now.
	EditConsole bool

	// Agent is the versions of its agent, and System the machine it is on.
	Agent, System string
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
	if host.Upgrading != "" {
		return host.Name + " is being upgraded."
	}
	if host.Refused != "" {
		return host.Name + " was refused: " + host.Refused
	}
	return host.Name + " is disconnected."
}

func buildHostView(host hosts.Host) hostView {
	v := hostView{ID: host.ID, Name: host.Name, Title: host.Name, Href: hostsPath + "/" + host.ID, Connected: host.Connected, Local: host.ID == hostdeploy.LocalHost}
	d := host.Description
	v.LastKnown = d != nil && !host.Connected
	v.LastSeen, _ = hostStampOf(host.LastSeen)
	v.Paired, _ = hostStampOf(host.PairedAt)
	v.RemoteAddr = host.RemoteAddr
	if !host.JoinedAt.IsZero() {
		v.Joined = host.JoinedAt.UTC().Format(time.RFC3339Nano)
	}

	v.EditEngine = "docker"
	noEngine := ""
	if d != nil {
		switch d.GetAccess() {
		case agentapi.Access_ACCESS_DEPLOY:
			v.Access = "deploy"
		case agentapi.Access_ACCESS_READ_ONLY:
			v.Access = "read-only"
		}
		v.EditConsole = hasFeature(d, agentapi.Feature_FEATURE_CONSOLE)
		v.EditSelfUpgrade = d.GetAccess() == agentapi.Access_ACCESS_READ_ONLY && d.SelfUpgrade != nil &&
			d.SelfUpgrade.Refusal != agentapi.UpgradeCode_UPGRADE_CODE_OFF
		if d.GetEngine().GetKind() == agentapi.EngineKind_ENGINE_KIND_PODMAN {
			v.EditEngine = "podman"
			if d.GetEngine().GetRootless() {
				v.EditEngine = "podman-rootless"
			}
		}
		if agent := d.GetAgentVersion(); agent != "" {
			v.Agent = agent
		}
		if dill := d.GetDillVersion(); dill != "" {
			v.Agent = strings.TrimPrefix(v.Agent+", dill "+dill, ", ")
		}
		info := d.GetHost()
		var system []string
		if name := info.GetOperatingSystem(); name != "" {
			system = append(system, name)
		}
		if info != nil && info.CpuCount != nil {
			system = append(system, plural(int(info.GetCpuCount()), "CPU", "CPUs"))
		}
		if info != nil && info.MemoryTotalBytes != nil {
			system = append(system, hostBytes(info.GetMemoryTotalBytes()))
		}
		v.System = strings.Join(system, ", ")
		switch e := d.GetEngine(); {
		case e.GetRefused() != "":
			noEngine = e.GetRefused() + "."
		case e != nil:
			v.EngineKnown = true
			v.Engine = engineName(e.GetKind())
			if e.GetVersion() != "" {
				v.Engine += " " + e.GetVersion()
			}
			if e.GetRootless() {
				v.Engine += ", rootless"
			}
		default:
			noEngine = "The agent is connected but cannot reach its container engine."
		}
		v.EngineDown = noEngine != ""
	}

	v.Metrics = "none"
	switch {
	case host.Upgrading != "":
		v.Upgrading = host.Upgrading
		v.says(levelUnknown, "upgrading", "Its apps keep running, and Brine reads nothing here until the new agent is back.")
		v.Wrong, v.Todo = "Its agent is being replaced with "+host.Upgrading+".", "Nothing to do but wait."
		return v
	case host.Refused != "":
		words := "refused"
		if host.UpgradeFailed != "" {
			words = "upgrade failed"
		}
		v.says(levelWrong, words, host.Refused+" Brine does not read or deploy to this host.")
		v.Refused, v.Upgrade = host.Refused, host.Upgrade
		v.UpgradeFailed, v.UpgradeNote, v.CanUpgrade = host.UpgradeFailed, host.UpgradeNote, host.CanUpgrade
		v.UpgradeRetries = !host.UpgradeRetry.IsZero()
		if host.Upgrade != "" || host.CanUpgrade || host.UpgradeNote != "" {
			v.Wrong = cmp.Or(host.UpgradeFailed, host.RefusedNote+": both have to match.")
			switch {
			case host.UpgradeNote != "":
				v.Todo = host.UpgradeNote
			case v.UpgradeRetries:
				v.Todo = "Brine tries again by itself."
			case !host.CanUpgrade:
				v.Todo = "Run its upgrade command on the host."
			}
		}
		return v
	case !host.Connected:
		why := "Brine has no connection to this host's agent, so its containers and images are not known."
		if host.LastSeen.IsZero() {
			why += " It was not seen since Brine started."
		}
		if v.LastKnown {
			why += " Its details are what it last reported."
		}
		v.says(levelUnknown, hostNotConnected, why)
		return v
	case d == nil:
		v.says(levelUnknown, "not used yet", "The agent is connected but has not described itself.")
		v.Metrics = "waiting"
		return v
	case host.Checking:
		v.says(levelUnknown, "not used yet", "Brine is checking whether this host's engine is the one it uses itself. It is not used until Brine can tell.")
	case v.EngineDown:
		v.says(levelWrong, "engine unavailable", noEngine)
	default:
		v.says(levelOK, "", "")
	}
	v.Metrics = "live"
	return v
}

// ---------------------------------------------------------------- pages

type hostsListData struct {
	pageData
	// Hosts lists Brine's own machine first, then the paired hosts.
	Hosts hostList
	// PairingOff says why no host can be added, or is empty.
	PairingOff string
	// LoopbackOnly is whether Brine listens only on this computer.
	LoopbackOnly bool
	Headline     string
	// Reading is set when a host has not answered yet: the page asks again.
	Reading bool
}

// localRow is Brine's own machine in the list: as its agent describes it, and
// without that agent, as one listing of the engine's containers finds it.
func (h *hostPages) localRow(ctx context.Context) hostView {
	var v hostView
	if local, ok := h.localHost(ctx); ok {
		v = buildHostView(local)
	} else {
		v = hostView{ID: hostdeploy.LocalHost, Name: h.machineName(ctx), Href: hostsPath + "/" + hostdeploy.LocalHost, Local: true, Metrics: "none"}
		var err error
		live := liveOf(ctx)
		if live != nil {
			err = live.containersErr
		} else {
			ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			_, err = h.engines.ReadContainers(ctx, hostdeploy.LocalHost)
		}
		switch {
		case live != nil && live.reading:
			v.setReading()
		case err != nil:
			v.says(levelWrong, "engine unavailable", h.Deploys.LocalOff())
		default:
			v.says(levelOK, "", h.Deploys.LocalOff())
		}
	}
	if !v.EngineKnown && !v.EngineDown {
		v.EngineKnown, v.Engine = true, "Docker"
		if h.Engine == "podman" {
			v.Engine = "Podman"
		}
	}
	if d := h.Agent.Dill(); d != nil {
		id := d.TargetIdentity()
		v.Socket = id.Socket
		if location := id.Location(); location != "Local" {
			v.Location = location
		}
	}
	v.Title, v.Here = v.Name, h.marksHere()
	return v
}

// pairedView is a paired host as the lists show it.
func (h *hostPages) pairedView(ctx context.Context, host hosts.Host, names map[string]string) hostView {
	v := buildHostView(host)
	v.Title = names[host.ID]
	if !v.Connected {
		v.Last = h.lastLoad(ctx, host.ID)
	}
	return v
}

func (h *hostPages) hostsList(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	// Without sign-in there is no owner to require: the page then shows only
	// Brine's own host, and links to no page that needs one.
	signIn := h.Auth.Enabled()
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
		r = withLive(r, h.stacks.readLive(wait, nil))
	}
	stacks, err := h.Stacks.List()
	data := &hostsListData{pageData: h.head(r, "hosts"), PairingOff: h.pairingOffReason(), LoopbackOnly: h.LoopbackOnly,
		Hosts: hostList{Rows: h.hostRows(r, scope, signIn, stacks, err != nil), Full: true, History: h.history() != nil}}
	data.Headline, data.Reading = hostsHeadline(data.Hosts.Rows), data.Hosts.reading()
	h.render(w, "hosts/index.html", data)
}

type hostDetailData struct {
	pageData
	Host    hostView
	History historyView
	// ConsoleSwitch is the console in the containers of Brine's own host.
	ConsoleSwitch featureSwitch
	// Limits is limitsHeld, "" where none apply to the host.
	Limits string
	// Summary is the links to its inventories, counted once the page is open.
	Summary hostSummary
	// PairingOff says why the host cannot be edited, or is empty.
	PairingOff string
	hostAnswer
	Crumbs []Crumb
	// Bound names the stacks that deploy to this host, which Remove would leave
	// without one. BoundUnknown is set when the stacks cannot be read.
	Bound        []string
	BoundUnknown bool
}

// hostAnswer is what became of a change that was asked of a host's page.
type hostAnswer struct {
	status              int // 0 is OK
	NameError, NameDone string
}

func (h *hostPages) hostDetail(w http.ResponseWriter, r *http.Request) {
	var answer hostAnswer
	if r.URL.Query().Get("saved") == "name" {
		answer.NameDone = "Renamed."
	}
	h.showHost(w, r, chi.URLParam(r, "id"), answer)
}

// showOwnHost is the page of Brine's own host, for a change that was not asked
// under its address.
func (h *hostPages) showOwnHost(w http.ResponseWriter, r *http.Request) {
	h.showHost(w, r, hostdeploy.LocalHost, hostAnswer{})
}

// showHost is the page of the host id. Brine's own host has one with or without
// its agent.
func (h *hostPages) showHost(w http.ResponseWriter, r *http.Request, id string, answer hostAnswer) {
	local := id == hostdeploy.LocalHost
	if local {
		w.Header().Set("Cache-Control", "no-store")
		if !hostsOwner(w, r) {
			return
		}
	} else if !h.hostsReadAllowed(w, r) {
		return
	}
	history := h.historyView()
	var view hostView
	if local && !h.Deploys.LocalOn() {
		// Nothing measures it without its agent.
		view, history = h.localRow(r.Context()), historyView{}
	} else {
		host, ok := h.hostDirectory(r.Context()).Get(id)
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			h.render(w, "refused.html", h.missingHost(r, "hosts", hostsPath))
			return
		}
		view = h.pairedView(r.Context(), host, h.hostNames(r.Context()))
		if local {
			view.Title, view.Here = view.Name, h.marksHere()
		}
	}
	view.Shared = h.namesakes(r.Context())[id]
	view.tellDisk(h.diskOf(r.Context(), id))
	data := &hostDetailData{pageData: h.head(r, "hosts"), Host: view, Summary: hostSummary{ID: id}, History: history, PairingOff: h.pairingOffReason(), hostAnswer: answer}
	if local {
		data.ConsoleSwitch = h.switchOf(r, switches.Console, h.console.local != nil && h.console.local.local)
	} else {
		data.Host.InSettings = data.CSRF != "" && data.CanOwn()
	}
	data.Crumbs = []Crumb{{Label: "Hosts", Href: hostsPath}, {Label: view.Title}}
	// Limits matter only where Brine deploys.
	if local && h.Deploys.LocalOn() || !local && view.Access != "read-only" {
		data.Limits = limitsHeld(h.Deploys.Requests.Limits, id)
	}
	if view.Local {
		if read, err := h.engines.ReadContainers(r.Context(), hostdeploy.LocalHost); err == nil {
			engine.AttachRestartCounts(r.Context(), h.Agent.Engine(), read.Containers)
			data.Summary.Unlimited = unlimitedSummary(read.Containers)
		}
	}
	stacks, err := h.Stacks.List()
	data.BoundUnknown = err != nil
	for _, st := range stacks {
		if st.Host == id {
			data.Bound = append(data.Bound, st.Name)
		}
	}
	if answer.status != 0 {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(answer.status)
	}
	h.render(w, "hosts/detail.html", data)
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
func (h *hostPages) hostsJoin(w http.ResponseWriter, r *http.Request) {
	if !h.hostsWriteAllowed(w, r) {
		return
	}
	if h.PairingOff != "" {
		writeHostJSON(w, http.StatusBadRequest, map[string]any{"error": h.PairingOff})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxHostForm)
	if err := r.ParseForm(); err != nil {
		writeHostJSON(w, http.StatusBadRequest, map[string]any{"error": "The request could not be read."})
		return
	}
	req := hosts.JoinRequest{Name: strings.TrimSpace(r.PostFormValue("name")), BrineURL: strings.TrimSpace(r.PostFormValue("brine_url"))}
	req.Console = r.PostFormValue("console") == "1"
	req.SelfUpgrade = r.PostFormValue("self_upgrade") == "1"
	// Only the dialog that changes a paired host names one: its command replaces
	// the running agent, and the host keeps its name.
	if id := r.PostFormValue("host"); id != "" {
		host, ok := h.fleet.dir.Get(id)
		if !ok {
			writeHostJSON(w, http.StatusNotFound, map[string]any{"error": "This host was removed."})
			return
		}
		req.Name, req.Replace = savedName(host), true
		audit.NoteTarget(r.Context(), id, "", "")
	}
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
	// The command that changes a host carries that host's own name.
	if !req.Replace {
		if why := h.nameRefusal(r.Context(), req.Name, ""); why != "" {
			writeHostJSON(w, http.StatusBadRequest, map[string]any{"error": why})
			return
		}
	}
	join, err := h.fleet.pairing.CreateJoin(r.Context(), req)
	if err != nil {
		if invalid, ok := errors.AsType[hosts.InvalidJoinError](err); ok {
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

// hostRename gives a host another name. Nothing is sent to the host.
func (h *hostPages) hostRename(w http.ResponseWriter, r *http.Request) {
	if !ownerHere(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxHostForm)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return
	}
	id := chi.URLParam(r, "id")
	name := strings.TrimSpace(r.PostForm.Get("name"))
	// One at a time, so that two hosts cannot take one name at once.
	h.naming.Lock()
	defer h.naming.Unlock()
	if id != hostdeploy.LocalHost {
		if h.fleet == nil {
			http.NotFound(w, r)
			return
		}
		if _, ok := h.fleet.dir.Get(id); !ok {
			http.Error(w, "Host not found", http.StatusNotFound)
			return
		}
	}
	audit.NoteTarget(r.Context(), id, "", "")
	audit.NoteObject(r.Context(), name)
	if why := h.nameRefusal(r.Context(), name, id); why != "" {
		h.showHost(w, r, id, hostAnswer{status: http.StatusConflict, NameError: why + " Nothing was changed."})
		return
	}
	var err error
	if id == hostdeploy.LocalHost {
		err = h.ownName.set(name)
	} else {
		err = h.fleet.pairing.Rename(r.Context(), id, name)
	}
	if err != nil {
		log.Printf("hosts: could not rename host %s: %v", id, err)
		h.showHost(w, r, id, hostAnswer{status: http.StatusInternalServerError, NameError: "The name may not be saved. Reload before relying on it."})
		return
	}
	http.Redirect(w, r, hostsPath+"/"+id+"?saved=name", http.StatusSeeOther)
}

// hostUpgrade asks the agent of a host refused for its version to upgrade
// itself. It goes on after the answer; the page shows how it stands.
func (h *hostPages) hostUpgrade(w http.ResponseWriter, r *http.Request) {
	if !h.hostsWriteAllowed(w, r) {
		return
	}
	id := chi.URLParam(r, "id")
	host, ok := h.fleet.dir.Get(id)
	if !ok {
		writeHostJSON(w, http.StatusNotFound, map[string]any{"error": "This host was removed."})
		return
	}
	audit.NoteObject(r.Context(), host.Name)
	switch err := h.fleet.pairing.UpgradeAgent(id); {
	case errors.Is(err, hosts.ErrNotFound):
		writeHostJSON(w, http.StatusNotFound, map[string]any{"error": "This host was removed."})
	case errors.Is(err, hosts.ErrNoUpgrade):
		writeHostJSON(w, http.StatusConflict, map[string]any{"error": "Its agent cannot upgrade itself now. Refresh to see why."})
	case err != nil:
		log.Printf("hosts: could not upgrade host %s: %v", id, err)
		writeHostJSON(w, http.StatusInternalServerError, map[string]any{"error": "Couldn't start the upgrade."})
	default:
		writeHostJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

// hostRevoke removes a host after the owner typed its name.
func (h *hostPages) hostRevoke(w http.ResponseWriter, r *http.Request) {
	if !h.hostsWriteAllowed(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxHostForm)
	if err := r.ParseForm(); err != nil {
		writeHostJSON(w, http.StatusBadRequest, map[string]any{"error": "The request could not be read."})
		return
	}
	id := chi.URLParam(r, "id")
	host, ok := h.fleet.dir.Get(id)
	if !ok {
		writeHostJSON(w, http.StatusNotFound, map[string]any{"error": "This host was already removed."})
		return
	}
	if r.PostFormValue("confirm") != host.Name {
		writeHostJSON(w, http.StatusBadRequest, map[string]any{"error": "Type the host's name exactly to remove it."})
		return
	}
	if err := h.fleet.pairing.Revoke(r.Context(), id); err != nil {
		if errors.Is(err, hosts.ErrNotFound) {
			writeHostJSON(w, http.StatusNotFound, map[string]any{"error": "This host was already removed."})
			return
		}
		log.Printf("hosts: could not remove host %s: %v", id, err)
		writeHostJSON(w, http.StatusInternalServerError, map[string]any{"error": "Couldn't remove the host. Check the list before trying again."})
		return
	}
	h.fleet.engines.Forget(id)
	writeHostJSON(w, http.StatusOK, map[string]any{"ok": true, "redirect": hostsPath})
}
