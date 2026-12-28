package web

import (
	"errors"
	"log"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hostengine"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/ownerfile"
	"github.com/umayr/brine/internal/store"
)

// Making and removing shared networks. The host checks what it can see of each
// change; which stacks name a network is Brine's to check.

// networkList is one host's networks and volumes, as their page shows them.
type networkList struct {
	may
	Host, HostName string
	// Prefix is the host in its stacks' addresses.
	Prefix string
	// Off says why none can be removed here.
	Off string
	// AttachmentsComplete and NamedKnown say that the containers and the stacks
	// of each row are all of them.
	AttachmentsComplete, NamedKnown bool
	Rows                            []networkRow            // nil when unavailable
	Volumes                         []engine.VolumeResource // nil when unavailable
}

type networkRow struct {
	engine.NetworkResource
	// UsedBy are the stacks with a container on it, and External those that name
	// it as external.
	UsedBy, External []string
	Removable        bool
}

// Search is what the filter box matches.
func (n networkRow) Search() string {
	return strings.ToLower(strings.Join(slices.Concat([]string{n.Name, n.ID, n.Driver}, n.Subnets, n.Containers, n.UsedBy, n.External), " "))
}

func volumeSearch(v engine.VolumeResource) string {
	return strings.ToLower(strings.Join(append([]string{v.Name, v.Driver}, v.Containers...), " "))
}

// networksOff says why the host's networks cannot be changed, or "".
func networksOff(h hosts.Host) string {
	switch {
	case !h.Connected:
		return "This host is not connected."
	case h.Description.GetAccess() != agentapi.Access_ACCESS_DEPLOY:
		return "This host's agent is read-only."
	}
	return ""
}

// localNetworks is this machine's list. Its agent says who owns each network,
// so its reading replaces the engine's own in inv, unless inv is stale: an
// earlier reading, which the agent is then not asked to replace.
func (h *objectPages) localNetworks(r *http.Request, inv *engine.ResourceInventory, stale bool) *networkList {
	local, ok := h.localHost(r.Context())
	if !ok {
		list := h.newNetworkList(r, hostdeploy.LocalHost, h.machineName(r.Context()), *inv)
		list.Off = "Networks can be changed only through Brine's own agent, which is not running."
		return list
	}
	if local.Connected && !stale {
		read := hostengine.New(h.Deploys.Requests.Dir, hostdeploy.LocalHost).ReadResourceInventory(r.Context())
		inv.Networks, inv.AttachmentsComplete = read.Networks, read.AttachmentsComplete && inv.AttachmentsComplete
	}
	return h.networkList(r, local, h.machineName(r.Context()), *inv, stale)
}

func (h *objectPages) newNetworkList(r *http.Request, id, name string, inv engine.ResourceInventory) *networkList {
	list := &networkList{may: mayOf(r), Host: id, Prefix: h.addressName(id), HostName: name, AttachmentsComplete: inv.AttachmentsComplete, Volumes: inv.Volumes}
	if inv.Networks != nil {
		list.Rows = make([]networkRow, len(inv.Networks))
		for i, n := range inv.Networks {
			list.Rows[i] = networkRow{NetworkResource: n, UsedBy: n.Stacks}
		}
	}
	return list
}

// networkList is a host's list with what may be removed from it: nothing where
// inv is stale, an earlier reading.
func (h *objectPages) networkList(r *http.Request, on hosts.Host, name string, inv engine.ResourceInventory, stale bool) *networkList {
	list := h.newNetworkList(r, on.ID, name, inv)
	list.Off = networksOff(on)
	if stale {
		list.Off = "These may be out of date."
	}
	var named map[string][]store.StackID
	engineID := on.Description.GetEngine().GetId()
	if engineID != "" {
		stacks, err := h.stacksOn(on.ID)
		if err == nil {
			named, err = h.Deploys.Requests.ExternalNetworks(engineID, stacks)
		}
		if err != nil {
			log.Printf("networks named by stacks: %v", err)
		}
		list.NamedKnown = err == nil
	}
	for i := range list.Rows {
		row := &list.Rows[i]
		row.External = h.stackNames(named[row.Name])
		row.Removable = list.Off == "" && list.CanOwn() && list.AttachmentsComplete && list.NamedKnown &&
			row.Fixed == "" && len(row.Containers) == 0 && len(row.External) == 0
	}
	return list
}

// stacksOn are the stacks whose target is the host, each with when it was made.
func (h *objectPages) stacksOn(id string) (map[store.StackID]time.Time, error) {
	stacks, err := h.Stacks.List()
	if err != nil {
		return nil, err
	}
	out := map[store.StackID]time.Time{}
	for _, stack := range stacks {
		if target, ok := h.Deploys.Host(stack); ok && target == id {
			out[stack.ID] = stack.CreatedAt
		}
	}
	return out, nil
}

// missingNetwork is what the "Create network" offer needs: the network, and
// the Plan to ask for again.
type missingNetwork struct{ Host, Name, Action, Rollback string }

// missingExternalNetwork is the external network a Plan was refused for, or "".
func missingExternalNetwork(err error) string {
	if refused, ok := errors.AsType[*hostdeploy.Refused](err); ok {
		for _, c := range refused.Refusal.GetChecks() {
			if c.GetId() == host.CheckExternalNetwork {
				return c.GetResource().GetName()
			}
		}
	}
	return ""
}

type networkFormData struct {
	// Hosts to choose from; one chosen already is Host.
	Hosts           []scopeChoice
	Host, HostName  string
	Name, Range     string
	RangeUnreadable bool
	// Replan says that a Plan asked for it and is asked again afterwards.
	Replan bool
}

func (h *objectPages) networkForm(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	chosen := query.Get("host")
	if chosen == localGroupID {
		chosen = ""
	}
	id, ok := h.namedHost(w, r, chosen)
	if !ok {
		return
	}
	data := &networkFormData{Host: id, HostName: h.hostNames(r.Context())[id], Name: query.Get("name"), Replan: query.Get("replan") != ""}
	var err error
	data.Range, err = h.readNetworkRange()
	data.RangeUnreadable = err != nil
	if query.Get("host") == "" && h.fleetOn(r) {
		names := h.hostNames(r.Context())
		data.Hosts = []scopeChoice{{ID: hostdeploy.LocalHost, Name: names[hostdeploy.LocalHost]}}
		for _, paired := range h.fleet.dir.List() {
			data.Hosts = append(data.Hosts, scopeChoice{ID: paired.ID, Name: names[paired.ID]})
		}
	}
	h.render(w, "network-form", data)
}

// networkNotice says why nothing was done, or that it is not known.
func (h *objectPages) networkNotice(w http.ResponseWriter, level, text string) {
	audit.Failed(w)
	h.render(w, "network-notice", map[string]string{"Level": level, "Text": text})
}

// networkAnswer words what became of a change, and reports whether it was made.
func (h *objectPages) networkAnswer(w http.ResponseWriter, r *http.Request, change hostdeploy.NetworkChange, err error, verb string) bool {
	switch {
	case change.Done:
		return true
	case change.Refused != "":
		h.networkNotice(w, "wrong", "Nothing was "+verb+": "+change.Refused+".")
	default:
		if err != nil {
			log.Printf("network %s: %v", verb, err)
		}
		h.networkNotice(w, "unknown", "Whether it was "+verb+" is not known. Look at the host's networks before trying again.")
	}
	return false
}

// networkTarget reads the host of a change and notes it for the audit log.
func (h *objectPages) networkTarget(w http.ResponseWriter, r *http.Request) (string, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return "", false
	}
	id, ok := h.namedHost(w, r, r.PostForm.Get("host"))
	if !ok {
		return "", false
	}
	audit.NoteTarget(r.Context(), id, "", "")
	audit.NoteObject(r.Context(), r.PostForm.Get("name"))
	return id, true
}

func (h *objectPages) networkCreate(w http.ResponseWriter, r *http.Request) {
	id, ok := h.networkTarget(w, r)
	if !ok {
		return
	}
	request := &agentapi.CreateNetworkRequest{
		Name: strings.TrimSpace(r.PostForm.Get("name")), Subnet: strings.TrimSpace(r.PostForm.Get("subnet")),
		Gateway:  strings.TrimSpace(r.PostForm.Get("gateway")),
		Internal: r.PostForm.Get("internal") != "", Ipv6: r.PostForm.Get("ipv6") != "",
	}
	if request.Subnet == "" {
		var err error
		if request.Range, err = h.readNetworkRange(); err != nil {
			h.networkNotice(w, "unknown", "Nothing was created: the range in Settings → General cannot be read. Give a subnet, or save the range again.")
			return
		}
	}
	// A stack's own network has its name, and Dill would take this one for it.
	stacks, err := h.stacksOn(id)
	if err != nil {
		h.networkNotice(w, "unknown", "Nothing was created: the stacks could not be read.")
		return
	}
	named, err := h.Stacks.Find(storedHost(id), request.Name)
	if err != nil && !errors.Is(err, store.ErrStackNotFound) {
		h.networkNotice(w, "unknown", "Nothing was made: the stacks could not be read.")
		return
	}
	if err == nil {
		if _, taken := stacks[named.ID]; taken {
			h.networkNotice(w, "wrong", "Nothing was made: "+request.Name+" is a stack, whose own network has that name.")
			return
		}
	}
	change, err := h.Deploys.Requests.CreateNetwork(r.Context(), id, request)
	if h.networkAnswer(w, r, change, err, "created") {
		w.Header().Set("HX-Trigger", "brine-network-made")
	}
}

func (h *objectPages) networkRemove(w http.ResponseWriter, r *http.Request) {
	id, ok := h.networkTarget(w, r)
	if !ok {
		return
	}
	stacks, err := h.stacksOn(id)
	if err != nil {
		h.networkNotice(w, "unknown", "Nothing was removed: the stacks could not be read, so which name it is not known.")
		return
	}
	change, err := h.Deploys.Requests.RemoveNetwork(r.Context(), id, &agentapi.RemoveNetworkRequest{
		Id: r.PostForm.Get("id"), Name: r.PostForm.Get("name"), Confirm: r.PostForm.Get("confirm"),
	}, stacks)
	if h.networkAnswer(w, r, change, err, "removed") {
		w.Header().Set("HX-Refresh", "true")
	}
}

// readNetworkRange is the range new networks are taken from, or "" when none
// is set.
func (h *objectPages) readNetworkRange() (string, error) {
	if file := h.File.Networks.Range; file != nil {
		return *file, nil
	}
	saved, err := ownerfile.Read[string](h.networkRange)
	if err != nil || len(saved) == 0 {
		return "", err
	}
	return saved[0], nil
}

type networkRangeSetting struct {
	Range      string
	Unreadable bool
}

func (h *objectPages) networkRangeSetting() *networkRangeSetting {
	saved, err := h.readNetworkRange()
	return &networkRangeSetting{Range: saved, Unreadable: err != nil}
}

func (h *objectPages) settingsNetworkRange(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if h.File.Networks.Range != nil {
		h.networkNotice(w, "wrong", setByFile)
		return
	}
	value := strings.TrimSpace(r.PostFormValue("range"))
	entries := []string{}
	if value != "" {
		p, err := netip.ParsePrefix(value)
		if err != nil || !p.Addr().Is4() || p != p.Masked() || p.Bits() < 8 || p.Bits() > 29 {
			h.networkNotice(w, "wrong", "Not saved: a range is an IPv4 network from /8 to /29, such as 10.200.0.0/16.")
			return
		}
		entries = []string{value}
	}
	if err := ownerfile.Write(h.networkRange, entries); err != nil {
		log.Printf("network range setting: %v", err)
		h.networkNotice(w, "unknown", "The range may not be saved. Reload before relying on it.")
		return
	}
	h.render(w, "network-saved", nil)
}

// stackNames are the stacks' names, sorted.
func (h *objectPages) stackNames(ids []store.StackID) []string {
	var names []string
	for _, id := range ids {
		name := "a stack that cannot be read"
		if st, err := h.Stacks.Get(id); err == nil {
			name = st.Name
		}
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}
