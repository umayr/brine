package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// driftView says whether a stack still runs what Brine last deployed, from a
// fresh Dill plan of that deploy's files on its host, and whether the source
// changed since.
type driftView struct {
	Stack string
	// Pending is the page's first render, before anything is checked.
	Pending bool
	// Running is matches, restored, rolledback, pulled or secret_files (see
	// outsideBrine), changed (outside Brine), unknown (the host or the check
	// failed) or unchecked (the deploy cannot be planned again). Empty when
	// there is no deploy to compare with.
	Running string
	Changes []string
	More    int
	// Why says why Running is unknown or unchecked; Short says it in a few
	// words beside "not compared", for a deploy running or without an answer.
	Why   string
	Short string
	// Source is same, changed or unknown, and What says what changed.
	Source string
	What   string
	At     time.Time
}

// driftFresh is how long a check is reused for the same deploy: each one is a
// plan on the host, and several tabs may ask.
const driftFresh = 20 * time.Second

// driftCheckTimeout bounds one check.
const driftCheckTimeout = time.Minute

// maxDriftChanges is how many changes the page lists.
const maxDriftChanges = 12

// driftSlot is one stack's last check. One check runs at a time: turn is held
// while it does, and a request that ends while waiting for it gives up.
type driftSlot struct {
	turn chan struct{}
	// key is the deploy checked and the newest request on the stack then: a
	// request started since, finished or not, makes the check stale.
	key  string
	view driftView
}

type driftCache struct {
	mu    sync.Mutex
	slots map[string]*driftSlot
	// last is each stack's newest finished check, read without waiting for one
	// that runs.
	last map[string]driftChecked
}

type driftChecked struct {
	key  string
	view driftView
}

func (c *driftCache) note(stack, key string, view driftView) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.last == nil {
		c.last = map[string]driftChecked{}
	}
	c.last[stack] = driftChecked{key, view}
}

// seen is the newest check of the stack, if it still is about key.
func (c *driftCache) seen(stack, key string) (driftView, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.last[stack]
	return v.view, ok && key != "" && v.key == key
}

func (c *driftCache) slot(stack string) *driftSlot {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.slots == nil {
		c.slots = map[string]*driftSlot{}
	}
	s := c.slots[stack]
	if s == nil {
		s = &driftSlot{turn: make(chan struct{}, 1)}
		c.slots[stack] = s
	}
	return s
}

// stackDrift answers the stack page's drift line. Only the owner may ask, as
// for a plan; nothing is changed, uploaded or saved.
func (h *Handler) stackDrift(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.hostAccess(w, r, false)
	if !ok {
		return
	}
	host, hosted := h.deployHost(stack)
	if !hosted {
		http.NotFound(w, r)
		return
	}
	view := h.drift(r.Context(), stack, host, r.URL.Query().Get("fresh") == "1")
	if !mayOf(r).CanRun() {
		// What a plan would change, and why it failed, can quote the source.
		view.Changes, view.More, view.Why = nil, 0, ""
	}
	h.renderPartial(w, r, "stack-drift", view)
}

func (h *Handler) drift(ctx context.Context, st *store.Stack, host string, fresh bool) driftView {
	d, err := h.deployState(st, host)
	if err != nil {
		return driftView{Stack: st.Name, Running: "unknown", Why: "Deploy records could not be read.", At: time.Now()}
	}
	// Only a deploy that succeeded, with nothing running or unknown after it,
	// is a state to compare with. While one is running, or after one with no
	// final answer, the line says so and keeps Check again; with no deploy at
	// all there is nothing to show.
	switch {
	case d.InProgress:
		return driftView{Stack: st.Name, Running: "unchecked", Short: "a deploy is running", At: time.Now()}
	case d.Unanswered:
		return driftView{Stack: st.Name, Running: "unchecked", Short: "the last deploy has no final answer", At: time.Now()}
	case d.State == deployedUnknown && d.Last == nil:
		return driftView{Stack: st.Name, Running: "unchecked", Short: "the target changed without a deploy that succeeded", At: time.Now()}
	case d.Last == nil:
		return driftView{Stack: st.Name}
	}
	slot := h.driftCache.slot(st.Name)
	select {
	case slot.turn <- struct{}{}:
		defer func() { <-slot.turn }()
	case <-ctx.Done():
		return driftView{Stack: st.Name, Pending: true}
	}
	key := d.Last.RequestID + " " + d.Newest
	if !fresh && slot.key == key && time.Since(slot.view.At) < driftFresh {
		return slot.view
	}
	checkCtx, cancel := context.WithTimeout(ctx, driftCheckTimeout)
	defer cancel()
	v := h.checkDrift(checkCtx, st, d.Last, d.Stopped)
	// A check cut off by a page that was left says nothing about the stack, so
	// it is not kept and the next view checks again.
	if ctx.Err() == nil {
		slot.key, slot.view = key, v
		h.driftCache.note(st.Name, key, v)
	}
	return v
}

func (h *Handler) checkDrift(ctx context.Context, st *store.Stack, rec *hostdeploy.Record, stopped bool) driftView {
	v := driftView{Stack: st.Name, Source: "same", At: time.Now()}
	vars, varsErr := h.hostVariables(st.Name)

	// The source: the files, entrypoint and variables a deploy would send now,
	// against those of the last deploy.
	var what []string
	unknown := false
	if src, err := h.hostSource(ctx, st); err != nil {
		unknown = true
	} else if digest, err := hostdeploy.ArchiveDigest(src); err != nil || rec.ArchiveDigest == "" {
		unknown = true
	} else if digest != rec.ArchiveDigest {
		what = append(what, "files")
	}
	req := &agentapi.DeployRequest{}
	if protojson.Unmarshal(rec.Request, req) == nil && req.GetRecipe() != nil && req.GetRecipe().GetEntrypoint() != st.EffectiveEntrypoint() {
		what = append(what, "entrypoint")
	}
	if varsErr != nil {
		unknown = true
	} else if digest, err := h.hostDeploy.Store.Digest(vars); err != nil {
		unknown = true
	} else if digest != rec.VariablesDigest {
		what = append(what, "variables")
	}
	switch {
	case len(what) > 0:
		v.Source, v.What = "changed", joinWords(what)
	case unknown:
		v.Source = "unknown"
	}

	// The running stack: Dill's plan of the last deploy's files. Brine stopped
	// it since, so what Dill would start again is no drift.
	if stopped {
		v.Running, v.Why = "unchecked", "It was stopped through Brine after the last deploy."
		return v
	}
	if varsErr != nil {
		v.Running, v.Why = "unknown", "Variables could not be read."
		return v
	}
	plan, err := h.hostDeploy.DriftPlan(ctx, rec, vars)
	var unchecked *hostdeploy.NotCheckedError
	switch {
	case errors.As(err, &unchecked):
		v.Running, v.Why = "unchecked", unchecked.Why
	case err != nil:
		n := h.hostMessage(err)
		v.Running, v.Why = "unknown", strings.TrimSuffix(n.Title, ".")+". "+n.Text
	default:
		changes, explained := h.outsideBrine(st.Name, rec, hostdeploy.Drifted(plan))
		if len(changes) == 0 {
			v.Running = explained
			break
		}
		v.Running = "changed"
		for i, c := range changes {
			if i == maxDriftChanges {
				v.More = len(changes) - i
				break
			}
			v.Changes = append(v.Changes, driftChange(c))
		}
	}
	return v
}

// outsideBrine takes from changes those that Brine's own records explain: an
// image tag one of its updates moved, a secret file of a stack whose files it
// writes, and a service that only follows one of these. explained says what the
// running stack is when nothing is left: it matches, it runs what a restore put
// back, the last update was rolled back, a newer image was pulled and not
// deployed, or a secret file changed, by Brine or on the host.
func (h *Handler) outsideBrine(stack string, last *hostdeploy.Record, changes []*agentapi.PlannedChange) (rest []*agentapi.PlannedChange, explained string) {
	explained = "matches"
	if len(last.Restores()) > 0 {
		explained = "restored"
	}
	if len(changes) == 0 {
		return nil, explained
	}
	var later []*hostdeploy.Record
	recs, err := h.ownRecords(stack)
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
	managed := h.hostDeploy.ManagesSecretFiles(stack, last.Host)
	ours := map[string]bool{}
	for _, c := range changes {
		moved, rolledBack := hostdeploy.MovedByUpdate(last, later, c)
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

// driftChange names a planned change: the resource, the verb and the fields
// it would change, without their values.
func driftChange(c *agentapi.PlannedChange) string {
	s := strings.TrimSpace(c.GetResource().GetKind() + " " + c.GetResource().GetName())
	s += ": " + c.GetVerb()
	var fields []string
	for _, f := range c.GetFields() {
		fields = append(fields, fieldLabel(f.GetName()))
	}
	if len(fields) > 0 {
		s += " (" + strings.Join(fields, ", ") + ")"
	}
	return s
}

// fieldLabel names a changed field as the pages show it. Dill names a mount
// "volume." and its path in the container, which reads as a volume of that name
// even for a delivered file.
func fieldLabel(name string) string {
	if path, ok := strings.CutPrefix(name, "volume."); ok {
		return "mount at " + path
	}
	return name
}

// joinWords is "a", "a and b" or "a, b and c".
func joinWords(words []string) string {
	switch len(words) {
	case 0:
		return ""
	case 1:
		return words[0]
	}
	return fmt.Sprintf("%s and %s", strings.Join(words[:len(words)-1], ", "), words[len(words)-1])
}
