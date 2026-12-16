package web

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/umayr/brine/internal/engine"
)

// bigStackThreshold is the container count above which a stack is summarised
// (state bar, problems, service roll-up) instead of listed in full.
const bigStackThreshold = 8

// groupedContainersThreshold is the container count above which the stack
// Containers tab offers filtering, state chips and grouping by service.
const groupedContainersThreshold = 12

// maxTopProblems caps the problem containers listed in a big stack's summary.
const maxTopProblems = 6

// Stack chips on the list page.
const (
	chipRunning   = "running"
	chipAttention = "attention"
	chipStopped   = "stopped"
)

// containerView is one observed container, classified for display. Raw reported
// State and Status are kept next to the derived tone and label.
type containerView struct {
	ID, Name, Service, Image, State, Status string
	Ports                                   []string
	Tone, Label                             string // statebar/badge tone and label
	Running, Problem                        bool
}

type serviceCount struct {
	Name string
	N    int
}

// StackSummary is what Brine observed about one stack's containers. When the
// inventory is unavailable nothing else is known: Up and Total are not zero, they
// are unknown.
type StackSummary struct {
	Available   bool
	Total, Up   int
	Tone, Label string // badge tone (ok|warn|err|neutral|unknown) and text
	Reason      string
	Chip        string
	Parts       []StatePart
	Containers  []containerView
	Problems    []containerView
	// TopProblems is the first few Problems for the expanded summary; MoreProblems counts the rest.
	TopProblems  []containerView
	MoreProblems int
	Services     []serviceCount
	Big          bool
}

var exitedCode = regexp.MustCompile(`(?i)^exited \((-?\d+)\)`)
var replicaSuffix = regexp.MustCompile(`[-_]\d+$`)

// classifyContainer maps a reported engine state to a display tone. Anything Brine
// does not recognise is unknown and counts as a problem, never as running.
func classifyContainer(c engine.ContainerInfo) (tone, label string, running, problem bool) {
	state := strings.ToLower(strings.TrimSpace(c.State))
	switch state {
	case "running":
		if c.HealthStatus != nil && strings.EqualFold(*c.HealthStatus, "unhealthy") {
			return "warn", "unhealthy", true, true
		}
		return "ok", "running", true, false
	case "exited":
		if m := exitedCode.FindStringSubmatch(c.Status); m != nil && m[1] != "0" {
			return "err", "exited (" + m[1] + ")", false, true
		}
		return "neutral", "exited", false, false
	case "created":
		return "neutral", "created", false, false
	case "paused":
		return "warn", "paused", false, true
	case "restarting":
		return "warn", "restarting", false, true
	case "dead", "removing":
		return "err", state, false, true
	case "":
		return "unknown", "unknown", false, true
	}
	return "unknown", c.State, false, true
}

// serviceOf names the service a container belongs to: the dill.service label when
// the engine reported one, otherwise the container name without the stack prefix
// and a trailing replica number.
func serviceOf(c engine.ContainerInfo, stack string) string {
	if s := c.Labels["dill.service"]; s != "" {
		return s
	}
	name := strings.TrimPrefix(c.Name, "/")
	if stack != "" {
		name = strings.TrimPrefix(name, stack+"-")
		name = strings.TrimPrefix(name, stack+"_")
	}
	if trimmed := replicaSuffix.ReplaceAllString(name, ""); trimmed != "" {
		name = trimmed
	}
	if name == "" {
		return c.Name
	}
	return name
}

func newContainerView(c engine.ContainerInfo, stack string) containerView {
	tone, label, running, problem := classifyContainer(c)
	return containerView{
		ID: c.ID, Name: c.Name, Service: serviceOf(c, stack), Image: c.Image, State: c.State, Status: c.Status,
		Ports: c.Ports, Tone: tone, Label: label, Running: running, Problem: problem,
	}
}

// stateParts groups containers into statebar segments in a fixed severity order.
func stateParts(views []containerView) []StatePart {
	order := []string{"ok", "warn", "err", "neutral", "unknown"}
	byKey := map[string]*StatePart{}
	var keys []string
	for _, v := range views {
		key := v.Tone + "/" + v.Label
		if p, ok := byKey[key]; ok {
			p.N++
			continue
		}
		byKey[key] = &StatePart{Tone: v.Tone, Label: v.Label, N: 1}
		keys = append(keys, key)
	}
	var parts []StatePart
	for _, tone := range order {
		for _, key := range keys {
			if p := byKey[key]; p.Tone == tone {
				parts = append(parts, *p)
			}
		}
	}
	return parts
}

// summarizeStack classifies one stack from the engine's container list.
// available=false means the inventory could not be read.
func summarizeStack(stack string, containers []engine.ContainerInfo, available bool) StackSummary {
	if !available {
		return StackSummary{
			Tone: "unknown", Label: "Unavailable", Chip: chipAttention,
			Reason: "Container inventory unavailable; the last state is unknown.",
		}
	}
	s := StackSummary{Available: true}
	for _, c := range containers {
		v := newContainerView(c, stack)
		s.Containers = append(s.Containers, v)
		s.Total++
		if v.Running {
			s.Up++
		}
	}
	for _, v := range s.Containers {
		if v.Problem {
			s.Problems = append(s.Problems, v)
		}
	}
	s.TopProblems = s.Problems
	if len(s.TopProblems) > maxTopProblems {
		s.TopProblems, s.MoreProblems = s.Problems[:maxTopProblems], len(s.Problems)-maxTopProblems
	}
	seen := map[string]int{}
	for _, v := range s.Containers {
		if i, ok := seen[v.Service]; ok {
			s.Services[i].N++
			continue
		}
		seen[v.Service] = len(s.Services)
		s.Services = append(s.Services, serviceCount{v.Service, 1})
	}
	s.Parts = stateParts(s.Containers)
	s.Big = s.Total > bigStackThreshold
	switch {
	case s.Total == 0:
		s.Tone, s.Label, s.Chip, s.Reason = "neutral", "Not running", chipStopped, "No containers observed."
	case s.Up == s.Total && len(s.Problems) == 0:
		s.Tone, s.Label, s.Chip = "ok", "Running", chipRunning
	case s.Up == 0 && len(s.Problems) > 0:
		s.Tone, s.Label, s.Chip = "err", "Failed", chipAttention
		s.Reason = fmt.Sprintf("%d of %d containers need attention.", len(s.Problems), s.Total)
	case s.Up == 0:
		s.Tone, s.Label, s.Chip = "neutral", "Stopped", chipStopped
	case len(s.Problems) > 0:
		s.Tone, s.Label, s.Chip = "warn", "Degraded", chipAttention
		s.Reason = fmt.Sprintf("%d of %d containers need attention.", len(s.Problems), s.Total)
	default:
		s.Tone, s.Label, s.Chip = "warn", "Partial", chipAttention
		s.Reason = fmt.Sprintf("%d of %d containers are not running.", s.Total-s.Up, s.Total)
	}
	return s
}

// problemsFirst returns a copy ordered with problem containers first, otherwise
// keeping the reported order.
func problemsFirst(in []containerView) []containerView {
	out := make([]containerView, 0, len(in))
	for _, v := range in {
		if v.Problem {
			out = append(out, v)
		}
	}
	for _, v := range in {
		if !v.Problem {
			out = append(out, v)
		}
	}
	return out
}

// containerGroup is one service in the grouped Containers view.
type containerGroup struct {
	Name     string
	Members  []containerView // problems first
	Parts    []StatePart
	Up       int
	Problems int
	Image    string
}

// groupByService groups containers by service. Groups with problems come first.
func groupByService(in []containerView) []containerGroup {
	idx := map[string]int{}
	var groups []containerGroup
	for _, v := range in {
		i, ok := idx[v.Service]
		if !ok {
			i = len(groups)
			idx[v.Service] = i
			groups = append(groups, containerGroup{Name: v.Service, Image: v.Image})
		}
		groups[i].Members = append(groups[i].Members, v)
	}
	for i := range groups {
		g := &groups[i]
		g.Members = problemsFirst(g.Members)
		g.Parts = stateParts(g.Members)
		for _, m := range g.Members {
			if m.Running {
				g.Up++
			}
			if m.Problem {
				g.Problems++
			}
		}
	}
	var out []containerGroup
	for _, g := range groups {
		if g.Problems > 0 {
			out = append(out, g)
		}
	}
	for _, g := range groups {
		if g.Problems == 0 {
			out = append(out, g)
		}
	}
	return out
}
