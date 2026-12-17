package web

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostengine"
	"github.com/umayr/brine/internal/hosts"
)

// hostReadTimeout is how long a read of a paired host's containers may take. It
// applies to reads only: a change has its own, longer deadline.
const hostReadTimeout = 5 * time.Second

// localGroupID names this host's group. A paired host's ID is hex, so it cannot
// collide.
const localGroupID = "local"

// Group states. Each is a different situation and is shown as its own thing.
const (
	groupRows         = "rows"
	groupLoading      = "loading"
	groupDisconnected = "disconnected"
	groupUnavailable  = "unavailable" // the engine is not answering, or has no identity
	groupTimeout      = "timeout"
	groupStale        = "stale" // a later read failed after rows were shown
	groupChanged      = "changed"
	groupFailed       = "failed" // the host answered with something other than rows
)

// Fixed texts, shown as they are.
const (
	textManaged = "Managed by Dill. Start and restart for remote stacks come with deploys through the agent."
	textSelf    = "This is the host's Brine agent; it can't stop or restart itself."
	textUnknown = "Access unknown"
)

func textReadOnly(host string) string {
	return host + "'s agent is read-only. To allow changes, open Hosts → " + host + " → Edit and run the new command with deploy access."
}

// hostEngines maps a host to its container engine, remembers what it last
// read, and builds the group each host shows.
type hostEngines struct {
	dir     hosts.Directory
	now     func() time.Time
	timeout time.Duration
	open    func(id string) engine.Engine

	mu     sync.Mutex
	last   map[string]*hostRead
	known  map[string]string // the engine ID last seen for a host
	flight map[string]*readCall
}

// hostRead is the last read that worked, by Brine's clock.
type hostRead struct {
	rows []engine.ContainerInfo
	at   time.Time
}

type readCall struct {
	done chan struct{}
	rows []engine.ContainerInfo
	err  error
}

func newHostEngines(dir hosts.Directory) *hostEngines {
	return &hostEngines{
		dir: dir, now: time.Now, timeout: hostReadTimeout,
		open:   func(id string) engine.Engine { return hostengine.New(dir, id) },
		last:   map[string]*hostRead{},
		known:  map[string]string{},
		flight: map[string]*readCall{},
	}
}

// Engine is the host's engine.
func (e *hostEngines) Engine(id string) engine.Engine { return e.open(id) }

// hostAccess is what Brine last heard of a host's access.
type hostAccess struct {
	Known    bool
	Deploy   bool
	ReadOnly bool
}

func accessOf(host hosts.Host) hostAccess {
	switch host.Description.GetAccess() {
	case agentapi.Access_ACCESS_DEPLOY:
		return hostAccess{Known: true, Deploy: true}
	case agentapi.Access_ACCESS_READ_ONLY:
		return hostAccess{Known: true, ReadOnly: true}
	}
	return hostAccess{}
}

// changeRefusal is why Brine will not send a change to this host, or "" if it
// will. It is only what Brine last heard: the agent's answer decides.
func changeRefusal(host hosts.Host) string {
	switch a := accessOf(host); {
	case a.ReadOnly:
		return textReadOnly(host.Name)
	case !a.Known:
		return textUnknown
	}
	return ""
}

// read lists a host's containers, once at a time for each host. A read that
// arrives while another is running shares its answer. The read ends after the
// timeout whatever the caller does.
func (e *hostEngines) read(ctx context.Context, id string) ([]engine.ContainerInfo, error) {
	e.mu.Lock()
	call, running := e.flight[id]
	if !running {
		call = &readCall{done: make(chan struct{})}
		e.flight[id] = call
		go e.run(id, call)
	}
	e.mu.Unlock()
	select {
	case <-call.done:
		return call.rows, call.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (e *hostEngines) run(id string, call *readCall) {
	ctx, cancel := context.WithTimeout(context.Background(), e.timeout)
	defer cancel()
	rows, err := e.open(id).ListContainers(ctx)
	e.mu.Lock()
	if err == nil {
		e.last[id] = &hostRead{rows: rows, at: e.now()}
	}
	delete(e.flight, id)
	e.mu.Unlock()
	call.rows, call.err = rows, err
	close(call.done)
}

// groupRowView is a container in a group, with what its buttons may do.
type groupRowView struct {
	engine.ContainerInfo
	RowID, Href, Base string
	Remote            bool
	Actions           []rowAction
	Why               string // why a button is off for the whole host, or ""
	WhyID             string
}

// rowAction is one button of a row. A button that is off has no request.
type rowAction struct {
	Label, Verb string
	Emergency   bool
	Off         bool
	Why         string
	Icon        string
}

// hostGroup is what one host shows on the Containers page.
type hostGroup struct {
	ID, Name   string
	Local      bool
	State      string
	Rows       []groupRowView
	Count      string // "—" when the host cannot be counted
	ReadAt     hostStamp
	HasReadAt  bool
	StaleSince string
	LastSeen   hostStamp
	HasSeen    bool
	Message    string
	ReadOnly   bool
	AccessNote string
	Poll       bool // the first read has not been asked for yet
	Reload     bool // ask again at once, as the engine changed
	Href       string
	Timeout    int
}

// skeleton is a group before its first read.
func (e *hostEngines) skeleton(host hosts.Host) hostGroup {
	return hostGroup{ID: host.ID, Name: host.Name, State: groupLoading, Count: "—", Poll: true, Timeout: int(e.timeout / time.Second)}
}

func localSkeleton() hostGroup {
	return hostGroup{ID: localGroupID, Name: "This host", Local: true, State: groupLoading, Count: "—", Poll: true}
}

// group reads one paired host and says what to show.
func (e *hostEngines) group(ctx context.Context, host hosts.Host) hostGroup {
	g := hostGroup{ID: host.ID, Name: host.Name, Count: "—", Timeout: int(e.timeout / time.Second)}
	g.LastSeen, g.HasSeen = hostStampOf(host.LastSeen)
	access := accessOf(host)
	g.ReadOnly = access.ReadOnly
	why := changeRefusal(host)
	if !host.Connected {
		g.State = groupDisconnected
		if !g.HasSeen {
			g.Message = "Not seen since Brine started"
		}
		return g
	}
	engineID := host.Description.GetEngine().GetId()
	if host.Description != nil && engineID == "" {
		g.State = groupUnavailable
		return g
	}

	e.mu.Lock()
	changed := engineID != "" && e.known[host.ID] != "" && e.known[host.ID] != engineID
	if engineID != "" {
		e.known[host.ID] = engineID
	}
	if changed {
		delete(e.last, host.ID)
	}
	e.mu.Unlock()
	if changed {
		g.State, g.Reload = groupChanged, true
		return g
	}

	rows, err := e.read(ctx, host.ID)
	if err != nil {
		e.mu.Lock()
		last := e.last[host.ID]
		e.mu.Unlock()
		if last != nil {
			g.State = groupStale
			g.Rows = e.rows(host, last.rows, why)
			g.Count = fmt.Sprint(len(g.Rows))
			g.ReadAt, g.HasReadAt = hostStampOf(last.at)
			g.StaleSince = last.at.Local().Format("15:04")
			return g
		}
		switch {
		case errors.Is(err, context.DeadlineExceeded) || status.Code(err) == codes.DeadlineExceeded:
			g.State = groupTimeout
		case agentapi.ReasonOf(err) == agentapi.ReasonEngineUnavailable:
			g.State = groupUnavailable
		default:
			g.State, g.Message = groupFailed, err.Error() // fixed words, never the agent's own text
		}
		return g
	}
	g.State = groupRows
	g.Rows = e.rows(host, problemsFirst(rows), why)
	g.Count = fmt.Sprint(len(g.Rows))
	g.ReadAt, g.HasReadAt = hostStampOf(e.now())
	return g
}

// rows turns a host's containers into what a group shows.
func (e *hostEngines) rows(host hosts.Host, list []engine.ContainerInfo, why string) []groupRowView {
	if list == nil {
		return nil
	}
	out := make([]groupRowView, 0, len(list))
	for _, c := range list {
		out = append(out, remoteRow(host, c, why))
	}
	return out
}

func remoteRow(host hosts.Host, c engine.ContainerInfo, why string) groupRowView {
	base := "/web/hosts/" + host.ID + "/containers/" + c.ID
	row := groupRowView{
		ContainerInfo: c, Remote: true, Why: why,
		RowID: "hc-" + host.ID + "-" + c.ID, Href: "/hosts/" + host.ID + "/containers/" + c.ID, Base: base,
	}
	row.WhyID = "why-" + row.RowID
	managed := engine.DillAssociated(&c)
	off := func(label, verb, reason string) rowAction {
		return rowAction{Label: label, Verb: verb, Off: true, Why: reason}
	}
	add := func(a rowAction) {
		if why != "" {
			a.Off, a.Why = true, why
		}
		row.Actions = append(row.Actions, a)
	}
	if c.State == "running" {
		switch {
		case managed:
			add(rowAction{Label: "Emergency stop", Verb: "stop", Emergency: true})
			add(off("Restart", "restart", textManaged))
		default:
			add(rowAction{Label: "Stop", Verb: "stop"})
			add(rowAction{Label: "Restart", Verb: "restart"})
		}
	} else if managed {
		add(off("Start", "start", textManaged))
	} else {
		add(rowAction{Label: "Start", Verb: "start"})
	}
	if why != "" {
		for i := range row.Actions {
			row.Actions[i].Off, row.Actions[i].Why = true, why
		}
	}
	return row
}

// localRow is a container of this host's engine. Its actions are the ones the
// list has always had.
func localRow(c engine.ContainerInfo) groupRowView {
	row := groupRowView{ContainerInfo: c, RowID: "container-" + c.ID, Href: "/containers/" + c.ID, Base: "/web/containers/" + c.ID}
	if c.State == "running" {
		stop := rowAction{Label: "Stop", Verb: "stop"}
		if c.Stack != "" {
			stop = rowAction{Label: "Emergency stop", Verb: "stop", Emergency: true}
		}
		row.Actions = []rowAction{stop, {Label: "Restart", Verb: "restart"}}
	} else {
		row.Actions = []rowAction{{Label: "Start", Verb: "start"}}
	}
	return row
}

// localGroup reads this host's engine as the list always has.
func (h *Handler) localGroup(ctx context.Context) hostGroup {
	g := hostGroup{ID: localGroupID, Name: "This host", Local: true, Count: "—"}
	if h.agent == nil {
		g.State = groupUnavailable
		return g
	}
	rows, err := h.agent.Engine().ListContainers(ctx)
	if err != nil {
		g.State, g.Message = groupFailed, "This host's engine could not be read."
		return g
	}
	engine.AttachRestartCounts(ctx, h.agent.Engine(), rows)
	g.State = groupRows
	for _, c := range problemsFirst(rows) {
		g.Rows = append(g.Rows, localRow(c))
	}
	g.Count = fmt.Sprint(len(g.Rows))
	g.ReadAt, g.HasReadAt = hostStampOf(time.Now())
	return g
}
