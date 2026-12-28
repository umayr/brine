package web

import (
	"context"
	"log"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/ownerfile"
)

// ownName is the name of Brine's own host once there is one: what its engine
// called the machine when that was first known, or what an owner gave it since.
// Until then it is "local".
type ownName struct {
	// path is the file that keeps it.
	path string

	mu     sync.Mutex
	name   string
	loaded bool
	// unreadable is set when there is a file that cannot be used: it is not
	// written over but by an owner.
	unreadable bool
}

type savedOwnName struct {
	Name string `json:"name"`
}

// load reads the file once. o.mu is held.
func (o *ownName) load() {
	if o.loaded {
		return
	}
	o.loaded = true
	var doc savedOwnName
	found, err := ownerfile.ReadDocument(o.path, &doc)
	switch {
	case !found:
	case err != nil || !hosts.ValidName(doc.Name):
		o.unreadable = true
		log.Printf("hosts: the name of Brine's own host in %s cannot be read", o.path)
	default:
		o.name = doc.Name
	}
}

// saved is the saved name, or "".
func (o *ownName) saved() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.load()
	return o.name
}

// first is the saved name. Without one, the machine's reported name is made to
// fit and saved, so that it never changes by itself afterwards.
func (o *ownName) first(reported string) string {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.load()
	if o.name != "" {
		return o.name
	}
	name := hosts.FitName(reported)
	if name == "" || o.unreadable {
		return hostdeploy.LocalHost
	}
	if err := ownerfile.WriteDocument(o.path, savedOwnName{name}); err != nil {
		log.Printf("hosts: could not save the name of Brine's own host: %v", err)
		return name
	}
	o.name = name
	return name
}

// set saves the name an owner gave.
func (o *ownName) set(name string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := ownerfile.WriteDocument(o.path, savedOwnName{name}); err != nil {
		return err
	}
	o.name, o.loaded, o.unreadable = name, true, false
	return nil
}

// savedName is the name a paired host was given, made to fit in an address.
func savedName(host hosts.Host) string {
	if name := hosts.FitName(host.Name); name != "" {
		return name
	}
	return host.ID
}

// pairedNames is what each paired host is called. A name that Brine's own host,
// an earlier paired host or "local" has gets a number.
func pairedNames(local string, paired []hosts.Host) map[string]string {
	paired = slices.Clone(paired)
	slices.SortStableFunc(paired, func(a, b hosts.Host) int { return a.PairedAt.Compare(b.PairedAt) })
	// A number never takes the name that a host was given.
	given := map[string]bool{}
	for _, host := range paired {
		given[strings.ToLower(savedName(host))] = true
	}
	out, taken := map[string]string{}, map[string]bool{strings.ToLower(local): true, hostdeploy.LocalHost: true}
	for _, host := range paired {
		base := savedName(host)
		name := base
		for n := 2; taken[strings.ToLower(name)] || name != base && given[strings.ToLower(name)]; n++ {
			name = base + "-" + strconv.Itoa(n)
		}
		out[host.ID], taken[strings.ToLower(name)] = name, true
	}
	return out
}

func (h *Handler) pairedHosts() []hosts.Host {
	if h.fleet == nil {
		return nil
	}
	return h.fleet.dir.List()
}

// hostNames is the name of every host for people and addresses, Brine's own
// included. No two are alike.
func (h *Handler) hostNames(ctx context.Context) map[string]string {
	local := h.machineName(ctx)
	names := pairedNames(local, h.pairedHosts())
	names[hostdeploy.LocalHost] = local
	return names
}

// HostNamed is the ID of the host that addresses call name, compared without
// case. "local" is always Brine's own.
func (h *Handler) HostNamed(ctx context.Context, name string) (string, bool) {
	if strings.EqualFold(name, hostdeploy.LocalHost) {
		return hostdeploy.LocalHost, true
	}
	for id, taken := range h.hostNames(ctx) {
		if strings.EqualFold(name, taken) {
			return id, true
		}
	}
	return "", false
}

// nameRefusal is why a host cannot be given name, or "". except is the ID of
// the host that asks for it, or "" for one that is not paired yet.
func (h *Handler) nameRefusal(ctx context.Context, name, except string) string {
	if !hosts.ValidName(name) {
		return hosts.NameRule
	}
	if strings.EqualFold(name, hostdeploy.LocalHost) && except != hostdeploy.LocalHost {
		return "“local” always means Brine's own host. Choose another name."
	}
	if except != hostdeploy.LocalHost && strings.EqualFold(name, h.machineName(ctx)) {
		return "Another host is called " + name + ". Choose another name."
	}
	for _, host := range h.pairedHosts() {
		if host.ID != except && strings.EqualFold(name, savedName(host)) {
			return "Another host is called " + name + ". Choose another name."
		}
	}
	return ""
}

// namesakes is what to say of each host whose name is not its alone.
func (h *Handler) namesakes(ctx context.Context) map[string]string {
	saved := map[string]string{hostdeploy.LocalHost: h.machineName(ctx)}
	for _, host := range h.pairedHosts() {
		saved[host.ID] = savedName(host)
	}
	count := map[string]int{}
	for _, name := range saved {
		count[strings.ToLower(name)]++
	}
	out := map[string]string{}
	for id, name := range saved {
		switch {
		case id != hostdeploy.LocalHost && strings.EqualFold(name, hostdeploy.LocalHost):
			out[id] = "“local” always means Brine's own host. Rename this one."
		case count[strings.ToLower(name)] > 1:
			out[id] = "Two hosts are called " + name + ". Rename one."
		}
	}
	return out
}
