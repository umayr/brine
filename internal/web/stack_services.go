package web

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/internal/findings"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/updates"
)

// The Overview of a stack: one row per service, and what a row opens to.

// serviceRow is one container of a stack.
type serviceRow struct {
	ID, Name, Service, Image, Version string
	Ports                             []string
	// Label is the address label as written, and Address what the row shows.
	Label   string
	Address stackAddress
	Mark    string
	// Words are what a container does that does not simply run, "crashed 18 min
	// ago", and Why is the reason, where one is known.
	Words, Why string
	// Status and State are what the engine reported. Up is how long one that
	// runs has done so and Health its check's answer, empty when not reported.
	// Restarts is how often the engine started it again, empty for never.
	Status, State, Up, Health, Restarts string
	Href, LogsHref                      string
	// Lines is where the last log lines of one that is wrong are read.
	Lines string
	// Base is where start, stop and restart are posted; empty when the row
	// offers none.
	Base string
	// Ask is asked before a restart of one whose network others share.
	Ask                     string
	Running, Problem, Stale bool
	// To is the version a deploy that has not ended brings, and Doing what it does
	// to this container now.
	To, Doing string
	// Deployed is set for one that is wrong: a deploy may be why.
	Deployed *lastDeploy
	Update   *rowUpdate
}

// rowUpdate is what was last found about the image of a service.
type rowUpdate struct {
	updates.Service
	Stack     string
	Ref       string
	MayChange bool
}

// To is what an update leads to: the newest version short of a major one, else
// that one, or a newer image under the same tag.
func (u *rowUpdate) To() string {
	to := ""
	if u.Versions != nil {
		for _, n := range u.Versions.Newer {
			if to == "" || n.Step != "major" {
				to = n.Tag
			}
		}
	}
	if to == "" && (u.State == updates.Available || u.State == updates.PinOutdated) {
		to = "new image"
	}
	return to
}

// Pinned is the digest to put into the stack file, as Update does not fetch it.
func (u *rowUpdate) Pinned() string {
	if u.State == updates.PinOutdated {
		return u.Digest
	}
	return ""
}

// serviceView is one service: its one container, or a group of them.
type serviceView struct {
	Name, Mark, Words string
	Rows              []serviceRow // problems first
	// Address is where the service of a group is.
	Address stackAddress
	// Bad is how many have a problem. A group always shows these; the others
	// open with it.
	Bad int
}

type stackOverview struct {
	may
	Name string
	Ref  string // the stack's "host/name"
	// Unlimited are the services with a running container that has no memory
	// limit, where the host gives none either.
	Unlimited []string
	Services  []serviceView
	// Jobs are the containers of jobs that ended well: not services, and still
	// within reach.
	Jobs []serviceRow
	Head stackHead
	// Stale is set for the last report of a host that does not answer, and
	// Silent says so.
	Stale  bool
	Silent *stackAlert
	// Failure is why the containers are not known at all.
	Failure *stackAlert
	// NotDeployed is a stack that never had a deploy, and has no containers.
	NotDeployed bool
}

// Measured is whether CPU and memory are read for any row.
func (v stackOverview) Measured() bool {
	return !v.Stale && slices.ContainsFunc(v.Services, func(s serviceView) bool {
		return slices.ContainsFunc(s.Rows, func(r serviceRow) bool { return r.Running })
	})
}

// stackReading reads the containers of one stack from whichever engine runs it.
// failure says why they are not known; a silent host's last report is in the
// reading instead.
func (h *stackPages) stackReading(ctx context.Context, stack *store.Stack) (on hostReading, failure *stackAlert) {
	name := stack.Name
	notRead := func(why string) *stackAlert {
		return &stackAlert{Level: levelUnknown, Text: "Containers not readable", Why: why}
	}
	switch {
	case stack.Host != "":
		// This machine's engine says nothing of a host stack.
		if !h.Deploys.PairedOn() {
			return hostReading{words: "not read"}, &stackAlert{Level: levelUnknown, Subject: "Host deploys", Text: "are off", Why: "This stack's host cannot be read."}
		}
		on = h.readHost(ctx, stack.Host, fleet.Anew)
		if !on.known && on.stale == nil {
			if a := h.silentAlert(ctx, stack); a != nil {
				return on, a
			}
			return on, notRead("The host's containers could not be read. Nothing is known about them from here.")
		}
		return on, nil
	}
	// What this page shows also decides what a set-aside stack offers, so no
	// result of an earlier read answers.
	val, err := h.engines.ReadWithin(ctx, hostdeploy.LocalHost, kindContainers, fleet.Anew)
	if err != nil {
		return hostReading{words: "not read"}, notRead("The engine could not list the stack's containers on " + h.machineName(ctx) + ". Nothing is known about them from here.")
	}
	mine := byStack(val.([]engine.ContainerInfo))[name]
	engine.AttachRestartCounts(ctx, h.Agent.Engine(), mine)
	return hostReading{known: true, by: map[string][]engine.ContainerInfo{name: mine}}, nil
}

// silentAlert says that the stack's host cannot be asked now, or nil.
func (h *stackPages) silentAlert(ctx context.Context, stack *store.Stack) *stackAlert {
	if stack.Host == "" || h.fleet == nil {
		return nil
	}
	host, paired := h.fleet.dir.Get(stack.Host)
	if !paired {
		return &stackAlert{Level: levelUnknown, Subject: "This stack's host", Text: "has been removed", Why: "Its host is no longer paired. Containers, volumes and files there stay, and Brine cannot tell what runs."}
	}
	if host.Connected && host.Refused == "" {
		return nil
	}
	a := &stackAlert{Level: levelUnknown, ID: "stack-host-silent", Subject: host.Name, Href: "/hosts/" + url.PathEscape(host.ID), Text: "does not answer", Why: hostDownText(host)}
	if host.Refused != "" {
		a.Text, a.Why = "was refused", host.Refused
		// The agent's own words are not a held person's.
		if auth.Held(ctx) {
			a.Why = heldWords
		}
	} else {
		a.At, a.AtLabel = host.LastSeen, "last seen"
	}
	if !auth.Opens(ctx, a.Href) {
		a.Href = ""
	}
	return a
}

// stackOverviewOf draws the Overview and the head from one reading and the
// stack's row.
func (h *stackPages) stackOverviewOf(r *http.Request, stack *store.Stack, on hostReading, failure *stackAlert, row stackRow) stackOverview {
	name := stack.Name
	v := stackOverview{may: mayOf(r), Name: name, Ref: h.at(stack), Failure: failure, NotDeployed: row.NotDeployed}
	containers := on.by[name]
	if !on.known {
		containers, v.Stale = on.stale[name], on.stale != nil
	}
	if v.Stale {
		if v.Silent = h.silentAlert(r.Context(), stack); v.Silent != nil {
			v.Silent.Why += " What is shown is what it last reported."
		} else {
			v.Silent = &stackAlert{Level: levelUnknown, Text: "Last reported", Why: "The host was not read now (" + on.words + "), so this may be out of date.", At: on.staleAt}
		}
	}
	containers = h.namedImages(stack.Host, h.Deploys.Marked(stack, containers))
	prefix := ""
	if stack.Host != "" {
		prefix = "/hosts/" + url.PathEscape(stack.Host)
	}
	found := h.updates.foundFor(r, stack)
	var attempt *hostdeploy.Record
	if auth.CookieAuthenticated(r) {
		attempt = h.stackAttempt(r.Context(), stack)
	}
	toRow := func(c engine.ContainerInfo) serviceRow {
		out := newServiceRow(c, v.Ref, v.Stale)
		out.Href = prefix + "/containers/" + url.PathEscape(c.ID)
		// A container's page and its actions are closed to a held person.
		open := v.Opens(out.Href)
		if !open {
			out.Href = ""
		}
		if out.Mark == levelWrong {
			out.Deployed = row.Deployed
		}
		if !v.Stale && v.CanRun() && open {
			out.Base = "/web" + prefix + "/containers/" + url.PathEscape(c.ID)
			out.Ask = restartQuestion(containers, c)
		}
		out.Update = found[out.Service]
		if !v.Stale && out.Service != "" {
			out.deploying(attempt)
		}
		return out
	}

	shown := deploys.ServiceContainers(name, containers)
	index := map[string]int{}
	for _, c := range shown {
		row := toRow(c)
		i, ok := index[row.Service]
		if !ok {
			i = len(v.Services)
			index[row.Service] = i
			v.Services = append(v.Services, serviceView{Name: row.Service})
		}
		v.Services[i].Rows = append(v.Services[i].Rows, row)
	}
	for _, c := range containers {
		if !slices.ContainsFunc(shown, func(s engine.ContainerInfo) bool { return s.ID == c.ID }) {
			job := toRow(c)
			job.Update = nil
			v.Jobs = append(v.Jobs, job)
		}
	}
	for i := range v.Services {
		v.Services[i].sum(v.Stale)
	}
	// Services with something wrong stand first.
	slices.SortStableFunc(v.Services, func(a, b serviceView) int {
		rank := func(s serviceView) int {
			if s.Mark == levelWrong || s.Mark == levelUnknown {
				return levelRank[s.Mark]
			}
			return levelRank[levelOK]
		}
		return rank(a) - rank(b)
	})

	v.Head = stackHead{Level: row.Level, Sentence: row.Words, Known: on.known}
	if on.known {
		for _, c := range containers {
			v.Head.Total++
			if newContainerView(c, name).Running {
				v.Head.Up++
			}
		}
	} else if !v.Stale {
		v.Head.Level, v.Head.Sentence = levelUnknown, "Container inventory unavailable; the last state is unknown."
	}
	v.Head.Sentence = cmp.Or(v.Head.Sentence, "Running")
	if !v.Stale {
		v.Unlimited = h.unlimited(stack, containers)
	}
	return v
}

// sum gives a service the mark and the words of its containers.
func (s *serviceView) sum(stale bool) {
	slices.SortStableFunc(s.Rows, func(a, b serviceRow) int {
		if a.Problem != b.Problem {
			if a.Problem {
				return -1
			}
			return 1
		}
		return levelRank[a.Mark] - levelRank[b.Mark]
	})
	s.Mark = s.Rows[0].Mark
	up := 0
	for _, row := range s.Rows {
		if row.Problem {
			s.Bad++
		}
		if row.Running {
			up++
		}
	}
	var label string
	var ports []string
	for _, row := range s.Rows {
		label = cmp.Or(label, row.Label)
		ports = append(ports, row.Ports...)
	}
	s.Address = serviceAddress(label, ports)
	switch {
	case stale:
		s.Words = "last reported"
	case s.Bad > 0:
		s.Words = fmt.Sprintf("%d of %d need a look", s.Bad, len(s.Rows))
	case up < len(s.Rows):
		s.Words = fmt.Sprintf("%d of %d running", up, len(s.Rows))
	}
}

// newServiceRow is what one container says of itself.
// at is the stack's "host/name".
func newServiceRow(c engine.ContainerInfo, at string, stale bool) serviceRow {
	_, stack, _ := strings.Cut(at, "/")
	cv := newContainerView(c, stack)
	name := strings.TrimPrefix(c.Name, "/")
	path := stackHref(at)
	out := serviceRow{ID: c.ID, Name: name, Service: cv.Service, Image: c.Image, Version: imageTag(c.Image), Ports: c.Ports,
		Label: c.Labels[addressLabel], Address: serviceAddress(c.Labels[addressLabel], c.Ports),
		Mark: serviceMark(c), Status: strings.TrimSpace(cmp.Or(c.Status, c.State) + findings.HealthNote(c)), State: c.State,
		Running: cv.Running, Problem: cv.Problem, Stale: stale, LogsHref: path + "?tab=logs&service=" + url.QueryEscape(name)}
	if c.HealthStatus != nil {
		out.Health = *c.HealthStatus
	}
	if cv.Restarts != "0" {
		out.Restarts = cmp.Or(cv.Restarts, "Not reported")
	}
	if up, ok := strings.CutPrefix(c.Status, "Up "); ok && c.State == "running" {
		out.Up, _, _ = strings.Cut(up, " (")
	}
	out.Words, out.Why = rowWords(c)
	if stale {
		out.Mark, out.Words = levelUnknown, "last reported "+cmp.Or(out.Words, "running")
		return out
	}
	if out.Mark == levelWrong && c.State != "created" {
		out.Lines = "/web" + path + "/logs?follow=0&tail=8&container=" + url.QueryEscape(name)
	}
	return out
}

// deploying marks the container of a service that rec, a request that has not
// ended, still changes: the one of its present step, and every one that is yet to
// get its new version.
func (row *serviceRow) deploying(rec *hostdeploy.Record) {
	if rec == nil || !rec.Unresolved() {
		return
	}
	if tag := imageTag(deploys.ImagesOf(rec)[row.Service].Ref); tag != row.Version {
		row.To = tag
	}
	steps := courseOf(rec).Steps
	if now := steps[len(steps)-1]; now.Of == row.Service && now.Kind != "sent" {
		row.Doing = now.Words
		if row.Mark = levelRunning; now.State != "running" {
			row.Mark = levelUnknown
		}
	}
}

// rowWords is what a container does that does not simply run, in a few words,
// and why, where that is known.
func rowWords(c engine.ContainerInfo) (words, why string) {
	cl := classifyContainer(c)
	exit := ""
	if cl.ExitCode != nil {
		exit = fmt.Sprintf("Exit %d. ", *cl.ExitCode)
	}
	switch cl.Class {
	case "running":
		if c.HealthStatus != nil && *c.HealthStatus == "starting" {
			return "starting", ""
		}
		return "", ""
	case "failed", "killed":
		words = deploys.ClassWord(cl.Class)
		if ago := engine.EndedAgo(c.Status); ago > 0 {
			words += " " + shortAge(ago) + " ago"
		}
		switch {
		case c.State == "dead":
			exit += "The engine could not remove it."
		case c.Killed == engine.KilledByMemory:
			exit += "It ran out of memory."
		case cl.Class == "killed":
			exit += "Something outside the app killed it, most often for want of memory."
		}
		return words, strings.TrimSpace(exit)
	case "unhealthy":
		return deploys.ClassWord(cl.Class), "It runs, and its health check fails."
	case "restarting":
		return deploys.ClassWord(cl.Class), "It ends, and the engine starts it again."
	case "waiting":
		return deploys.ClassWord(cl.Class), "It starts when its storage is there."
	case "cutoff":
		if c.State == "running" {
			return deploys.ClassWord(cl.Class), "The container whose network it shares has started again since."
		}
		return deploys.ClassWord(cl.Class), "It could not start: the container whose network it shares was not running."
	case "aside":
		return deploys.ClassWord(cl.Class), "An update was interrupted."
	}
	return strings.ToLower(cl.Label), ""
}

// foundFor is what the last check found, by service, for whom the page shows it
// to: an owner's browser session.
func (h *updatePages) foundFor(r *http.Request, stack *store.Stack) map[string]*rowUpdate {
	v := h.updatesFor(r, stack)
	if v == nil || !v.Known {
		return nil
	}
	out := make(map[string]*rowUpdate, len(v.Services))
	for _, s := range v.Services {
		u := &rowUpdate{Service: s, Stack: stack.Name, Ref: h.at(stack), MayChange: v.MayChange}
		if u.To() != "" || s.State == updates.CannotTell || s.Versions != nil && s.Versions.State == updates.CannotTell {
			out[s.Service] = u
		}
	}
	return out
}

// Offered is the version To names where the page can write it into the stack
// file, or "".
func (u *rowUpdate) Offered() string {
	to := u.To()
	if !u.MayChange || u.Versions == nil {
		return ""
	}
	for _, n := range u.Versions.Newer {
		if n.Tag == to {
			return to
		}
	}
	return ""
}

// Held reports whether nothing is checked because an earlier version runs.
func (u *rowUpdate) Held() bool { return u.Reason == updates.ReasonEarlier }

// Unclear is why it could not be told whether there is something newer, or "".
func (u *rowUpdate) Unclear() string {
	switch {
	case u.To() != "":
		return ""
	case u.State == updates.CannotTell:
		return u.Reason
	case u.Versions != nil && u.Versions.State == updates.CannotTell:
		return u.Versions.Reason
	}
	return ""
}

// Seen is when a newer image under the same tag was first found.
func (u *rowUpdate) Seen() time.Time {
	if u.Since == nil || u.State != updates.Available && u.State != updates.PinOutdated {
		return time.Time{}
	}
	return *u.Since
}

// restartQuestion is asked before a restart of a container whose network others
// run in, which Dill restarts after it. It is empty for any other.
func restartQuestion(list []engine.ContainerInfo, c engine.ContainerInfo) string {
	if !engine.DillAssociated(&c) {
		return ""
	}
	var sharers []string
	for _, other := range list {
		if other.NetworkOf == c.ID && other.State == "running" {
			sharers = append(sharers, deploys.ServiceOf(other, other.Stack))
		}
	}
	slices.Sort(sharers)
	sharers = slices.Compact(sharers)
	after := " use its network and are restarted after it."
	switch len(sharers) {
	case 0:
		return ""
	case 1:
		after = " uses its network and is restarted after it."
	}
	return "Restart " + deploys.ServiceOf(c, c.Stack) + "? " + andWords(sharers) + after
}

// unlimited are the services of a stack's running containers that have no
// memory limit and will get none: the host has no default for it. A limit that
// is not known is not said to be missing.
func (h *stackPages) unlimited(stack *store.Stack, containers []engine.ContainerInfo) []string {
	if store := h.Deploys.Requests.Limits; store != nil {
		host, _ := h.Deploys.Host(stack)
		if limits, err := store.For(host); err != nil || limits.MemoryPercent != 0 {
			return nil
		}
	}
	var out []string
	for _, c := range containers {
		if name := deploys.ServiceOf(c, stack.Name); c.Unlimited() && name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}
