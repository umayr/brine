package findings

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// How bad what a container says of its stack is.
const (
	LevelWrong   = "wrong"
	LevelUnknown = "unknown"
)

// Says is deploys.ContainerSays with how bad it is, empty when nothing is
// wrong.
func Says(c engine.ContainerInfo) (state, level, words string) {
	state, words = deploys.ContainerSays(c)
	switch {
	case state == "unknown":
		level = LevelUnknown
	case words != "":
		level = LevelWrong
	}
	return state, level, words
}

// Saying is one thing the containers of a stack have to say: how bad, and its
// words, such as "web crashed" or "2 down".
type Saying struct{ Level, Words string }

// downWords are what is said of a container that does not run as it should.
var downWords = []string{"crashed", "killed", "restarting"}

func saidRank(s Saying) int {
	switch {
	case s.Words == "crashed", s.Words == "killed":
		return 0
	case s.Level == LevelWrong:
		return 1
	}
	return 2
}

// ContainerSayings is what a stack's containers have to say that is wrong or
// not known, the worst first: one saying for all that is wrong, and one for all
// that is not known. Containers an update set aside are said apart.
func ContainerSayings(stack string, containers []engine.ContainerInfo) (said []Saying) {
	bad := map[string][]string{} // words to the services they are said of
	var order []Saying
	for _, c := range containers {
		_, level, words := Says(c)
		if level == "" {
			continue
		}
		if _, seen := bad[words]; !seen {
			order = append(order, Saying{level, words})
		}
		bad[words] = append(bad[words], deploys.ServiceOf(c, stack))
	}
	// What ended with an error is named before what still runs badly.
	slices.SortStableFunc(order, func(a, b Saying) int { return saidRank(a) - saidRank(b) })
	if _, aside := bad["set aside"]; aside {
		order = slices.DeleteFunc(order, func(s Saying) bool { return s.Words == "set aside" })
		said = append(said, Saying{LevelWrong, deploys.ClassWord("aside")})
	}
	for _, level := range []string{LevelWrong, LevelUnknown} {
		of := slices.DeleteFunc(slices.Clone(order), func(s Saying) bool { return s.Level != level })
		n, down := 0, true
		for _, s := range of {
			n += len(bad[s.Words])
			down = down && slices.Contains(downWords, s.Words)
		}
		switch {
		case n == 0:
		case n == 1:
			said = append(said, Saying{level, bad[of[0].Words][0] + " " + of[0].Words})
		case down:
			said = append(said, Saying{level, fmt.Sprintf("%d down", n)})
		case len(of) == 1:
			said = append(said, Saying{level, fmt.Sprintf("%d %s", n, of[0].Words)})
		default:
			said = append(said, Saying{level, fmt.Sprintf("%d failing", n)})
		}
	}
	return said
}

// reasonLimit is how many containers a stack's reason names.
const reasonLimit = 6

type containerProblem struct {
	Sev             Severity
	Kind            Kind // of one of a stack's services
	Label, Words    string
	Name, Status    string
	Since           string
	ID, ServiceName string
	// Occurs is the container and what is wrong with it, coarsely: one that
	// loops is crashed and restarting by turns, which is one thing.
	Occurs string
}

// classKinds is the kind of each deploys.ContainerClass that is a problem.
var classKinds = map[string]Kind{
	"failed": ContainerCrashed, "killed": ContainerKilled, "restarting": ContainerRestarting,
	"unhealthy": ContainerUnhealthy, "waiting": ContainerWaiting, "cutoff": ContainerNoNetwork,
}

// problemOf reports whether a container is a finding: what deploys.ContainerSays
// finds wrong or not known. One that was stopped is no problem.
func problemOf(c engine.ContainerInfo) (containerProblem, bool) {
	state, level, words := Says(c)
	p := containerProblem{ID: c.ID, Name: c.Name, Status: c.Status + HealthNote(c) + restartNote(c), Since: endedAgo(c), Words: words}
	if level == "" {
		return p, false
	}
	class, _ := deploys.ContainerClass(c)
	p.Sev, p.Label, p.Kind = Warn, Capitalize(deploys.ClassWord(class)), classKinds[class]
	family := class
	switch {
	case level == LevelUnknown:
		family = "unknown"
	case class == "failed", class == "killed", class == "restarting":
		family = "down"
	}
	p.Occurs = c.ID + " " + family
	switch {
	case state == "err":
		p.Sev = Err
	case level == LevelUnknown:
		p.Sev, p.Kind = Unknown, ContainerStateUnknown
		if c.State == "exited" {
			p.Label = "Exit code unknown"
		} else if c.State == "unknown" || c.State == "unreachable" {
			p.Label = "State unknown"
		}
	}
	return p, true
}

// endedAgo is when a container ended, in the engine's words, or empty. The
// uptime of a running container says nothing of when it turned unhealthy.
func endedAgo(c engine.ContainerInfo) string {
	i := strings.LastIndex(c.Status, ") ")
	if i < 0 || !strings.HasSuffix(c.Status, " ago") || (c.State != "exited" && c.State != "restarting") {
		return ""
	}
	rest := c.Status[i+2:]
	return strings.ToLower(rest[:1]) + rest[1:]
}

// HealthNote appends the reported health when Status does not carry it, as
// Podman's does not: "Up 42 seconds" alone reads as fine for an unhealthy
// container. Docker's Status already ends with it.
func HealthNote(c engine.ContainerInfo) string {
	if c.HealthStatus == nil || *c.HealthStatus == "" {
		return ""
	}
	note := " (" + *c.HealthStatus + ")"
	if *c.HealthStatus == "starting" {
		note = " (health: starting)"
	}
	if strings.HasSuffix(c.Status, strings.TrimPrefix(note, " ")) {
		return ""
	}
	return note
}

// restartNote appends the engine's restart count when it was read and is above
// zero. An unknown or zero count says nothing.
func restartNote(c engine.ContainerInfo) string {
	if c.RestartCount == nil || *c.RestartCount == 0 {
		return ""
	}
	if *c.RestartCount == 1 {
		return " · restarted 1 time"
	}
	return fmt.Sprintf(" · restarted %d times", *c.RestartCount)
}

// containerPlace is where a list of containers was read: Brine's own machine,
// or a paired host.
type containerPlace struct {
	ID, Name string // the host's; the name is empty while there is one host
	// Prefix is what stands before a stack's name in its "host/name" there.
	Prefix string
}

// containersOn is a finding for each stack with a container problem, in the
// words of the stack's row, and for each other container with one. known names
// the stacks whose containers are grouped.
func (j *judging) containersOn(containers []engine.ContainerInfo, known map[string]bool, place containerPlace) []Finding {
	type stackProblems struct {
		problems   []containerProblem
		containers []engine.ContainerInfo
		running    int
	}
	byStack := map[string]*stackProblems{}
	var stackOrder []string
	var out []Finding
	other := func(stack string) bool { return j.ours != nil && !j.ours[stack] }
	// An end with an error that is a week old and not of a stack of Brine's is
	// past: only the Containers page goes on showing it.
	past := func(c engine.ContainerInfo, stack string, p containerProblem) bool {
		return p.Sev == Err && other(stack) && engine.EndedAgo(c.Status) >= 7*24*time.Hour
	}
	one := func(kind Kind, word string, p containerProblem, about Subject) {
		about.Host, about.HostName, about.Container = place.ID, place.Name, p.ID
		out = append(out, Finding{Kind: kind, Severity: p.Sev, Word: word, Reason: p.Status, Ended: p.Since, Subject: about, Other: other(about.Stack),
			Occurrence: once(p.Occurs), OfContainers: true})
	}
	for _, c := range containers {
		// interrupted reports these: they are neither strays nor stopped services.
		if engine.SetAside(c) {
			continue
		}
		if stack, job := c.Labels["dill.job-stack"], c.Labels["dill.job-name"]; stack != "" && job != "" {
			at := place.Prefix + stack
			// Where a stack's runs are known of, a run's container says nothing:
			// the run does, and nothing is said of a job that waits or runs.
			if runs, known := j.runs[at]; known {
				if status := runs.Job(job); !runs.Others[c.ID] || status != nil && status.Current != nil {
					continue
				}
			}
			if p, ok := problemOf(c); ok && !j.toldJobs[at+"\x00"+job] && !past(c, at, p) {
				kind, word := JobWarning, "Job "+strings.ToLower(p.Label)
				switch p.Sev {
				case Err:
					kind, word = JobFailed, "Job failed"
				case Unknown:
					kind = JobUnknown
				}
				about := of(at)
				about.Job = job
				one(kind, word, p, about)
			}
			continue
		}
		at := place.Prefix + c.Stack
		managedKnown := c.Stack != "" && known[at]
		if managedKnown {
			sp := byStack[at]
			if sp == nil {
				sp = &stackProblems{}
				byStack[at] = sp
				stackOrder = append(stackOrder, at)
			}
			sp.containers = append(sp.containers, c)
			if c.State == "running" {
				sp.running++
			}
		}
		p, ok := problemOf(c)
		if !ok || past(c, at, p) {
			continue
		}
		if managedKnown {
			p.ServiceName = deploys.ServiceOf(c, c.Stack)
			byStack[at].problems = append(byStack[at].problems, p)
			continue
		}
		// It is named as itself: at is not said to be a stack of Brine's.
		about := Subject{Name: c.Name, Project: c.Stack}
		about.Host, about.HostName, about.Container = place.ID, place.Name, p.ID
		out = append(out, Finding{Kind: p.Kind, Severity: p.Sev, Word: p.Words, Reason: p.Status, Ended: p.Since, Subject: about, Other: other(at),
			Occurrence: once(p.Occurs), OfContainers: true})
	}
	for _, at := range stackOrder {
		sp := byStack[at]
		about := of(at)
		about.Host, about.HostName = place.ID, place.Name
		name := about.StackName
		if len(sp.problems) == 0 {
			continue
		}
		slices.SortStableFunc(sp.problems, func(a, b containerProblem) int { return a.Sev.rank() - b.Sev.rank() })
		var each, occurs []string
		for _, p := range sp.problems {
			occurs = append(occurs, p.Occurs)
		}
		for i, p := range sp.problems {
			if i == reasonLimit {
				each = append(each, fmt.Sprintf("%d more", len(sp.problems)-i))
				break
			}
			each = append(each, p.Name+": "+p.Status)
		}
		shown := deploys.ServiceContainers(name, sp.containers)
		reason := strings.Join(each, ". ") + fmt.Sprintf(". %d of %d running.", sp.running, len(shown))
		var word string
		if said := ContainerSayings(name, shown); len(said) > 0 {
			word = said[0].Words
		}
		// Since when is said only of the container the words name.
		ended := ""
		for _, c := range shown {
			if _, level, _ := Says(c); level != "" && strings.HasPrefix(word, deploys.ServiceOf(c, name)+" ") {
				ended = endedAgo(c)
				break
			}
		}
		worst := sp.problems[0]
		for _, p := range sp.problems[1:] {
			if p.Sev == worst.Sev && deploys.WorseWord(p.Words, worst.Words) {
				worst = p
			}
		}
		if len(sp.problems) == 1 {
			about.Service, about.Container = worst.ServiceName, worst.ID
		}
		out = append(out, Finding{Kind: worst.Kind, Severity: sp.problems[0].Sev, Word: word, Reason: reason, Ended: ended, Subject: about,
			Occurrence: occurs, OfContainers: true})
	}
	return out
}

// containerFindings is what this machine's containers say, and the hosts with
// more containers than are observed.
func (j *judging) containerFindings() []Finding {
	var out []Finding
	if j.ContainersRead != Failed {
		known := map[string]bool{}
		for _, s := range j.Stacks {
			known[j.at(s.Host, s.Name)] = true
		}
		out = j.containersOn(j.Containers, known, containerPlace{ID: hostdeploy.LocalHost, Name: j.LocalName, Prefix: j.at("", "")})
	}
	unobserved := func(id, name string, containers int) {
		if j.Observing && containers > webhooks.MaxObserved {
			out = append(out, Finding{Kind: ContainersNotObserved, Severity: Unknown, Word: "Containers are not observed",
				Reason:  fmt.Sprintf("It has %d containers, and Brine observes at most %d on a host. It tells of no broken app there and restarts none.", containers, webhooks.MaxObserved),
				Subject: Subject{Name: name, Host: id, HostName: name}, Since: j.now, SinceIs: Judged})
		}
	}
	unobserved(hostdeploy.LocalHost, cmp.Or(j.LocalName, "Containers"), len(j.Containers))
	for _, h := range j.Hosts {
		if read := j.HostContainers[h.ID]; read.State == fleet.Known {
			unobserved(h.ID, h.Name, len(read.Containers))
		}
	}
	return out
}

// interrupted is a finding for each stack with containers an update set aside,
// unless Brine's own request on it is still running: that is the update at
// work. latest is each stack's newest deploy record.
func (j *judging) interrupted(latest map[string]Deploy) []Finding {
	var out []Finding
	for _, s := range j.Stacks {
		containers, id, host, at := j.Containers, hostdeploy.LocalHost, j.LocalName, j.now
		if s.Host != "" {
			read := j.HostContainers[s.Host]
			if read.State != fleet.Known {
				continue // the host's own finding says its containers are not known
			}
			containers, id, host, at = read.Containers, s.Host, "", read.At
			for _, h := range j.Hosts {
				if h.ID == s.Host {
					host = h.Name
				}
			}
		}
		aside := setAside(s, containers)
		if len(aside) == 0 {
			continue
		}
		reason := "Containers it replaced are still set aside. Recover the previous or the current containers."
		ref := j.at(s.Host, s.Name)
		if d, ok := latest[ref]; ok {
			switch r := d.Record; {
			case (r.Outcome == "" || r.Outcome == hostdeploy.OutcomeRunning) && !r.Fenced && j.now.Sub(d.Record.Sent()) <= j.PendingAfter:
				continue
			case r.Unresolved():
				reason = "Containers it replaced are still set aside. Acknowledge the interrupted request, then recover."
			}
		}
		about := of(ref)
		about.Host, about.HostName = id, host
		out = append(out, Finding{Kind: ContainersSetAside, Severity: Err, Word: Capitalize(deploys.ClassWord("aside")), Reason: reason,
			Subject: about, Count: len(aside), Since: at, SinceIs: ReadAt, Occurrence: aside})
	}
	return out
}

// setAside are the IDs of the stack's containers that are set aside.
func setAside(s *store.Stack, containers []engine.ContainerInfo) (ids []string) {
	for _, c := range containers {
		if c.Stack == s.Name && engine.SetAside(c) {
			ids = append(ids, c.ID)
		}
	}
	return ids
}
