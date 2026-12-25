package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/umayr/brine/internal/auth"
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
	levelOff     = "off"
	levelOK      = "ok"
)

var levelRank = map[string]int{levelWrong: 0, levelUnknown: 1, levelReading: 1, levelWaiting: 2, levelOff: 3, levelOK: 4}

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
	// Words says the worst thing in a few words, and More how many other things
	// there are to say. Words is empty for a stack that is fine.
	Words string
	More  int
	Pips  []stackPip
	// HostID is "local" for Brine's own machine, HostName what the pages call
	// it, and Here whether it is the machine Brine runs on.
	HostID, HostName string
	Here             bool
	Address          stackAddress
	// Version is the main image's tag and Image its reference as reported.
	Version, Image string
	// Deployed is nil for a stack with no deploy record, and for a reader who
	// is not given deploy history.
	Deployed *lastDeploy
	// Recorded is whether the deploy records were read for this reader, so that
	// no Deployed means never deployed. Running is the action under way.
	Recorded bool
	Running  string
	// NotDeployed is set for a stack that never had a deploy and has no
	// containers.
	NotDeployed bool
	// Undeployed is set when the saved source is not what was deployed last.
	Undeployed bool
	// ReadAt is when the containers were read, set only when they are the last
	// ones a silent host reported.
	ReadAt time.Time
	// Reading is set when the stack's host has not answered yet.
	Reading bool
}

// stackRow is one stack of a list.
type stackRow struct {
	*store.Stack
	StackSummary
	stackFacts
	// AutoDeploys is set when Git auto-deploy runs for the stack, and
	// AutoStatus is its last pass.
	AutoDeploys bool
	AutoStatus  *GitAutoDeployStatus
	// Updates counts the services with a newer image, PinOutdated those
	// whose tag moved past the pinned digest.
	Updates, PinOutdated int
	// Moving is set while the stack is being moved to another host.
	Moving bool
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
func (h *Handler) stackRows(r *http.Request, stacks []*store.Stack, read map[string]hostReading) (rows []stackRow, available bool) {
	ctx := r.Context()
	local := hostReading{words: "not read"}
	if on, done := read[hostdeploy.LocalHost]; done {
		local = on
	} else if h.agent != nil && len(stacks) > 0 {
		if observed, err := h.agent.Engine().ListContainers(ctx); err == nil {
			local = hostReading{known: true, by: byStack(observed)}
		}
	}
	names := h.hostNames(ctx)
	if read == nil {
		read = map[string]hostReading{}
	}
	// Deploy history is for a signed-in browser, as on the stack's page.
	history := auth.CookieAuthenticated(r) && h.hostDeploy != nil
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
func (h *Handler) stackRowOf(stack *store.Stack, on hostReading, id, hostName string, history bool) stackRow {
	row := stackRow{Stack: stack, AutoDeploys: h.deploys.AutoDeploys(stack), AutoStatus: h.gitAutoStatusFor(stack),
		StackSummary: summarizeStack(stack.Name, on.by[stack.Name], on.known)}
	row.Updates, row.PinOutdated = h.updateCounts(stack)
	row.HostID, row.HostName, row.Here = id, cmp.Or(hostName, "its removed host"), stack.Host == "" && h.machineIsHere()

	containers, stale := on.by[stack.Name], false
	if !on.known {
		containers, stale, row.ReadAt = on.stale[stack.Name], true, on.staleAt
	}
	var said []saying
	row.Reading = on.reading
	switch {
	case on.reading:
		said = append(said, saying{levelReading, on.words})
	case !on.known:
		said = append(said, saying{levelUnknown, on.words})
	}
	containers = h.namedImages(h.markWaiting(stack, serviceContainers(stack.Name, containers)))
	stopped := h.stoppedByBrine(stack)
	row.Pips, said = pipsOf(stack.Name, containers, stale, stopped, said)
	var running []saying
	if on.known {
		running = runningSayings(containers, stopped)
	}
	row.Address = addressOf(containers)
	if main, ok := mainContainer(containers); ok {
		row.Version, row.Image = imageTag(main.Image), main.Image
	}
	if history {
		row.Deployed, row.Recorded, row.Running, said = h.deployFacts(stack, row.HostName, said)
		if row.Undeployed = h.undeployed(stack); row.Undeployed {
			said = append(said, saying{levelWaiting, "not deployed"})
		}
	}
	// Nothing running and nothing ever sent: there is nothing to miss.
	if on.known && len(containers) == 0 && row.Recorded && row.Deployed == nil {
		row.NotDeployed, running = true, []saying{{levelOff, "not deployed"}}
	}
	said = append(said, running...)
	switch m, err := h.moveOf(stack); {
	case err != nil:
		row.Moving = true
		said = append(said, saying{levelUnknown, "its move cannot be read"})
	case m != nil && m.Waits():
		row.Moving = true
		said = append(said, saying{levelWrong, "move waits for you"})
	case m != nil && m.Active():
		row.Moving = true
		said = append(said, saying{levelWaiting, "moving to " + m.To.Name})
	}
	if row.Updates > 0 {
		said = append(said, saying{levelWaiting, "image update waiting"})
	}
	if row.PinOutdated > 0 {
		said = append(said, saying{levelWaiting, "pin outdated"})
	}
	if h.waitingOf(stack.Name) != nil {
		said = append(said, saying{levelWaiting, "waits for approval"})
	}
	if s := row.AutoStatus; s != nil && row.AutoDeploys && s.State != "succeeded" {
		level := levelWaiting
		switch s.State {
		case "failed":
			level = levelWrong
		case "unknown":
			level = levelUnknown
		}
		said = append(said, saying{level, "auto-deploy " + s.State})
	}
	if autoPaused(row) {
		said = append(said, saying{levelWaiting, "auto-deploy paused"})
	}
	row.Level, row.Words, row.More = verdict(said)
	return row
}

// readHost reads a paired host's containers once, sharing a read that is
// already running; a read newer than age is used as it is (0: always read). A host that cannot be read keeps its last read, marked as
// such.
func (h *Handler) readHost(ctx context.Context, id string, age time.Duration) hostReading {
	out := hostReading{words: "not read"}
	if h.hosts == nil {
		if !h.deploys.PairedOn() {
			return out
		}
		if by, err := h.hostContainers(ctx, id); err == nil {
			return hostReading{known: true, by: by}
		}
		return out
	}
	host, paired := h.hosts.dir.Get(id)
	if !paired {
		out.words = "host removed"
		return out
	}
	v, err := h.hosts.engines.readWithin(ctx, id, kindContainers, age)
	if err == nil {
		return hostReading{known: true, by: byStack(v.([]engine.ContainerInfo))}
	}
	if out.reading = overdue(ctx, err); out.reading {
		out.words = "reading"
	} else {
		out.words = silentWords(host, time.Now())
	}
	if rows, at, ok := h.hosts.engines.lastKnown(host); ok {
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

// serviceContainers are a stack's containers in a stable order, by service and
// name. A job's container that ended well is not one of the stack's services.
func serviceContainers(stack string, list []engine.ContainerInfo) []engine.ContainerInfo {
	out := slices.DeleteFunc(slices.Clone(list), func(c engine.ContainerInfo) bool {
		_, job := c.Labels["dill.job"]
		code, ok := exitCode(c.Status)
		return job && c.State == "exited" && ok && code == 0
	})
	slices.SortStableFunc(out, func(a, b engine.ContainerInfo) int {
		return cmp.Or(strings.Compare(serviceOf(a, stack), serviceOf(b, stack)), compareNames(a.Name, b.Name))
	})
	return out
}

// compareNames orders names as text, but a number at their end by its value, so
// that worker-2 comes before worker-10.
func compareNames(a, b string) int {
	const digits = "0123456789"
	textA, textB := strings.TrimRight(a, digits), strings.TrimRight(b, digits)
	if textA == textB {
		x, y := strings.TrimLeft(a[len(textA):], "0"), strings.TrimLeft(b[len(textB):], "0")
		if c := cmp.Or(len(x)-len(y), strings.Compare(x, y)); c != 0 {
			return c
		}
	}
	return strings.Compare(a, b)
}

type saying struct{ level, words string }

// containerSays is the one rule of what a container says of its stack. The
// stack's row, its alert, the headline and the header's count all read it.
// Level and words are empty when there is nothing wrong. stopped is set when
// Brine's records say the stack was stopped.
func containerSays(c engine.ContainerInfo, stopped bool) (state, level, words string) {
	cl := classifyContainer(c)
	// 143 is a container told to stop. 137 is also what a killed process
	// leaves, so it means stopped only when Brine did the stopping.
	if code := cl.ExitCode; cl.Class == "failed" && code != nil && (*code == 143 || *code == 137 && stopped) {
		return "stop", "", ""
	}
	switch cl.Class {
	case "running":
		return "run", "", ""
	case "unhealthy":
		return "warn", levelWrong, "unhealthy"
	case "restarting":
		return "warn", levelWrong, "restarting"
	case "failed":
		return "err", levelWrong, "crashed"
	case "waiting":
		return "warn", levelWrong, "waiting for storage"
	case "aside":
		return "stop", levelWrong, "set aside"
	case "stopped", "completed", "paused":
		return "stop", "", ""
	}
	return "unknown", levelUnknown, "not known"
}

// saidOfOne is what is wrong with one container, after its name.
var saidOfOne = map[string]string{
	"unhealthy": "is unhealthy", "restarting": "is restarting", "crashed": "crashed", "waiting for storage": "waits for its storage", "not known": "state not known",
}

func saidRank(s saying) int {
	switch {
	case s.words == "crashed":
		return 0
	case s.level == levelWrong:
		return 1
	}
	return 2
}

// AppContainer is what a container of a stack says for the alert of a broken
// app, by containerSays, so that it and Needs attention never disagree. A job's
// container and one an update set aside say nothing: ok is false.
func AppContainer(c engine.ContainerInfo, stack string, stopped bool) (service string, broken, unknown, running, ok bool) {
	if c.Labels["dill.job"] != "" || c.Labels["dill.job-name"] != "" || engine.SetAside(c) {
		return "", false, false, false, false
	}
	state, level, _ := containerSays(c, stopped)
	// A health check that has not answered yet says neither way.
	starting := c.HealthStatus != nil && *c.HealthStatus == "starting"
	return serviceOf(c, stack), level == levelWrong, level == levelUnknown || level == "" && starting, state == "run", true
}

// pipsOf is one pip per container, and what its containers have to say that is
// wrong or not known.
func pipsOf(stack string, containers []engine.ContainerInfo, stale, stopped bool, said []saying) ([]stackPip, []saying) {
	var pips []stackPip
	bad := map[string][]string{} // words to the services they are said of
	var order []saying
	for _, c := range containers {
		service := serviceOf(c, stack)
		state, level, words := containerSays(c, stopped)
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
	for _, s := range order {
		switch services := bad[s.words]; {
		case len(services) > 1:
			said = append(said, saying{s.level, fmt.Sprintf("%d %s", len(services), s.words)})
		case s.words == "set aside":
			said = append(said, saying{s.level, "update interrupted"})
		default:
			said = append(said, saying{s.level, services[0] + " " + saidOfOne[s.words]})
		}
	}
	return pips, said
}

// runningSayings says what is off: a stack with nothing running, or part of it.
func runningSayings(containers []engine.ContainerInfo, stopped bool) []saying {
	off := 0
	for _, c := range containers {
		if state, level, _ := containerSays(c, stopped); state == "stop" && level == "" {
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

// StoppedByBrine says whether Brine's records say the stack was stopped.
func (h *Handler) StoppedByBrine(st *store.Stack) bool {
	return h.hostDeploy != nil && h.stoppedByBrine(st)
}

// stoppedByBrine is set when the newest request on the stack's last deploy was
// a stop. Records that cannot be read say nothing.
func (h *Handler) stoppedByBrine(st *store.Stack) bool {
	host, ok := h.deploys.Host(st)
	if !ok {
		return false
	}
	read, err := h.readDeployFacts(st, host)
	return err == nil && read.stopped
}

// changedStacks is the stacks whose last check found them changed outside Brine.
func (h *Handler) changedStacks(stacks []*store.Stack) (out []string) {
	for _, st := range stacks {
		host, ok := h.deploys.Host(st)
		if !ok {
			continue
		}
		read, err := h.readDeployFacts(st, host)
		if v, seen := h.driftCache.seen(st.Name, read.driftKey); err == nil && seen && v.Running == "changed" {
			out = append(out, st.Name)
		}
	}
	return out
}

// autoPaused is set when a stack asks for auto-deploy and none runs.
func autoPaused(row stackRow) bool { return row.Git != nil && row.Git.AutoDeploy && !row.AutoDeploys }

// verdict is the worst level said, its words, and how many more things there
// are to say.
func verdict(said []saying) (level, words string, more int) {
	if len(said) == 0 {
		return levelOK, "", 0
	}
	slices.SortStableFunc(said, func(a, b saying) int { return levelRank[a.level] - levelRank[b.level] })
	for _, s := range said[1:] {
		if s.level != levelOff {
			more++
		}
	}
	return said[0].level, said[0].words, more
}

// deployCache keeps what each stack's records said until they change, so that a
// list that is read every few seconds does not parse them every time.
type deployCache struct {
	mu sync.Mutex
	by map[string]deployRead
}

type deployRead struct {
	host        string
	born, stamp time.Time
	newest      *hostdeploy.Record // newest request sent, jobs left out
	deploy      *hostdeploy.Record // newest deploy or update sent
	last        *hostdeploy.Record // see deployed.Last
	driftKey    string
	stopped     bool                 // see deployed.Stopped
	refs        map[[2]string]string // see imageRefs
}

func (h *Handler) readDeployFacts(st *store.Stack, host string) (deployRead, error) {
	records := h.hostDeploy.Store
	stamp, err := records.Stamp(st.Name)
	if errors.Is(err, fs.ErrNotExist) {
		return deployRead{}, nil
	}
	if err != nil {
		return deployRead{}, err
	}
	h.lastDeploys.mu.Lock()
	defer h.lastDeploys.mu.Unlock()
	if c, ok := h.lastDeploys.by[st.Name]; ok && c.host == host && c.born.Equal(st.CreatedAt) && c.stamp.Equal(stamp) {
		return c, nil
	}
	recs, err := records.ListSince(st.Name, st.CreatedAt)
	if err != nil {
		return deployRead{}, err
	}
	out := deployRead{host: host, born: st.CreatedAt, stamp: stamp, refs: imageRefs(recs)}
	for _, r := range recs {
		if r.Host != host || r.State == hostdeploy.StateReviewed || r.ActionName() == hostdeploy.ActionJob {
			continue
		}
		if out.newest == nil || sentAt(r).After(sentAt(out.newest)) {
			out.newest = r
		}
		if hostdeploy.IsDeploy(r.ActionName()) && !r.Fenced && (out.deploy == nil || sentAt(r).After(sentAt(out.deploy))) {
			out.deploy = r
		}
	}
	d := deployStateOf(recs, host, h.pendingAfter())
	out.stopped, out.last = d.Stopped, d.Last
	if d.Last != nil {
		out.driftKey = d.Last.RequestID + " " + d.Newest
	}
	delete(h.lastDeploys.by, st.Name)
	// A folder changed this recently may change again within the same tick of
	// the file system's clock, so it is read again next time.
	if time.Since(stamp) > 2*time.Second {
		if h.lastDeploys.by == nil {
			h.lastDeploys.by = map[string]deployRead{}
		}
		h.lastDeploys.by[st.Name] = out
	}
	return out, nil
}

// deployFacts is the stack's last deploy, and what its records and last check
// have to say. Records that cannot be read say the state is not known.
func (h *Handler) deployFacts(st *store.Stack, hostName string, said []saying) (last *lastDeploy, recorded bool, running string, out []saying) {
	host, hosted := h.deploys.Host(st)
	if !hosted {
		return nil, false, "", said
	}
	read, err := h.readDeployFacts(st, host)
	if err != nil {
		return nil, false, "", append(said, saying{levelUnknown, "history not read"})
	}
	if r := read.newest; r != nil {
		now := time.Now()
		if item, ok := deployAttention(stackDeploy{Stack: st.Name, HostName: hostName, Record: r}, now, h.pendingAfter()); ok {
			level := map[string]string{attentionErr: levelWrong, attentionUnknown: levelUnknown}[item.Sev]
			said = append(said, saying{cmp.Or(level, levelWaiting), strings.ToLower(item.Kind[:1]) + item.Kind[1:]})
		} else if !r.Fenced && (r.Outcome == "" || r.Outcome == hostdeploy.OutcomeRunning) {
			running = recordAction(r)
			said = append(said, saying{levelWaiting, running + " running"})
		}
	}
	if v, ok := h.driftCache.seen(st.Name, read.driftKey); ok && v.Running == "changed" {
		said = append(said, saying{levelWrong, "changed outside Brine"})
	}
	if r := read.deploy; r != nil {
		last = &lastDeploy{Who: r.Actor, At: sentAt(r), Outcome: string(r.Outcome)}
	}
	return last, true, running, said
}

// sourceReread is how long a stack's source is taken to be as it was read while
// Brine changed nothing of it. A file changed on disk by something else shows
// after that long at most.
const sourceReread = 5 * time.Minute

// sourceCache keeps the digests of each stack's source, so that a list that is
// read every few seconds reads no files and starts no Git.
type sourceCache struct {
	mu sync.Mutex
	by map[string]sourceRead
}

type sourceRead struct {
	key     string
	at      time.Time
	digests hostdeploy.Digests // empty when the source could not be read
}

func (h *Handler) sourceDigests(st *store.Stack) hostdeploy.Digests {
	key := st.CreatedAt.String() + st.UpdatedAt.String()
	if st.Git != nil {
		key += st.Git.LastCommit
	}
	h.sources.mu.Lock()
	read, ok := h.sources.by[st.Name]
	h.sources.mu.Unlock()
	if ok && read.key == key && time.Since(read.at) < sourceReread {
		return read.digests
	}
	read = sourceRead{key: key, at: time.Now()}
	// Not the page's own time: a page that was left says nothing of the source.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if src, err := h.deploys.Source(ctx, st, nil); err == nil {
		read.digests, _ = hostdeploy.DigestSource(src, st.EffectiveEntrypoint())
	}
	h.sources.mu.Lock()
	defer h.sources.mu.Unlock()
	if h.sources.by == nil {
		h.sources.by = map[string]sourceRead{}
	}
	h.sources.by[st.Name] = read
	return read.digests
}

// undeployed is whether the stack's saved source differs from what its last
// deploy that succeeded ran. It is false while a request runs, and whenever the
// records or the source cannot tell.
func (h *Handler) undeployed(st *store.Stack) bool {
	host, hosted := h.deploys.Host(st)
	if !hosted {
		return false
	}
	read, err := h.readDeployFacts(st, host)
	if err != nil || read.last == nil || read.newest.Unresolved() {
		return false
	}
	if was := read.last.FilesDigest; was != "" {
		now := h.sourceDigests(st).Files
		return now != "" && now != was
	}
	// A record from before FilesDigest: only a workspace's archive is the same
	// for the same files.
	if was := read.last.ArchiveDigest; was != "" && read.last.Source == "workspace" && st.Git == nil {
		now := h.sourceDigests(st).Archive
		return now != "" && now != was
	}
	return false
}
