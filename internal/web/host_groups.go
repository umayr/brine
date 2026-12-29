package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/hosts"
)

// localGroupID names this host's group. A paired host's ID is hex, so it cannot
// collide.
const localGroupID = "local"

// Group states. Each is a different situation and is shown as its own thing.
const (
	groupRows         = "rows"
	groupLoading      = "loading"
	groupDisconnected = "disconnected"
	groupRefused      = "refused"
	groupUnavailable  = string(fleet.EngineDown) // or the engine has no identity
	groupTimeout      = string(fleet.TimedOut)
	groupStale        = "stale" // a later read failed after rows were shown
	groupChanged      = "changed"
	groupFailed       = string(fleet.ReadFailed) // the host answered with something other than rows
)

// Fixed texts, shown as they are.
const (
	textManaged = "Managed by Dill. Brine starts and restarts it through the agent only for a stack it deploys to this host."
	textSelf    = "This is the host's Brine agent; it can't stop or restart itself."
	textUnknown = "Access unknown"
)

// What a host can be asked to list, as ?kind= names it.
const (
	kindContainers = fleet.KindContainers
	kindImages     = fleet.KindImages
	kindResources  = fleet.KindResources
)

// kindNoun is what a kind is called where it is said that it was not read.
var kindNoun = map[string]string{kindContainers: "Containers", kindImages: "Images", listNetworks: "Networks", listVolumes: "Volumes"}

// allowedActions are the buttons an account may press: none for a viewer, and
// no emergency stop for a deployer.
func allowedActions(actions []rowAction, m may) []rowAction {
	if !m.CanRun() {
		return nil
	}
	return slices.DeleteFunc(actions, func(a rowAction) bool { return a.Emergency && !m.CanOwn() })
}

// limit takes from a group what the account may not do with it.
func (g *hostGroup) limit(m may) { g.Images.may = m }

// rowAction is one button of a container's page. A button that is off has no
// request.
type rowAction struct {
	Label, Verb string
	Emergency   bool
	Off         bool
	Why         string
	Icon        string
}

// hostGroup is what one host shows on the Containers, Images, Networks or
// Volumes page.
type hostGroup struct {
	ID, Name string
	Local    bool
	Kind     string // containers, images or resources
	List     string // of the resources, listNetworks or listVolumes
	State    string
	// Containers is the containers page's read, and Tree the same by stack.
	Containers []engine.ContainerInfo
	Tree       ctrTree
	Images     imageRowsData // the images page's rows
	Resources  engine.ResourceInventory
	Net        *networkList
	Count      string // "—" when the host cannot be counted
	StaleSince string
	LastSeen   hostStamp
	HasSeen    bool
	Message    string
	Poll       bool // the first read has not been asked for yet
	Reload     bool // ask again at once, as the engine changed
	Href       string
	Timeout    int
}

// groupNews is why a group is not what its host has now: a few words, and the
// reason that opens behind them.
type groupNews struct {
	Level, Text, Why string
	// Seen adds when the host was last seen, Retry and Open what helps.
	Seen, Retry, Open bool
}

// News is nil for a group that was read just now, or is being read.
func (g hostGroup) News() *groupNews {
	what := cmp.Or(kindNoun[cmp.Or(g.List, g.Kind)], kindNoun[kindContainers])
	switch g.State {
	case groupRefused:
		return &groupNews{Level: levelWrong, Text: "Refused", Why: g.Message, Open: true}
	case groupDisconnected:
		return &groupNews{Level: levelUnknown, Text: "Not connected", Why: cmp.Or(g.Message, what+" cannot be read until it connects."), Seen: g.HasSeen, Open: true}
	case groupUnavailable:
		return &groupNews{Level: levelWrong, Text: "Engine unavailable", Why: "The agent is connected, but its container engine does not answer.", Retry: true}
	case groupTimeout:
		return &groupNews{Level: levelUnknown, Text: "No answer", Why: fmt.Sprintf("Nothing came back in %d s.", g.Timeout), Retry: true}
	case groupChanged:
		return &groupNews{Level: levelRunning, Text: "Engine changed, reading again"}
	case groupFailed:
		return &groupNews{Level: levelUnknown, Text: what + " not readable", Why: g.Message, Retry: true}
	case groupStale:
		return &groupNews{Level: levelUnknown, Text: "Not refreshed since " + g.StaleSince, Why: g.Name + " did not answer the last read, so this may be out of date.", Retry: true}
	}
	return nil
}

// URL is where the group reads itself.
func (g hostGroup) URL() string {
	u := "/web/host-groups/" + g.ID
	if g.Kind != "" && g.Kind != kindContainers {
		u += "?kind=" + g.Kind
	}
	if g.List != "" {
		u += "&list=" + g.List
	}
	return u
}

// skeleton is a group before its first read.
func (a *hostsAccess) skeleton(host hosts.Host, kind string) hostGroup {
	return hostGroup{ID: host.ID, Name: host.Name, Kind: kind, State: groupLoading, Count: "—", Poll: true, Timeout: int(a.engines.Timeout / time.Second)}
}

func localSkeleton(kind, name string) hostGroup {
	return hostGroup{ID: localGroupID, Name: name, Kind: kind, Local: true, State: groupLoading, Count: "—", Poll: true}
}

// groupOf reads one kind of a paired host's inventory and says what to show.
func (a *hostsAccess) groupOf(ctx context.Context, host hosts.Host, kind string) hostGroup {
	g := hostGroup{ID: host.ID, Name: host.Name, Kind: kind, Count: "—", Timeout: int(a.engines.Timeout / time.Second)}
	g.LastSeen, g.HasSeen = hostStampOf(host.LastSeen)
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

	if a.engines.NoteEngine(host.ID, engineID) {
		g.State, g.Reload = groupChanged, true
		return g
	}

	val, err := a.engines.Read(ctx, host.ID, kind)
	if err != nil {
		if last, at, ok := a.engines.Kept(host.ID, kind); ok {
			g.State = groupStale
			g.fill(host, last, why)
			g.Images.Why, g.Images.Stale = "These may be out of date.", true
			g.StaleSince = at.Local().Format("15:04")
			return g
		}
		g.State = string(fleet.FailureOf(err))
		if g.State == groupFailed && !errors.Is(err, fleet.ErrUnreadable) {
			g.Message = err.Error() // fixed words, never the agent's own text
		}
		return g
	}
	g.State = groupRows
	g.fill(host, val, why)
	return g
}

// fill puts what was read into the group.
func (g *hostGroup) fill(host hosts.Host, val any, why string) {
	switch v := val.(type) {
	case []engine.ContainerInfo:
		g.Containers = v
		g.Count = fmt.Sprint(len(v))
	case fleet.ImagesRead:
		rows, unsure := imageUsers(v.Images, v.Containers)
		g.Images = imageRowsData{Images: rows, UsedByUnavailable: unsure || v.UsedByDown, Host: host.ID, HostName: host.Name, Remote: true, Why: why}
		g.Count = fmt.Sprint(len(v.Images))
	case engine.ResourceInventory:
		g.Resources = v
	}
}

// resourceCount is how many the list holds, or unknown when it could not be
// read.
func resourceCount(inv engine.ResourceInventory, list string) string {
	switch {
	case list == listNetworks && inv.Networks != nil:
		return fmt.Sprint(len(inv.Networks))
	case list == listVolumes && inv.Volumes != nil:
		return fmt.Sprint(len(inv.Volumes))
	}
	return "—"
}

// localGroupOf reads this host's engine for one kind of inventory.
func (h *containerPages) localGroupOf(ctx context.Context, kind string) hostGroup {
	g := hostGroup{ID: localGroupID, Name: h.machineName(ctx), Local: true, Kind: kind, Count: "—"}
	eng := h.Agent.Engine()
	switch kind {
	case kindImages:
		images, err := eng.ListImages(ctx)
		if err != nil {
			g.State, g.Message = groupFailed, "The engine of "+g.Name+" could not be read."
			return g
		}
		containers, cerr := eng.ListContainers(ctx)
		rows, unsure := imageUsers(images, containers)
		g.Images = imageRowsData{Images: rows, HostName: g.Name, UsedByUnavailable: unsure || cerr != nil}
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
		g.Resources = inv
	default:
		rows, err := eng.ListContainers(ctx)
		if err != nil {
			g.State, g.Message = groupFailed, "The engine of "+g.Name+" could not be read."
			return g
		}
		engine.AttachRestartCounts(ctx, eng, rows)
		g.Containers, g.Count = rows, fmt.Sprint(len(rows))
	}
	g.State = groupRows
	return g
}
