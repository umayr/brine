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
	// Restarts is the engine's restart count; empty means not reported.
	Restarts         string
	Ports            []string
	Tone, Label      string // statebar/badge tone and label
	Running, Problem bool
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

var replicaSuffix = regexp.MustCompile(`[-_]\d+$`)

// stackContainerState reads a container through the shared classification, so the stack
// pages agree with the containers list and the dashboard. Anything not recognised is
// unknown and counts as a problem, never as running. The raw status text stays beside it.
func stackContainerState(c engine.ContainerInfo) (tone, label string, running, problem bool) {
	cl := classifyContainer(c)
	label = strings.ToLower(cl.Label)
	if cl.ExitCode != nil && *cl.ExitCode != 0 {
		label = fmt.Sprintf("exited (%d)", *cl.ExitCode)
	}
	return cl.Tone, label, cl.Group == "running" || cl.Class == "unhealthy", cl.Problem() || cl.Group == "unknown"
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
	tone, label, running, problem := stackContainerState(c)
	return containerView{
		ID: c.ID, Name: c.Name, Service: serviceOf(c, stack), Image: c.Image, State: c.State, Status: c.Status,
		Ports: c.Ports, Restarts: restartCount(c.RestartCount), Tone: tone, Label: label, Running: running, Problem: problem,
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
