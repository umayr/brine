package web

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
)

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
