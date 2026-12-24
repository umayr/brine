package web

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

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
	groupRefused      = "refused"
	groupUnavailable  = "unavailable" // the engine is not answering, or has no identity
	groupTimeout      = "timeout"
	groupStale        = "stale" // a later read failed after rows were shown
	groupChanged      = "changed"
	groupFailed       = "failed" // the host answered with something other than rows
)

// Fixed texts, shown as they are.
const (
	textManaged = "Managed by Dill. Brine starts and restarts it through the agent only for a stack it deploys to this host."
	textSelf    = "This is the host's Brine agent; it can't stop or restart itself."
	textUnknown = "Access unknown"
)

// hostEngines maps a host to its container engine, remembers what it last
// read, and builds the group each host shows.
type hostEngines struct {
	dir     hosts.Directory
	now     func() time.Time
	timeout time.Duration
	open    func(id string) engine.Engine
	// serviceOK says whether a managed container's start and restart may go
	// through its host's agent. Nil, or no, leaves them with Dill.
	serviceOK func(hosts.Host, *engine.ContainerInfo) bool

	mu     sync.Mutex
	last   map[string]*hostRead   // by host and kind
	failed map[string]readFailure // by host and kind: the newest read, when it failed
	known  map[string]string      // the engine ID last seen for a host
	flight map[string]*readCall   // by host and kind
}

// What a host can be asked to list. Each is read on its own, once at a time.
const (
	kindContainers = "containers"
	kindImages     = "images"
	kindResources  = "resources"
)

var inventoryKinds = []string{kindContainers, kindImages, kindResources}

// kindNoun is what a kind is called where it is said that it can't be read.
var kindNoun = map[string]string{kindContainers: "Containers", kindImages: "Images", kindResources: "Networks & volumes"}

func flightKey(id, kind string) string { return id + "/" + kind }

// hostRead is the last read that worked, by Brine's clock.
type hostRead struct {
	val     any
	at      time.Time
	changes uint64
	// engine is the host's engine ID when the read began, if Brine knew it.
	engine string
}

// readFailure is a read that failed after the last that worked, if any.
type readFailure struct {
	at    time.Time
	state string // groupTimeout, groupUnavailable or groupFailed
}

type readCall struct {
	done chan struct{}
	// changes is engine.Changes() as the read began.
	changes uint64
	val     any
	err     error
}

// imagesRead is what an image read gives: the images, and whether the
// containers that use them could be read too.
type imagesRead struct {
	images     []engine.ImageInfo
	containers []engine.ContainerInfo
	usedByDown bool
}

// recentRead is how fresh a list of containers must be to be used again by the
// read that needs it for something else, instead of asking the host twice.
const recentRead = 2 * time.Second

var errUnreadable = errors.New("the host did not give this inventory")

func newHostEngines(dir hosts.Directory) *hostEngines {
	return &hostEngines{
		dir: dir, now: time.Now, timeout: hostReadTimeout,
		open:   func(id string) engine.Engine { return hostengine.New(dir, id) },
		last:   map[string]*hostRead{},
		failed: map[string]readFailure{},
		known:  map[string]string{},
		flight: map[string]*readCall{},
	}
}

// Engine is the host's engine.
func (e *hostEngines) Engine(id string) engine.Engine { return e.open(id) }

// failing is whether the newest read of the host's containers failed.
func (e *hostEngines) failing(id string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, failed := e.failed[flightKey(id, kindContainers)]
	return failed
}

// read lists one kind of a host's inventory, once at a time for each host and
// kind. A read that arrives while another is running shares its answer. The
// read ends after the timeout whatever the caller does.
func (e *hostEngines) read(ctx context.Context, id, kind string) (any, error) {
	return e.readWithin(ctx, id, kind, 0)
}

// readWithin is read, except that a result newer than age is used as it is,
// unless a read since has failed or it is not of the engine the host has now,
// both known. The check for one and for a read in flight are made together,
// so a read that ends in between cannot cause a second one.
func (e *hostEngines) readWithin(ctx context.Context, id, kind string, age time.Duration) (any, error) {
	key := flightKey(id, kind)
	engineID := e.engineOf(id)
	// Pages that ask at about the same time share one read of a host that
	// answers.
	if age == 0 && engine.IsSharedRead(ctx) && e.connected(id) {
		age = engine.SharedFor
	}
	current := engine.Changes()
	e.mu.Lock()
	_, failedSince := e.failed[key]
	if last := e.last[key]; age > 0 && last != nil && !failedSince && last.changes == current && e.now().Sub(last.at) < age && last.engine != "" && last.engine == engineID {
		val := last.val
		e.mu.Unlock()
		return val, nil
	}
	call, running := e.flight[key]
	// A read that began before a change does not answer for after it.
	if !running || call.changes != current {
		call = &readCall{done: make(chan struct{}), changes: current}
		e.flight[key] = call
		go e.run(id, kind, call)
	}
	e.mu.Unlock()
	select {
	case <-call.done:
		return call.val, call.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (e *hostEngines) run(id, kind string, call *readCall) {
	ctx, cancel := context.WithTimeout(context.Background(), e.timeout)
	defer cancel()
	engineID := e.engineOf(id)
	val, err := e.fetch(ctx, id, kind)
	err = readFailed(ctx, err)
	paired := e.paired(id)
	e.mu.Lock()
	key := flightKey(id, kind)
	if !paired || e.flight[key] != call {
		// Revoked or overtaken while it was read: nothing of it is kept.
	} else if err == nil {
		e.last[key] = &hostRead{val: val, at: e.now(), engine: engineID, changes: call.changes}
		delete(e.failed, key)
	} else {
		e.failed[key] = readFailure{at: e.now(), state: readState(err)}
	}
	if e.flight[key] == call {
		delete(e.flight, key)
	}
	e.mu.Unlock()
	call.val, call.err = val, err
	close(call.done)
}

func (e *hostEngines) connected(id string) bool {
	if e.dir == nil {
		return false
	}
	host, ok := e.dir.Get(id)
	return ok && host.Connected
}

// paired is whether the directory still has the host.
func (e *hostEngines) paired(id string) bool {
	if e.dir == nil {
		return true
	}
	_, ok := e.dir.Get(id)
	return ok
}

// engineOf is the engine ID the directory has for a host now, or empty.
func (e *hostEngines) engineOf(id string) string {
	if e.dir == nil {
		return ""
	}
	host, ok := e.dir.Get(id)
	if !ok {
		return ""
	}
	return host.Description.GetEngine().GetId()
}

// readState is the group state a failed read gives.
func readState(err error) string {
	switch {
	case isReadTimeout(err):
		return groupTimeout
	case agentapi.ReasonOf(err) == agentapi.ReasonEngineUnavailable:
		return groupUnavailable
	}
	return groupFailed
}

// attentionHostFresh is how old a read of a host's containers may be for the
// attention queue to use it. An older one is no read at all.
const attentionHostFresh = 10 * time.Minute

// hostContainers is what Brine last learned of a host's containers, without
// asking the host anything.
type hostContainers struct {
	Rows []engine.ContainerInfo
	At   time.Time // when Rows were read
	// Read is set when Rows are a read of the host's current engine newer
	// than attentionHostFresh.
	Read bool
	// Failed is set when the newest read, newer than attentionHostFresh,
	// failed: groupTimeout, groupUnavailable or groupFailed. Rows are then not
	// current and are left out.
	Failed   string
	FailedAt time.Time
}

// lastContainers is the host's newest container read, by a page or by the
// background watcher. It never asks the host.
func (e *hostEngines) lastContainers(host hosts.Host) hostContainers {
	key := flightKey(host.ID, kindContainers)
	engineID := host.Description.GetEngine().GetId()
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.now()
	var out hostContainers
	if f, ok := e.failed[key]; ok && now.Sub(f.at) < attentionHostFresh {
		out.Failed, out.FailedAt = f.state, f.at
		return out
	}
	last := e.last[key]
	// The read must be of the engine the host has now. An engine not known
	// when it was read, or not known now, is not taken to be the same one.
	if last == nil || now.Sub(last.at) >= attentionHostFresh || last.engine == "" || engineID == "" || last.engine != engineID {
		return out
	}
	out.Rows, out.At, out.Read = last.val.([]engine.ContainerInfo), last.at, true
	return out
}

// lastKnown is the newest read of the containers of the engine the host last
// reported, however old, for a page to show as last reported.
func (e *hostEngines) lastKnown(host hosts.Host) ([]engine.ContainerInfo, time.Time, bool) {
	engineID := host.Description.GetEngine().GetId()
	e.mu.Lock()
	defer e.mu.Unlock()
	last := e.last[flightKey(host.ID, kindContainers)]
	if last == nil || engineID == "" || last.engine != engineID {
		return nil, time.Time{}, false
	}
	return last.val.([]engine.ContainerInfo), last.at, true
}

// containersReadAt is when the host's containers were last read, or zero.
func (e *hostEngines) containersReadAt(id string) time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	if last := e.last[flightKey(id, kindContainers)]; last != nil {
		return last.at
	}
	return time.Time{}
}

// forget drops what Brine read of a host, once it is revoked.
func (e *hostEngines) forget(id string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, k := range inventoryKinds {
		delete(e.last, flightKey(id, k))
		delete(e.failed, flightKey(id, k))
	}
	delete(e.known, id)
}

func (e *hostEngines) fetch(ctx context.Context, id, kind string) (any, error) {
	eng := e.open(id)
	switch kind {
	case kindImages:
		images, err := eng.ListImages(ctx)
		if err != nil {
			return nil, err
		}
		out := imagesRead{images: images}
		// Who uses an image is the containers' list, shared with that page's reads.
		if rows, err := e.readWithin(ctx, id, kindContainers, recentRead); err == nil {
			out.containers = rows.([]engine.ContainerInfo)
		} else {
			out.usedByDown = true
		}
		return out, nil
	case kindResources:
		if !engine.Offers[engine.ResourceInventoryReader](eng) {
			return nil, errUnreadable
		}
		inv := eng.(engine.ResourceInventoryReader).ReadResourceInventory(ctx)
		if inv.Networks == nil && inv.Volumes == nil {
			// Neither list came, so this is a failed read, not an empty one.
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, errUnreadable
		}
		return inv, nil
	}
	return eng.ListContainers(ctx)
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

// allowedActions are the buttons an account may press: none for a viewer, and
// no emergency stop for a deployer.
func allowedActions(actions []rowAction, m may) []rowAction {
	if !m.CanRun() {
		return nil
	}
	return slices.DeleteFunc(actions, func(a rowAction) bool { return a.Emergency && !m.CanOwn() })
}

// limit takes from a group what the account may not do with it.
func (g *hostGroup) limit(m may) {
	g.Images.may = m
	for i := range g.Rows {
		g.Rows[i].Actions = allowedActions(g.Rows[i].Actions, m)
	}
}

// rowAction is one button of a row. A button that is off has no request.
type rowAction struct {
	Label, Verb string
	Emergency   bool
	Off         bool
	Why         string
	Icon        string
}

// hostGroup is what one host shows on the Containers, Images or Networks &
// volumes page.
type hostGroup struct {
	ID, Name   string
	Local      bool
	Kind       string // containers, images or resources
	Noun       string // what the page lists: "Containers"
	State      string
	Rows       []groupRowView
	Images     imageRowsData // the images page's rows
	Resources  engine.ResourceInventory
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

// Label is what the group lists, for its messages.
func (g hostGroup) Label() string {
	if g.Noun == "" {
		return kindNoun[kindContainers]
	}
	return g.Noun
}

// URL is where the group reads itself.
func (g hostGroup) URL() string {
	u := "/web/host-groups/" + g.ID
	if g.Kind != "" && g.Kind != kindContainers {
		u += "?kind=" + g.Kind
	}
	return u
}

// skeleton is a group before its first read.
func (e *hostEngines) skeleton(host hosts.Host, kind string) hostGroup {
	return hostGroup{ID: host.ID, Name: host.Name, Kind: kind, Noun: kindNoun[kind], State: groupLoading, Count: "—", Poll: true, Timeout: int(e.timeout / time.Second)}
}

func localSkeleton(kind, name string) hostGroup {
	return hostGroup{ID: localGroupID, Name: name, Kind: kind, Noun: kindNoun[kind], Local: true, State: groupLoading, Count: "—", Poll: true}
}

// groupOf reads one kind of a paired host's inventory and says what to show.
func (e *hostEngines) groupOf(ctx context.Context, host hosts.Host, kind string) hostGroup {
	g := hostGroup{ID: host.ID, Name: host.Name, Kind: kind, Noun: kindNoun[kind], Count: "—", Timeout: int(e.timeout / time.Second)}
	g.LastSeen, g.HasSeen = hostStampOf(host.LastSeen)
	access := accessOf(host)
	g.ReadOnly = access.ReadOnly
	why := changeRefusal(host)
	if host.Refused != "" {
		g.State, g.Message = groupRefused, host.Refused
		return g
	}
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
		for _, k := range inventoryKinds {
			delete(e.last, flightKey(host.ID, k))
		}
	}
	e.mu.Unlock()
	if changed {
		g.State, g.Reload = groupChanged, true
		return g
	}

	val, err := e.read(ctx, host.ID, kind)
	if err != nil {
		e.mu.Lock()
		last := e.last[flightKey(host.ID, kind)]
		e.mu.Unlock()
		if last != nil {
			g.State = groupStale
			e.fill(&g, host, last.val, why)
			g.ReadAt, g.HasReadAt = hostStampOf(last.at)
			g.StaleSince = last.at.Local().Format("15:04")
			return g
		}
		g.State = readState(err)
		if g.State == groupFailed && !errors.Is(err, errUnreadable) {
			g.Message = err.Error() // fixed words, never the agent's own text
		}
		return g
	}
	g.State = groupRows
	e.fill(&g, host, val, why)
	g.ReadAt, g.HasReadAt = hostStampOf(e.now())
	return g
}

// fill puts what was read into the group.
func (e *hostEngines) fill(g *hostGroup, host hosts.Host, val any, why string) {
	switch v := val.(type) {
	case []engine.ContainerInfo:
		g.Rows = e.rows(host, problemsFirst(v), why)
		g.Count = fmt.Sprint(len(g.Rows))
	case imagesRead:
		g.Images = imageRowsData{Images: imageUsers(v.images, v.containers), UsedByUnavailable: v.usedByDown, Host: host.ID, HostName: host.Name, Remote: true, Why: why}
		g.Count = fmt.Sprint(len(v.images))
	case engine.ResourceInventory:
		g.Resources = v
		g.Count = resourceCount(v)
	}
}

// resourceCount is networks and volumes together, or unknown when either list
// could not be read.
func resourceCount(inv engine.ResourceInventory) string {
	if inv.Networks == nil || inv.Volumes == nil {
		return "—"
	}
	return fmt.Sprint(len(inv.Networks) + len(inv.Volumes))
}

// rows turns a host's containers into what a group shows.
func (e *hostEngines) rows(host hosts.Host, list []engine.ContainerInfo, why string) []groupRowView {
	if list == nil {
		return nil
	}
	out := make([]groupRowView, 0, len(list))
	for _, c := range list {
		out = append(out, remoteRow(host, c, why, e.serviceOK != nil && e.serviceOK(host, &c)))
	}
	return out
}

// service is whether a managed container's start and restart go through the
// agent; its stop stays the emergency one, as for a container on this machine.
func remoteRow(host hosts.Host, c engine.ContainerInfo, why string, service bool) groupRowView {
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
	if c.State == "running" || c.State == "restarting" {
		switch {
		case managed:
			add(rowAction{Label: "Emergency stop", Verb: "stop", Emergency: true})
			if service {
				add(rowAction{Label: "Restart", Verb: "restart"})
			} else {
				add(off("Restart", "restart", textManaged))
			}
		default:
			add(rowAction{Label: "Stop", Verb: "stop"})
			add(rowAction{Label: "Restart", Verb: "restart"})
		}
	} else if managed && !service {
		add(off("Start", "start", textManaged))
	} else {
		add(rowAction{Label: "Start", Verb: "start"})
	}
	// The agent refuses both for itself, so neither is offered.
	for i, a := range row.Actions {
		if c.Self && a.Verb != "start" {
			row.Actions[i] = off(a.Label, a.Verb, textSelf)
		}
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
	if c.State == "running" || c.State == "restarting" {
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

// localGroupOf reads this host's engine for one kind of inventory.
func (h *Handler) localGroupOf(ctx context.Context, kind string) hostGroup {
	g := hostGroup{ID: localGroupID, Name: h.machineName(ctx), Local: true, Kind: kind, Noun: kindNoun[kind], Count: "—"}
	if h.agent == nil {
		g.State = groupUnavailable
		return g
	}
	eng := h.agent.Engine()
	switch kind {
	case kindImages:
		images, err := eng.ListImages(ctx)
		if err != nil {
			g.State, g.Message = groupFailed, "The engine of "+g.Name+" could not be read."
			return g
		}
		containers, cerr := eng.ListContainers(ctx)
		g.Images = imageRowsData{Images: imageUsers(images, containers), UsedByUnavailable: cerr != nil}
		g.Count = fmt.Sprint(len(images))
	case kindResources:
		if !engine.Offers[engine.ResourceInventoryReader](eng) {
			g.State, g.Message = groupFailed, "The engine of "+g.Name+" does not report networks and volumes."
			return g
		}
		inv := eng.(engine.ResourceInventoryReader).ReadResourceInventory(ctx)
		if inv.Networks == nil && inv.Volumes == nil {
			g.State, g.Message = groupFailed, "The engine of "+g.Name+" could not be read."
			return g
		}
		g.Resources, g.Count = inv, resourceCount(inv)
	default:
		rows, err := eng.ListContainers(ctx)
		if err != nil {
			g.State, g.Message = groupFailed, "The engine of "+g.Name+" could not be read."
			return g
		}
		engine.AttachRestartCounts(ctx, eng, rows)
		for _, c := range problemsFirst(rows) {
			g.Rows = append(g.Rows, localRow(c))
		}
		g.Count = fmt.Sprint(len(g.Rows))
	}
	g.State = groupRows
	g.ReadAt, g.HasReadAt = hostStampOf(time.Now())
	return g
}
