package web

import (
	"cmp"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/store"
)

// The Containers page lists one host's containers by stack: Brine's stacks on
// that host first, then what other tools run there.

const (
	composeProjectLabel = "com.docker.compose.project"
	noGroupName         = "No group"
)

// brineStacks are the stacks Brine knows, on every host. Without them, every
// container is listed as another tool's, which claims nothing for Brine.
func (h *containerPages) brineStacks() []*store.Stack {
	stacks, err := h.Stacks.List()
	if err != nil {
		slog.Warn("containers: stacks not read", "error", err)
	}
	return stacks
}

// marked is what one host's engine said, with what Brine knows in it.
func (h *containerPages) marked(host string, stacks []*store.Stack, list []engine.ContainerInfo) []engine.ContainerInfo {
	return h.namedImages(h.Deploys.MarkedOn(host, stacks, list))
}

type ctrTree struct {
	// Host is "local" or a paired host's ID, and HostName what the pages call it.
	Host, HostName string
	Mine, Others   []ctrGroup
	// Several is whether more than one app can be brought in, so that they can be
	// ticked.
	Several bool
}

type ctrGroup struct {
	// Key names the group across reads, so a page keeps it open or closed.
	Key, ID, Name string
	// Href is the stack's page; only Brine's own stacks have one.
	Href string
	// Bring is where to bring another tool's Compose project into Brine from.
	Bring string
	// Tick offers to bring it in with others, on the host HostID.
	Tick        bool
	HostID      string
	Level, Mark string // Mark is the mark's sentence
	Words       []ctrWord
	Pips        pipsView
	Open        bool
	Members     []ctrMember
}

type ctrWord struct{ Level, Text string }

type ctrMember struct {
	engine.ContainerInfo
	RowID, Href string
	// Level is the mark's kind, and Filter the state the chips filter by.
	Level, Label, Filter string
	Stale, Other         bool
	// Search is what the filter box matches.
	Search string
}

// ctrClassWords is how a group counts its members that are not fine.
var ctrClassWords = map[string]string{
	"unhealthy": "unhealthy", "restarting": "restarting", "failed": "crashed", "killed": "killed", "aside": "set aside",
	"waiting": "waiting for storage", "stopped": "stopped", "completed": "stopped", "paused": "paused", "unknown": "not known",
}

// containerTree groups a host's containers. stale marks them as the last ones a
// host reported, which never look current. stacks are Brine's, on every host.
func containerTree(host, hostName string, list []engine.ContainerInfo, stacks []*store.Stack, stale bool) ctrTree {
	mine := map[string]bool{}
	for _, s := range stacks {
		if cmp.Or(s.Host, localGroupID) == host {
			mine[s.Name] = true
		}
	}
	type key struct {
		other bool
		name  string
	}
	grouped := map[key][]engine.ContainerInfo{}
	for _, c := range list {
		k := key{name: c.Stack}
		if c.Stack == "" || !mine[c.Stack] {
			k = key{other: true, name: cmp.Or(c.Stack, c.Labels[composeProjectLabel], noGroupName)}
		}
		grouped[k] = append(grouped[k], c)
	}
	tree := ctrTree{Host: host, HostName: hostName}
	for k, members := range grouped {
		g := ctrGroupOf(host, k.name, k.other, members, stale)
		if k.other {
			g.Bring = bringLink(host, k.name, members, stale)
			tree.Others = append(tree.Others, g)
		} else {
			g.Href = "/stacks/" + k.name
			tree.Mine = append(tree.Mine, g)
		}
	}
	for i, groups := range [][]ctrGroup{tree.Mine, tree.Others} {
		slices.SortFunc(groups, func(a, b ctrGroup) int {
			// Containers that belong to nothing come last.
			return cmp.Or(levelRank[a.Level]-levelRank[b.Level], compareBool(a.Name == noGroupName, b.Name == noGroupName), strings.Compare(a.Name, b.Name))
		})
		for j := range groups {
			groups[j].ID = fmt.Sprintf("ctr-%s-%d-%d", host, i, j)
		}
	}
	return tree
}

func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

func ctrGroupOf(host, name string, other bool, list []engine.ContainerInfo, stale bool) ctrGroup {
	kind := "stack"
	if other {
		kind = "other"
	}
	g := ctrGroup{Key: host + "/" + kind + "/" + name, Name: name, Level: levelOK}
	list = slices.Clone(list)
	slices.SortStableFunc(list, func(a, b engine.ContainerInfo) int {
		return cmp.Or(levelRank[classifyContainer(a).Mark()]-levelRank[classifyContainer(b).Mark()], deploys.CompareNames(a.Name, b.Name))
	})
	// A finished job says nothing of its stack, as in the lists of stacks.
	counted := map[string]bool{}
	for _, c := range deploys.ServiceContainers(name, list) {
		counted[c.ID] = true
	}
	var dots []pip
	var words []ctrWord
	count := map[ctrWord]int{}
	for _, c := range list {
		cl := classifyContainer(c)
		m := ctrMember{ContainerInfo: c, RowID: "container-" + c.ID, Href: "/containers/" + c.ID,
			Level: cl.Mark(), Label: cl.Label, Filter: cl.Group, Stale: stale, Other: other}
		if host != localGroupID {
			m.RowID, m.Href = "hc-"+host+"-"+c.ID, "/hosts/"+host+"/containers/"+c.ID
		}
		if stale {
			m.Level, m.Label = levelUnknown, "Last reported: "+cl.Label
		}
		m.Search = strings.ToLower(strings.Join(append([]string{c.Name, c.Image, name, c.Status, cl.Label, c.ID}, c.Ports...), " "))
		g.Members = append(g.Members, m)

		dots = append(dots, pip{State: pipState(c, stale), Name: c.Name})
		if !stale && counted[c.ID] && cl.Class != "running" {
			w := ctrWord{Level: m.Level, Text: ctrClassWords[cl.Class]}
			if count[w] == 0 {
				words = append(words, w)
			}
			count[w]++
			if levelRank[m.Level] < levelRank[g.Level] {
				g.Level = m.Level
			}
		}
	}
	g.Pips = pips(dots)
	slices.SortStableFunc(words, func(a, b ctrWord) int { return levelRank[a.Level] - levelRank[b.Level] })
	for _, w := range words {
		g.Words = append(g.Words, ctrWord{w.Level, fmt.Sprintf("%d %s", count[w], w.Text)})
	}
	var said []string
	for _, w := range g.Words {
		said = append(said, w.Text)
	}
	g.Mark = "Running"
	if len(said) > 0 {
		g.Mark = strings.Join(said, ", ")
	}
	if stale {
		g.Level, g.Mark = levelUnknown, "Last reported; its host does not answer"
		g.Words = []ctrWord{{levelUnknown, "last reported"}}
	}
	// A group with a problem is open.
	g.Open = !stale && (g.Level == levelWrong || g.Level == levelUnknown)
	return g
}

// pipState is containerSays' reading, or stale.
func pipState(c engine.ContainerInfo, stale bool) string {
	if stale {
		return "stale"
	}
	state, _, _ := containerSays(c)
	return state
}
