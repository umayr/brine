package web

import (
	"cmp"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/umayr/brine/internal/findings"

	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/store"
)

// The Containers page lists one host's containers by stack: Brine's stacks on
// that host first, then what other tools run there.

const composeProjectLabel = "com.docker.compose.project"

// broughtIn says whether the stacks of a host were made from all that these
// containers of a Compose project are.
func broughtIn(host, project string, members []engine.ContainerInfo, stacks []*store.Stack) bool {
	taken := map[string]bool{}
	for _, s := range stacks {
		from := s.BroughtFrom
		if from == nil || from.Project != project || cmp.Or(s.Host, localGroupID) != host {
			continue
		}
		if len(from.Services) == 0 {
			return true
		}
		for _, service := range from.Services {
			taken[service] = true
		}
	}
	return !slices.ContainsFunc(members, func(c engine.ContainerInfo) bool { return !taken[c.Labels["com.docker.compose.service"]] })
}

// ofStackRun are the labels of the containers Dill runs beside a stack's
// services, for a job, a probe or a move, each naming the stack. They have no
// dill.stack label, so that no service command sees them.
var ofStackRun = []string{"dill.job-stack", "dill.probe", "dill.move-helper"}

// ranFor is the stack such a container was run for, or "" for any other.
func ranFor(c engine.ContainerInfo) string {
	for _, label := range ofStackRun {
		if stack := c.Labels[label]; stack != "" {
			return stack
		}
	}
	return ""
}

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
	return h.namedImages(host, h.Deploys.MarkedOn(host, stacks, list))
}

type ctrTree struct {
	// Host is "local" or a paired host's ID, and HostName what the pages call it.
	Host, HostName string
	Mine, Others   []ctrGroup
}

type ctrGroup struct {
	// ID is the same at every read, so that the page keeps it open or closed.
	ID, Name string
	// Href is the stack's page; only Brine's own stacks have one.
	Href string
	// Bring is where to bring another tool's Compose project into Brine from.
	Bring       string
	Level, Mark string // Mark is the mark's sentence
	Words       []ctrWord
	Open        bool
	Members     []ctrMember
	// Alone is a container of no stack and no project: its own row, not a group,
	// named and ordered by itself among the other tools'.
	Alone bool
}

type ctrWord struct{ Level, Text string }

type ctrMember struct {
	engine.ContainerInfo
	RowID, Href string
	// Level is the mark's kind, Words what is said of one that does not simply
	// run, and Filter the state the chips filter by.
	Level, Label, Words, Filter string
	// Version is the image's tag, and Said the engine's own status.
	Version, Said string
	Address       stackAddress
	Stale, Other  bool
	// Search is what the filter box matches.
	Search string
}

// containerTree groups a host's containers. stale marks them as the last ones a
// host reported, which never look current. stacks are Brine's, on every host.
func containerTree(host, hostName, address string, list []engine.ContainerInfo, stacks []*store.Stack, stale bool) ctrTree {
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
		stack := cmp.Or(c.Stack, ranFor(c))
		k := key{name: stack}
		if stack == "" || !mine[stack] {
			k = key{other: true, name: cmp.Or(stack, c.Labels[composeProjectLabel])}
		}
		grouped[k] = append(grouped[k], c)
	}
	tree := ctrTree{Host: host, HostName: hostName}
	for k, members := range grouped {
		if k == (key{other: true}) {
			for _, c := range members {
				g := ctrGroupOf(host, "", true, []engine.ContainerInfo{c}, stale)
				g.Name, g.Alone = c.Name, true
				tree.Others = append(tree.Others, g)
			}
			continue
		}
		g := ctrGroupOf(host, k.name, k.other, members, stale)
		if k.other {
			if !broughtIn(host, k.name, members, stacks) {
				g.Bring = bringLink(host, k.name, members, stale)
			}
			tree.Others = append(tree.Others, g)
		} else {
			g.Href = stackHref(address + "/" + k.name)
			tree.Mine = append(tree.Mine, g)
		}
	}
	for _, groups := range [][]ctrGroup{tree.Mine, tree.Others} {
		slices.SortFunc(groups, func(a, b ctrGroup) int {
			return cmp.Or(levelRank[a.Level]-levelRank[b.Level], compareBool(a.Alone, b.Alone), strings.Compare(a.Name, b.Name))
		})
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
	g := ctrGroup{ID: partID("ctr", host, kind, name), Name: name, Level: levelOK}
	list = slices.Clone(list)
	slices.SortStableFunc(list, func(a, b engine.ContainerInfo) int {
		return cmp.Or(levelRank[classifyContainer(a).Mark()]-levelRank[classifyContainer(b).Mark()], deploys.CompareNames(a.Name, b.Name))
	})
	// A finished job says nothing of its stack, as in the lists of stacks, and
	// nor does what Dill runs beside the services.
	counted := map[string]bool{}
	for _, c := range deploys.ServiceContainers(name, list) {
		if ranFor(c) == "" {
			counted[c.ID] = true
		}
	}
	var words []ctrWord
	count := map[ctrWord]int{}
	for _, c := range list {
		cl := classifyContainer(c)
		m := ctrMember{ContainerInfo: c, RowID: "container-" + c.ID, Href: "/containers/" + c.ID,
			Level: cl.Mark(), Label: cl.Label, Filter: cl.Group, Version: imageTag(c.Image), Address: serviceAddress(c.Labels[addressLabel], nil), Said: cmp.Or(c.Status, c.State) + findings.HealthNote(c), Stale: stale, Other: other}
		if host != localGroupID {
			m.RowID, m.Href = "hc-"+host+"-"+c.ID, "/hosts/"+host+"/containers/"+c.ID
		}
		if stale {
			m.Level, m.Label = levelUnknown, "Last reported: "+cl.Label
		} else if cl.Class != "running" {
			m.Words = deploys.ClassWord(cl.Class)
		}
		m.Search = strings.ToLower(strings.Join(append([]string{c.Name, c.Image, name, c.Status, cl.Label, c.ID}, c.Ports...), " "))
		g.Members = append(g.Members, m)

		if !stale && counted[c.ID] && cl.Class != "running" {
			w := ctrWord{Level: m.Level, Text: deploys.ClassWord(cl.Class)}
			if count[w] == 0 {
				words = append(words, w)
			}
			count[w]++
			if levelRank[m.Level] < levelRank[g.Level] {
				g.Level = m.Level
			}
		}
	}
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
	if !slices.ContainsFunc(list, func(c engine.ContainerInfo) bool { return ranFor(c) == "" }) {
		g.Level, g.Mark = levelOff, "No service containers"
	}
	if stale {
		g.Level, g.Mark = levelUnknown, "Last reported; its host does not answer"
		g.Words = []ctrWord{{levelUnknown, "last reported"}}
	}
	// A group with a problem is open.
	g.Open = !stale && (g.Level == levelWrong || g.Level == levelUnknown)
	return g
}
