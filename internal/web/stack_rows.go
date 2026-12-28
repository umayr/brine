package web

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/store"
)

// The levels of a stack row, worst first.
const (
	levelWrong   = "wrong"
	levelUnknown = "unknown"
	levelWaiting = "waiting"
	// levelReading is a host that has not answered yet.
	levelReading = "reading"
	// levelRunning is something under way, with nothing wrong.
	levelRunning = "running"
	levelOff     = "off"
	levelOK      = "ok"
)

var levelRank = map[string]int{levelWrong: 0, levelUnknown: 1, levelReading: 1, levelWaiting: 2, levelRunning: 2, levelOff: 3, levelOK: 4}

// stackPip is one container of a stack: run, warn, err, stop, unknown or stale
// (last reported by a host that does not answer).
type stackPip struct{ State, Label, Name string }

// lastDeploy is the newest deploy of a stack: who sent it and when.
type lastDeploy struct {
	Who, Outcome string
	At           time.Time
}

// stackFacts is what a list says of one stack. Nothing in it is a guess: what
// was not read is unknown, never fine.
type stackFacts struct {
	Level string
	// Words says the worst thing in a few words, empty for a stack that is fine.
	Words string
	Pips  []stackPip
	// HostID is "local" for Brine's own machine, HostName what the pages call
	// it, and Here whether it is the machine Brine runs on.
	HostID, HostName string
	Here             bool
	Address          stackAddress
	// Search is the names of the services, which find the stack.
	Search []string
	// Version is the main image's tag and Image its reference as reported.
	Version, Image string
	// Deployed is nil for a stack with no deploy record, and for a reader who
	// is not given deploy history.
	Deployed *lastDeploy
	// Recorded is whether the deploy records were read for this reader, so that
	// no Deployed means never deployed.
	Recorded bool
	// NotDeployed is set for a stack that never had a deploy and has no
	// containers.
	NotDeployed bool
	// Undeployed is set when the saved source is not what was deployed last.
	Undeployed bool
	// SourceUnknown is set when the saved source cannot be compared with it.
	SourceUnknown bool
	// ReadAt is when the containers were read, set only when they are the last
	// ones a silent host reported.
	ReadAt time.Time
	// Reading is set when the stack's host has not answered yet.
	Reading bool
}

// stackRow is one stack of a list.
type stackRow struct {
	*store.Stack
	// At is the stack's "host/name".
	At string
	StackSummary
	stackFacts
	// AutoDeploys is set when Git auto-deploy runs for the stack, and
	// AutoStatus is its last pass.
	AutoDeploys bool
	AutoStatus  *autoStatus
	// Updates counts the services with a newer image, PinOutdated those
	// whose tag moved past the pinned digest.
	Updates, PinOutdated int
	// EditHref is where an owner changes a recipe that holds a newer image,
	// or "" where Brine does not edit it.
	EditHref string
}

// hostReading is one host's containers by stack, or what is left of them when
// it cannot be read.
type hostReading struct {
	by    map[string][]engine.ContainerInfo
	known bool
	// stale is the last read of a host that cannot be read now, and staleAt
	// when it was made.
	stale   map[string][]engine.ContainerInfo
	staleAt time.Time
	// words say why it cannot be read.
	words string
	// reading is set when the host has not answered yet.
	reading bool
}

func byStack(list []engine.ContainerInfo) map[string][]engine.ContainerInfo {
	out := map[string][]engine.ContainerInfo{}
	for _, c := range list {
		out[c.Stack] = append(out[c.Stack], c)
	}
	return out
}

// stackRows is everything a list needs of these stacks, from one read of each
// host they are on and none per stack. available is whether the local engine
// was read.
// read holds hosts already read for this request, and may be nil.
func (h *stackPages) stackRows(r *http.Request, stacks []*store.Stack, read map[string]hostReading) (rows []stackRow, available bool) {
	ctx := r.Context()
	local := hostReading{words: "not read"}
	if on, done := read[hostdeploy.LocalHost]; done {
		local = on
	} else if len(stacks) > 0 {
		if observed, err := h.Agent.Engine().ListContainers(ctx); err == nil {
			local = hostReading{known: true, by: byStack(observed)}
		}
	}
	names := h.hostNames(ctx)
	if read == nil {
		read = map[string]hostReading{}
	}
	// Deploy history is for a signed-in browser, as on the stack's page.
	history := auth.CookieAuthenticated(r)
	for _, stack := range stacks {
		on, id := local, hostdeploy.LocalHost
		if stack.Host != "" {
			id = stack.Host
			cached, done := read[id]
			if !done {
				cached = h.readHost(ctx, id, 0)
				read[id] = cached
			}
			on = cached
		}
		rows = append(rows, h.stackRowOf(stack, on, id, names[id], history))
	}
	return rows, local.known
}

// stackRowOf is one stack's row from one reading of the host it is on.
func (h *stackPages) stackRowOf(stack *store.Stack, on hostReading, id, hostName string, history bool) stackRow {
	containers, stale := h.Deploys.Marked(stack, on.by[stack.Name]), false
	row := stackRow{Stack: stack, At: h.at(stack), AutoDeploys: h.Deploys.AutoDeploys(stack), AutoStatus: h.autoStatusOf(stack),
		StackSummary: summarizeStack(stack.Name, containers, on.known)}
	row.Updates, row.PinOutdated = h.updates.updateCounts(stack)
	row.HostID, row.HostName, row.Here = id, cmp.Or(hostName, "its removed host"), stack.Host == "" && h.machineIsHere()

	if !on.known {
		containers, stale, row.ReadAt = h.Deploys.Marked(stack, on.stale[stack.Name]), true, on.staleAt
	}
	var said []saying
	row.Reading = on.reading
	switch {
	case on.reading:
		said = append(said, saying{levelReading, on.words})
	case !on.known:
		said = append(said, saying{levelUnknown, on.words})
	}
	containers = h.namedImages(stack.Host, deploys.ServiceContainers(stack.Name, containers))
	row.Pips, said = pipsOf(stack.Name, containers, stale, said)
	var running []saying
	if on.known {
		running = runningSayings(containers)
	}
	row.Address = addressOf(stack.Name, containers)
	row.Search = serviceNames(stack.Name, containers)
	if main, ok := mainContainer(containers); ok {
		row.Version, row.Image = versionOf(containers, main), main.Image
	}
	if history {
		row.Deployed, row.Recorded, said = h.deployFacts(stack, row.HostName, said)
		if row.Undeployed = h.Deploys.Undeployed(stack); row.Undeployed {
			said = append(said, saying{levelWaiting, "changes not deployed"})
		} else if row.SourceUnknown = h.Deploys.SourceUnknown(stack); row.SourceUnknown {
			said = append(said, saying{levelUnknown, "source cannot be read"})
		}
	}
	// Nothing running and nothing ever sent: there is nothing to miss.
	if on.known && len(containers) == 0 && row.Recorded && row.Deployed == nil {
		row.NotDeployed, running = true, []saying{{levelOff, "not deployed"}}
	}
	said = append(said, running...)
	switch m, err := h.moves.moveOf(stack); {
	case err != nil:
		said = append(said, saying{levelUnknown, "its move cannot be read"})
	case m != nil && m.Waits():
		said = append(said, saying{levelWrong, "move waits for you"})
	case m != nil && m.Active():
		said = append(said, saying{levelWaiting, "moving to " + m.To.Name})
	}
	if words := updateWords(row.Updates, row.PinOutdated); words != "" {
		said = append(said, saying{levelWaiting, words})
	}
	if row.PinOutdated > 0 && !h.readOnly(stack) {
		row.EditHref = stackHref(row.At) + "/edit"
	}
	// Only a stack that needs a second person has plans that wait, and asking
	// reads its setting and records again.
	if a := stack.Approval; a != nil && a.Required && h.deploys.waitingOf(stack.ID) != nil {
		said = append(said, saying{levelWaiting, "waits for approval"})
	}
	if s := row.AutoStatus; s != nil && row.AutoDeploys && s.State != "succeeded" {
		level := levelWaiting
		switch s.State {
		case "failed", "refused":
			level = levelWrong
		case "unknown":
			level = levelUnknown
		}
		said = append(said, saying{level, "auto-deploy " + s.State})
	}
	if autoPaused(row) {
		said = append(said, saying{levelWaiting, "auto-deploy paused"})
	}
	row.Level, row.Words = verdict(said)
	return row
}

// readHost reads a paired host's containers once, sharing a read that is
// already running; a read newer than age is used as it is (0: always read). A host that cannot be read keeps its last read, marked as
// such.
func (h *stackPages) readHost(ctx context.Context, id string, age time.Duration) hostReading {
	out := hostReading{words: "not read"}
	if h.fleet == nil {
		if !h.Deploys.PairedOn() {
			return out
		}
		if by, err := h.Deploys.Containers(ctx, id); err == nil {
			return hostReading{known: true, by: by}
		}
		return out
	}
	host, paired := h.fleet.dir.Get(id)
	if !paired {
		out.words = "host removed"
		return out
	}
	v, err := h.fleet.engines.readWithin(ctx, id, kindContainers, age)
	if err == nil {
		return hostReading{known: true, by: byStack(v.([]engine.ContainerInfo))}
	}
	if out.reading = overdue(ctx, err); out.reading {
		out.words = "reading"
	} else {
		out.words = silentWords(host, time.Now())
	}
	if rows, at, ok := h.fleet.engines.lastKnown(host); ok {
		out.stale, out.staleAt = byStack(rows), at
	}
	return out
}

func silentWords(host hosts.Host, now time.Time) string {
	switch {
	case host.Refused != "":
		return "host refused"
	case host.Connected:
		return "not read"
	case host.LastSeen.IsZero():
		return "no answer"
	}
	return "no answer, " + shortAge(now.Sub(host.LastSeen))
}

// shortAge is "now", "14 min", "3 h" or "2 d".
func shortAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "under 1 min"
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d/time.Minute))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d h", int(d/time.Hour))
	}
	return fmt.Sprintf("%d d", int(d/(24*time.Hour)))
}

type saying struct{ level, words string }

// containerSays is deploys.ContainerSays with how bad it is, empty when nothing
// is wrong.
func containerSays(c engine.ContainerInfo) (state, level, words string) {
	state, words = deploys.ContainerSays(c)
	switch {
	case state == "unknown":
		level = levelUnknown
	case words != "":
		level = levelWrong
	}
	return state, level, words
}

// downWords are what is said of a container that does not run as it should.
var downWords = []string{"crashed", "killed", "restarting"}

// saidOfOne is what is wrong with one container, after its name.
var saidOfOne = map[string]string{
	"unhealthy": "is unhealthy", "restarting": "is restarting", "crashed": "crashed", "killed": "was killed", "waiting for storage": "waits for its storage", "not known": "state not known",
}

func saidRank(s saying) int {
	switch {
	case s.words == "crashed", s.words == "killed":
		return 0
	case s.level == levelWrong:
		return 1
	}
	return 2
}

// pipsOf is one pip per container, and what its containers have to say that is
// wrong or not known: one saying for all that is wrong, and one for all that is
// not known.
func pipsOf(stack string, containers []engine.ContainerInfo, stale bool, said []saying) ([]stackPip, []saying) {
	var pips []stackPip
	bad := map[string][]string{} // words to the services they are said of
	var order []saying
	for _, c := range containers {
		service := deploys.ServiceOf(c, stack)
		state, level, words := containerSays(c)
		label := service + " " + cmp.Or(words, map[string]string{"run": "running", "stop": "stopped"}[state])
		if stale {
			state, label = "stale", "last reported: "+label
		} else if level != "" {
			if _, seen := bad[words]; !seen {
				order = append(order, saying{level, words})
			}
			bad[words] = append(bad[words], service)
		}
		pips = append(pips, stackPip{State: state, Label: label, Name: service})
	}
	// What ended with an error is named before what still runs badly.
	slices.SortStableFunc(order, func(a, b saying) int { return saidRank(a) - saidRank(b) })
	if _, aside := bad["set aside"]; aside {
		order = slices.DeleteFunc(order, func(s saying) bool { return s.words == "set aside" })
		said = append(said, saying{levelWrong, "update interrupted"})
	}
	for _, level := range []string{levelWrong, levelUnknown} {
		of := slices.DeleteFunc(slices.Clone(order), func(s saying) bool { return s.level != level })
		n, down := 0, true
		for _, s := range of {
			n += len(bad[s.words])
			down = down && slices.Contains(downWords, s.words)
		}
		switch {
		case n == 0:
		case n == 1:
			said = append(said, saying{level, bad[of[0].words][0] + " " + saidOfOne[of[0].words]})
		case down:
			said = append(said, saying{level, fmt.Sprintf("%d down", n)})
		case len(of) == 1:
			said = append(said, saying{level, fmt.Sprintf("%d %s", n, of[0].words)})
		default:
			said = append(said, saying{level, fmt.Sprintf("%d failing", n)})
		}
	}
	return pips, said
}

// runningSayings says what is off: a stack with nothing running, or part of it.
func runningSayings(containers []engine.ContainerInfo) []saying {
	off := 0
	for _, c := range containers {
		if state, level, _ := containerSays(c); state == "stop" && level == "" {
			off++
		}
	}
	switch {
	case len(containers) == 0:
		return []saying{{levelOff, "not running"}}
	case off == len(containers):
		return []saying{{levelOff, "stopped"}}
	case off > 0:
		return []saying{{levelOff, fmt.Sprintf("%d stopped", off)}}
	}
	return nil
}

// changedStacks is the stacks whose last check found them changed outside Brine.
func (h *stackPages) changedStacks(stacks []*store.Stack) (out []string) {
	for _, st := range stacks {
		host, ok := h.Deploys.Host(st)
		if !ok {
			continue
		}
		read, err := h.Deploys.Facts(st, host)
		if v, seen := h.Deploys.LastDrift(st.ID, read.DriftKey); err == nil && seen && v.Running == "changed" {
			out = append(out, h.at(st))
		}
	}
	return out
}

// autoPaused is set when a stack asks for auto-deploy and none runs.
func autoPaused(row stackRow) bool { return row.Git != nil && row.Git.AutoDeploy && !row.AutoDeploys }

// What a stack's row and page say of a newer image. An update does not fetch
// the one of pin_outdated, so there the recipe has to change.
const (
	wordsUpdate = "image update waiting"
	wordsPinned = "newer image, held by the recipe"
)

// updateWords is which of them to say, or "".
func updateWords(available, pinned int) string {
	switch {
	case available > 0:
		return wordsUpdate
	case pinned > 0:
		return wordsPinned
	}
	return ""
}

// verdict is the worst level said and its words.
func verdict(said []saying) (level, words string) {
	if len(said) == 0 {
		return levelOK, ""
	}
	worst := slices.MinFunc(said, func(a, b saying) int { return levelRank[a.level] - levelRank[b.level] })
	return worst.level, worst.words
}

// deployFacts is the stack's last deploy, and what its records and last check
// have to say. Records that cannot be read say the state is not known.
func (h *stackPages) deployFacts(st *store.Stack, hostName string, said []saying) (last *lastDeploy, recorded bool, out []saying) {
	host, hosted := h.Deploys.Host(st)
	if !hosted {
		return nil, false, said
	}
	read, err := h.Deploys.Facts(st, host)
	if err != nil {
		return nil, false, append(said, saying{levelUnknown, "history not read"})
	}
	if r := read.Newest; r != nil {
		now := time.Now()
		if item, ok := deployAttention(stackDeploy{Stack: st.Name, HostName: hostName, Record: r}, now, h.Deploys.PendingAfter()); ok {
			level := map[string]string{attentionErr: levelWrong, attentionUnknown: levelUnknown}[item.Sev]
			said = append(said, saying{cmp.Or(level, levelWaiting), strings.ToLower(item.Kind[:1]) + item.Kind[1:]})
		} else if !r.Fenced && (r.Outcome == "" || r.Outcome == hostdeploy.OutcomeRunning) {
			said = append(said, saying{levelRunning, underWay(r)})
		}
	}
	if v, ok := h.Deploys.LastDrift(st.ID, read.DriftKey); ok && v.Running == "changed" {
		said = append(said, saying{levelWrong, "changed outside Brine"})
	}
	if r := read.Deploy; r != nil {
		last = &lastDeploy{Who: r.Actor, At: r.Sent(), Outcome: string(r.Outcome)}
	}
	return last, true, said
}
