package web

import (
	"cmp"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/umayr/brine/internal/findings"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// hostRow is one line of a list of hosts, and what a host's own page says.
type hostRow struct {
	hostView
	// Told is set where a notice on the page already says the words.
	Told bool
	// Stacks is how many stacks deploy to the host.
	Stacks string
}

// hostList is the hosts of the Dashboard, whose names are links, or in Full
// those of the Hosts page, whose lines open.
type hostList struct {
	Rows []hostRow
	Full bool
	// History is whether metrics history is on, for the sparklines.
	History bool
}

// Figures is whether a host has figures, or had: the columns then have heads.
func (l hostList) Figures() bool {
	return slices.ContainsFunc(l.Rows, func(r hostRow) bool { return r.Metrics == "live" || r.Last != nil })
}

func (l hostList) reading() bool {
	return slices.ContainsFunc(l.Rows, func(r hostRow) bool { return r.Level == levelReading })
}

// says sets a host's state: words are empty when it is fine.
func (v *hostView) says(level, words, why string) { v.Level, v.Words, v.Why = level, words, why }

func (v *hostView) setReading() { v.says(levelReading, "reading", "") }

func (v *hostView) setNotRead() {
	v.says(levelUnknown, "containers not read", findings.ReadFailedReason(fleet.ReadFailed))
}

// tellDisk says that a host which is otherwise fine has a full engine disk.
func (v *hostView) tellDisk(disk *findings.Disk) {
	if disk != nil && v.Level == levelOK {
		v.says(levelWrong, disk.Words(), findings.DiskReason)
		v.WhyAt, _ = hostStampOf(disk.At)
	}
}

// State is the words with how long a host has been silent.
func (r hostRow) State() string {
	if seen, err := time.Parse(time.RFC3339, r.LastSeen.ISO); err == nil && r.Words == hostNotConnected {
		return r.Words + ", " + shortAge(time.Since(seen))
	}
	return r.Words
}

// hostRows are the rows of a list of hosts: Brine's own machine first, then the
// paired hosts, as the filter allows. live is whether the reader may be sent
// metrics at all.
func (h *hostPages) hostRows(r *http.Request, scope hostScope, live bool, stacks []*store.Stack, stacksUnread bool) []hostRow {
	ctx := r.Context()
	count := map[string]int{}
	for _, s := range stacks {
		count[cmp.Or(s.Host, hostdeploy.LocalHost)]++
	}
	var out []hostRow
	var shared map[string]string
	if h.fleet != nil && (auth.IsAccount(r) || !h.Auth.Enabled()) {
		shared = h.namesakes(ctx)
	}
	add := func(v hostView) {
		v.Shared = shared[v.ID]
		row := hostRow{hostView: v, Stacks: "unknown"}
		if live {
			row.tellDisk(h.diskOf(ctx, v.ID))
		}
		if !stacksUnread {
			row.Stacks = strconv.Itoa(count[v.ID])
		}
		out = append(out, row)
	}
	if scope.Covers(hostdeploy.LocalHost) {
		local := h.localRow(ctx)
		if !live {
			local.Metrics = "none"
		}
		if !live {
			local.Href = pageData{Scope: scope}.At("/containers")
		}
		add(local)
	}
	// Paired hosts are an account's to see. Without sign-in the Hosts page has
	// always listed them.
	if h.fleet != nil && (auth.IsAccount(r) || !h.Auth.Enabled()) {
		names := h.hostNames(ctx)
		for _, host := range h.fleet.dir.List() {
			if !scope.Covers(host.ID) {
				continue
			}
			v := h.pairedView(ctx, host, names)
			// A host that connects but whose containers were not read is not fine.
			if v.Level == levelOK && h.fleet.engines.Failing(v.ID) {
				v.setNotRead()
			}
			add(v)
		}
	}
	return out
}

// hostsHeadline is the Hosts page's heading: only what is not fine.
func hostsHeadline(rows []hostRow) string {
	needs, silent, unknown, reading := 0, 0, 0, 0
	for _, r := range rows {
		switch {
		case r.Level == levelWrong:
			needs++
		case r.Words == hostNotConnected:
			silent++
		case r.Level == levelUnknown:
			unknown++
		case r.Level == levelReading:
			reading++
		}
	}
	var out []string
	if needs > 0 {
		out = append(out, plural(needs, "needs you", "need you"))
	}
	for _, n := range []struct {
		count int
		words string
	}{{silent, " " + hostNotConnected}, {unknown, " unknown"}, {reading, " being read"}} {
		if n.count > 0 {
			out = append(out, strconv.Itoa(n.count)+n.words)
		}
	}
	switch {
	case len(rows) == 0:
		return "No hosts"
	case len(out) == 0:
		return "All fine"
	}
	return strings.Join(out, ", ")
}
