package deploys

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/pkl"
	"github.com/umayr/brine/internal/store"
)

// Drift says whether a stack still runs what Brine last deployed, from a fresh
// Dill plan of that deploy's files on its host, and whether the source changed
// since.
type Drift struct {
	// Pending is a check that was not waited for to its end.
	Pending bool
	// Running is matches, restored, rolledback, pulled or secret_files (see
	// outsideBrine), changed (outside Brine), unknown (the host or the check
	// failed) or unchecked (the deploy cannot be planned again). Empty when
	// there is no deploy to compare with.
	Running string
	Changes []*agentapi.PlannedChange
	// Err is why Running is unknown, and Unchecked, in a few words, why it is
	// unchecked.
	Err       error
	Unchecked string
	// Source is same, changed or unknown, and What says what changed.
	Source string
	What   []string
	At     time.Time
}

// ErrRecords means the stack's deploy records could not be read.
var ErrRecords = errors.New("deploy records could not be read")

const (
	// driftFresh is how long a check is reused for the same deploy: each one is a
	// plan on the host, and several tabs may ask.
	driftFresh = 20 * time.Second
	// driftTimeout bounds one check.
	driftTimeout = time.Minute
)

// driftCache has each stack's newest finished check.
type driftCache struct {
	mu sync.Mutex
	by map[store.StackID]*driftSlot
}

type driftSlot struct {
	// turn is held while a check runs, one at a time. A request that ends while
	// waiting for it gives up.
	turn chan struct{}
	// key is the deploy checked and the newest request on the stack then: a
	// request started since, finished or not, makes the check stale.
	key   string
	found Drift
}

func (c *driftCache) slot(stack store.StackID) *driftSlot {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.by[stack]
	if s == nil {
		if c.by == nil {
			c.by = map[store.StackID]*driftSlot{}
		}
		s = &driftSlot{turn: make(chan struct{}, 1)}
		c.by[stack] = s
	}
	return s
}

// LastDrift is the newest check of the stack, if it still is about key, which is
// Facts.DriftKey. It asks no host and waits for none.
func (s *Service) LastDrift(stack store.StackID, key string) (Drift, bool) {
	if s == nil || key == "" {
		return Drift{}, false
	}
	s.drifts.mu.Lock()
	defer s.drifts.mu.Unlock()
	if slot := s.drifts.by[stack]; slot != nil && slot.key == key {
		return slot.found, true
	}
	return Drift{}, false
}

// Drift compares the stack with its last deploy to host, now or, unless fresh
// is set, moments ago. Nothing is changed, uploaded or saved.
func (s *Service) Drift(ctx context.Context, st *store.Stack, host string, fresh bool) Drift {
	d, err := s.DeployState(st, host)
	// Only a deploy that succeeded, with nothing running or unknown after it,
	// is a state to compare with.
	switch {
	case err != nil:
		return Drift{Running: "unknown", Err: ErrRecords, At: time.Now()}
	case d.InProgress:
		return Drift{Running: "unchecked", Unchecked: "a deploy is running", At: time.Now()}
	case d.Unanswered:
		return Drift{Running: "unchecked", Unchecked: "the last deploy has no final answer", At: time.Now()}
	case d.State == StateUnknown && d.Last == nil:
		return Drift{Running: "unchecked", Unchecked: "the target changed without a deploy that succeeded", At: time.Now()}
	case d.Last == nil:
		return Drift{}
	}
	slot := s.drifts.slot(st.ID)
	select {
	case slot.turn <- struct{}{}:
		defer func() { <-slot.turn }()
	case <-ctx.Done():
		return Drift{Pending: true}
	}
	key := d.Last.RequestID + " " + d.Newest
	if last, ok := s.LastDrift(st.ID, key); ok && !fresh && time.Since(last.At) < driftFresh {
		return last
	}
	checkCtx, cancel := context.WithTimeout(ctx, driftTimeout)
	defer cancel()
	found := s.checkDrift(checkCtx, st, d.Last, d.Stops)
	// A check cut off by a page that was left says nothing about the stack, so
	// it is not kept and the next one checks again.
	if ctx.Err() == nil {
		s.drifts.mu.Lock()
		defer s.drifts.mu.Unlock()
		slot.key, slot.found = key, found
	}
	return found
}

func (s *Service) checkDrift(ctx context.Context, st *store.Stack, rec *hostdeploy.Record, stops Stops) Drift {
	v := Drift{Source: "same", At: time.Now()}
	vars, varsErr := s.Variables(st.ID)

	// The source: the files, entrypoint and variables a deploy would send now,
	// against those of the last deploy.
	files, _ := s.SourceSince(ctx, st, rec)
	unknown := files == "unknown"
	if files == "differs" {
		v.What = append(v.What, "files")
	}
	req := &agentapi.DeployRequest{}
	if protojson.Unmarshal(rec.Request, req) == nil && req.GetRecipe() != nil && req.GetRecipe().GetEntrypoint() != st.EffectiveEntrypoint() {
		v.What = append(v.What, "entrypoint")
	}
	if varsErr != nil {
		unknown = true
	} else if digest, err := s.Requests.Store.Digest(vars); err != nil {
		unknown = true
	} else if digest != rec.VariablesDigest {
		// A variable changed. Only a stack whose recipe reads one is marked;
		// where the recipe's reads cannot be told, the mark stays.
		if ahead, known := s.variablesAhead(ctx, st, rec, vars); !known || ahead {
			v.What = append(v.What, "variables")
		}
	}
	switch {
	case len(v.What) > 0:
		v.Source = "changed"
	case unknown:
		v.Source = "unknown"
	}

	// The running stack: Dill's plan of the last deploy's files. What Brine
	// stopped since, Dill would start again, and that is no drift.
	if stops.Stopped() {
		v.Running, v.Unchecked = "unchecked", "stopped through Brine"
		return v
	}
	if varsErr != nil {
		v.Running, v.Err = "unknown", ErrVariables
		return v
	}
	plan, err := s.Requests.DriftPlan(ctx, rec, vars)
	var unchecked *hostdeploy.NotCheckedError
	switch {
	case errors.As(err, &unchecked):
		v.Running, v.Unchecked = "unchecked", unchecked.Why
	case err != nil:
		v.Running, v.Err = "unknown", err
	default:
		changes := slices.DeleteFunc(hostdeploy.Drifted(plan), func(c *agentapi.PlannedChange) bool {
			res := c.GetResource()
			return c.GetVerb() == "start" && res.GetKind() == "container" && stops.StoppedService(res.GetService())
		})
		if v.Changes, v.Running = s.outsideBrine(st.ID, rec, changes); len(v.Changes) > 0 {
			v.Running = "changed"
		}
	}
	return v
}

// variablesAhead reports whether a variable the stack's recipe reads changed
// since rec. known is false where that cannot be told, in which case the caller
// keeps the mark.
func (s *Service) variablesAhead(ctx context.Context, st *store.Stack, rec *hostdeploy.Record, vars map[string]string) (ahead, known bool) {
	names, only, err := s.recipeReads(ctx, st)
	if err != nil || !only {
		return false, false
	}
	if rec.VariableDigests == nil {
		return false, false
	}
	for _, name := range names {
		key := pkl.VariablePrefix + name
		want, had := rec.VariableDigests[key]
		value, has := vars[key]
		if has != had {
			return true, true // added or removed
		}
		if !has {
			continue // read but never given a value
		}
		digest, err := s.Requests.Store.Digest(map[string]string{key: value})
		if err != nil || digest != want {
			return true, true
		}
	}
	return false, true
}

// recipeReads names the variables a stack's recipe reads, and whether that is
// all it reads. Where the recipe cannot be read, only is false.
func (s *Service) recipeReads(ctx context.Context, st *store.Stack) (names []string, only bool, err error) {
	files, _, err := s.RepositoryModules(ctx, st.ID, s.stacks.ReadEditorFile)
	if err != nil {
		return nil, false, err
	}
	names, only = pkl.Variables(strings.Join(slices.Collect(maps.Values(files)), "\n"))
	return names, only, nil
}

// SourceSince compares the stack's files with those rec deployed: same, differs,
// or unknown where either cannot be read. revision is the checkout's.
func (s *Service) SourceSince(ctx context.Context, st *store.Stack, rec *hostdeploy.Record) (how, revision string) {
	src, err := s.Source(ctx, st, nil)
	if err != nil {
		return "unknown", ""
	}
	digest, err := hostdeploy.ArchiveDigest(src)
	switch {
	case err != nil || rec.ArchiveDigest == "":
		return "unknown", src.Revision
	case digest == rec.ArchiveDigest:
		return "same", src.Revision
	}
	return "differs", src.Revision
}

// outsideBrine takes from changes those that Brine's own records explain: an
// image tag that moved, a secret file of a stack whose files it
// writes, and a service that only follows one of these. explained says what the
// running stack is when nothing is left: it matches, it runs what a restore put
// back, the last update was rolled back, a newer image was pulled and not
// deployed, or a secret file changed, by Brine or on the host.
func (s *Service) outsideBrine(stack store.StackID, last *hostdeploy.Record, changes []*agentapi.PlannedChange) (rest []*agentapi.PlannedChange, explained string) {
	explained = "matches"
	if len(last.Restores()) > 0 {
		explained = "restored"
	}
	if len(changes) == 0 {
		return nil, explained
	}
	var later []*hostdeploy.Record
	recs, err := s.Records(stack)
	if err == nil {
		for _, rec := range recs {
			if rec.Host == last.Host && rec.RequestID != last.RequestID && rec.CreatedAt.After(last.CreatedAt) {
				later = append(later, rec)
			}
		}
	}
	// The greatest of what was found is said.
	rank := map[string]int{"matches": 0, "restored": 1, "pulled": 2, "rolledback": 3, "secret_files": 4}
	say := func(word string) {
		if rank[word] > rank[explained] {
			explained = word
		}
	}
	managed := s.Requests.WritesSecretFiles(stack, last.Host)
	ours := map[string]bool{}
	for _, c := range changes {
		moved, rolledBack := hostdeploy.TagMoved(last, later, c)
		switch {
		case moved && rolledBack:
			say("rolledback")
		case moved:
			say("pulled")
		case managed && onlySecretFiles(c):
			say("secret_files")
		default:
			rest = append(rest, c)
			continue
		}
		ours[c.GetResource().GetService()] = true
	}
	// Dill replaces or restarts a service with one it depends on.
	for again := true; again; {
		again = false
		rest = slices.DeleteFunc(rest, func(c *agentapi.PlannedChange) bool {
			owner := followed(c)
			if owner == "" || !ours[owner] {
				return false
			}
			ours[c.GetResource().GetService()], again = true, true
			return true
		})
	}
	return rest, explained
}

// onlySecretFiles is a container Dill would recreate for no more than what its
// secret files hold.
func onlySecretFiles(c *agentapi.PlannedChange) bool {
	res, fields := c.GetResource(), c.GetFields()
	return res.GetKind() == "container" && res.GetService() != "" && c.GetVerb() == "recreate" &&
		len(fields) == 1 && fields[0].GetName() == "secret_files"
}

// followed is the service whose replacement is Dill's only reason to change a
// container, or "".
func followed(c *agentapi.PlannedChange) string {
	fields := c.GetFields()
	if c.GetResource().GetKind() != "container" || len(fields) != 1 || fields[0].GetName() != "reason" {
		return ""
	}
	owner, ok := strings.CutPrefix(fields[0].GetAfter(), "dependency ")
	if !ok {
		return ""
	}
	owner, ok = strings.CutSuffix(owner, " replacement")
	if !ok {
		return ""
	}
	return owner
}

// sourceReread is how long a stack's source is taken to be as it was read while
// Brine changed nothing of it. A file changed on disk by something else shows
// after that long at most.
const sourceReread = 5 * time.Minute

// sourceCache keeps the digests of each stack's source, so that a list that is
// read every few seconds reads no files and starts no Git.
type sourceCache struct {
	mu sync.Mutex
	by map[store.StackID]sourceRead
}

type sourceRead struct {
	key     string
	at      time.Time
	digests hostdeploy.Digests // empty when the source could not be read
}

func (s *Service) sourceDigests(st *store.Stack) hostdeploy.Digests {
	key := st.CreatedAt.String() + st.UpdatedAt.String()
	if st.Git != nil {
		key += st.Git.LastCommit
	}
	s.sources.mu.Lock()
	read, ok := s.sources.by[st.ID]
	s.sources.mu.Unlock()
	if ok && read.key == key && time.Since(read.at) < sourceReread {
		return read.digests
	}
	read = sourceRead{key: key, at: time.Now()}
	// Not the page's own time: a page that was left says nothing of the source.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if src, err := s.Source(ctx, st, nil); err == nil {
		read.digests, _ = hostdeploy.DigestSource(src, st.EffectiveEntrypoint())
	}
	s.sources.mu.Lock()
	defer s.sources.mu.Unlock()
	if s.sources.by == nil {
		s.sources.by = map[store.StackID]sourceRead{}
	}
	s.sources.by[st.ID] = read
	return read.digests
}

// Undeployed is whether the stack's saved source differs from what its last
// deploy that succeeded ran, and no plan found since that this changes nothing. It is false while a request runs, and whenever the
// records or the source cannot tell.
func (s *Service) Undeployed(st *store.Stack) bool {
	was, now := s.lastAndSaved(st)
	return now != "" && now != was
}

// SourceUnknown is whether Undeployed cannot tell because the source, or what
// its recipe imports, cannot be read.
func (s *Service) SourceUnknown(st *store.Stack) bool {
	was, now := s.lastAndSaved(st)
	return was != "" && now == ""
}

// lastAndSaved are the digests of what the stack's last deploy that succeeded ran
// and of its source as it is, the one empty where the records cannot tell and the
// other where the source cannot be read.
func (s *Service) lastAndSaved(st *store.Stack) (was, now string) {
	host, hosted := s.Host(st)
	if !hosted {
		return "", ""
	}
	read, err := s.Facts(st, host)
	if err != nil || read.Last == nil || read.Newest.Unresolved() {
		return "", ""
	}
	if was := read.Last.FilesDigest; was != "" {
		now := s.sourceDigests(st).Files
		if now != "" && read.Same == (hostdeploy.SameSource{Deploy: read.Last.RequestID, Files: now}) {
			return now, now
		}
		return was, now
	}
	// A record from before FilesDigest: only a workspace's archive is the same
	// for the same files.
	if was := read.Last.ArchiveDigest; was != "" && read.Last.Source == "workspace" && st.Git == nil {
		return was, s.sourceDigests(st).Archive
	}
	return "", ""
}
