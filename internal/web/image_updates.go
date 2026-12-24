package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/updates"
	"github.com/umayr/brine/internal/webhooks"
)

// Whether a newer image exists. The checker (internal/updates) asks each
// stack's host; the pages, the API and /metrics show what it last answered.
// Acting on it is the Update review that exists already.

// imageUpdates is the checker and what it keeps of the deploy records.
type imageUpdates struct {
	checker *updates.Checker // nil until enabled

	mu    sync.Mutex
	cache map[string]cachedDeploy
}

type cachedDeploy struct {
	born, stamp time.Time
	host        string
	deploy      updates.Deploy
}

// EnableImageUpdates is startup-only: keeps the results in the file at path.
func (h *Handler) EnableImageUpdates(path string) *updates.Checker {
	h.imageUpdates.cache = map[string]cachedDeploy{}
	h.imageUpdates.checker = updates.Open(path, updateSource{h})
	return h.imageUpdates.checker
}

// PublishUpdates tells the webhooks of each new digest and later version, once.
func (h *Handler) PublishUpdates() {
	if h.imageUpdates.checker == nil || h.webhooks == nil {
		return
	}
	publish := func(ctx context.Context, s updates.Stack, kind, found string) error {
		id := webhooks.StackID(s.Name, s.Created)
		sum := sha256.Sum256([]byte(id + "\x00" + kind + "\x00" + found))
		err := h.webhooks.Publish(ctx, webhooks.Event{ID: "evt_update_" + hex.EncodeToString(sum[:16]), SchemaVersion: 1,
			Type: kind, OccurredAt: time.Now().UTC(), Stack: webhooks.Resource{ID: id, Name: s.Name, Kind: "stack"}})
		// Published before, at another time.
		if errors.Is(err, webhooks.ErrConflict) {
			return nil
		}
		return err
	}
	h.imageUpdates.checker.Publish = func(ctx context.Context, s updates.Stack, digest string, pinned bool) error {
		// A pinned digest is its own event: an update would not fetch it.
		if pinned {
			return publish(ctx, s, "image.pin_outdated", digest)
		}
		return publish(ctx, s, "image.update_available", digest)
	}
	h.imageUpdates.checker.PublishVersion = func(ctx context.Context, s updates.Stack, version string) error {
		return publish(ctx, s, "image.version_available", version)
	}
}

type updateSource struct{ h *Handler }

func (u updateSource) Stacks() ([]updates.Stack, error) {
	stacks, err := u.h.store.List()
	if err != nil {
		return nil, err
	}
	out := make([]updates.Stack, len(stacks))
	for i, s := range stacks {
		out[i] = updateStack(s)
	}
	return out, nil
}

func updateStack(s *store.Stack) updates.Stack {
	return updates.Stack{Name: s.Name, Created: s.CreatedAt, Host: s.Host}
}

// Deploy reads the records again only when they changed.
func (u updateSource) Deploy(s updates.Stack) (updates.Deploy, error) {
	h := u.h
	if h.hostDeploy == nil {
		return updates.Deploy{}, nil
	}
	host := s.Host
	if host == "" {
		host = hostdeploy.LocalHost
	}
	stamp, err := h.hostDeploy.Store.Stamp(s.Name)
	if errors.Is(err, fs.ErrNotExist) {
		return updates.Deploy{Host: host}, nil
	}
	if err != nil {
		return updates.Deploy{}, err
	}
	h.imageUpdates.mu.Lock()
	defer h.imageUpdates.mu.Unlock()
	if c, ok := h.imageUpdates.cache[s.Name]; ok && c.host == host && c.born.Equal(s.Created) && c.stamp.Equal(stamp) {
		return c.deploy, nil
	}
	records, err := h.hostDeploy.Store.ListSince(s.Name, s.Created)
	if err != nil {
		return updates.Deploy{}, err
	}
	d := deployedImages(records, host)
	delete(h.imageUpdates.cache, s.Name)
	// As in summarize: a folder changed this recently is read again.
	if time.Since(stamp) > 2*time.Second {
		h.imageUpdates.cache[s.Name] = cachedDeploy{born: s.Created, stamp: stamp, host: host, deploy: d}
	}
	return d, nil
}

// deployedImages are the images of the newest successful deploy on host. The ID
// names the newest request that may have changed the containers and how it
// ended, so that a later one has them checked again.
func deployedImages(records []*hostdeploy.Record, host string) updates.Deploy {
	d := updates.Deploy{Host: host}
	var newest, deployed, own *hostdeploy.Record
	var images, policies []*agentapi.PlannedImage
	for _, r := range records {
		if r.Host != host || r.State == hostdeploy.StateReviewed || r.ActionName() == hostdeploy.ActionJob {
			continue
		}
		if newest == nil || sentAt(r).After(sentAt(newest)) {
			newest = r
		}
		if !r.Succeeded() {
			continue
		}
		var plan agentapi.DeployPlan
		if protojson.Unmarshal(r.Plan, &plan) != nil || plan.GetImages() == nil {
			continue
		}
		if deployed == nil || sentAt(r).After(sentAt(deployed)) {
			deployed, images = r, plan.GetImages().GetItems()
		}
		// An update applies with pull policy never, whatever the recipe says,
		// so the recipe's own is read from a deploy that pulled by it.
		if !r.PulledFirst() && (own == nil || sentAt(r).After(sentAt(own))) {
			own, policies = r, plan.GetImages().GetItems()
		}
	}
	if deployed == nil {
		return d
	}
	d.ID = newest.RequestID + " " + newest.Outcome
	never := map[string]bool{}
	for _, image := range policies {
		for _, service := range image.GetServices() {
			never[service+" "+image.GetReference()] = image.GetPull() == "never"
		}
	}
	for _, image := range images {
		for _, service := range image.GetServices() {
			d.Images = append(d.Images, updates.Image{Service: service, Reference: image.GetReference(), Never: never[service+" "+image.GetReference()]})
		}
	}
	slices.SortFunc(d.Images, func(a, b updates.Image) int { return strings.Compare(a.Service, b.Service) })
	return d
}

func (u updateSource) Ask(ctx context.Context, host string, r *agentapi.CheckImageUpdateRequest) (*agentapi.CheckImageUpdateResponse, error) {
	client, support, err := u.agent(ctx, host)
	if err != nil {
		return nil, err
	}
	if !support.ImageUpdates {
		return nil, updates.ErrUnsupported
	}
	if r.Login, err = u.h.hostDeploy.CheckLogin(host, support, r.GetReference()); err != nil {
		return nil, updates.ErrLogins
	}
	answer, err := client.CheckImageUpdate(ctx, r)
	return answer, askError(err)
}

func (u updateSource) AskVersions(ctx context.Context, host string, r *agentapi.CheckImageVersionsRequest) (*agentapi.CheckImageVersionsResponse, error) {
	client, support, err := u.agent(ctx, host)
	if err != nil {
		return nil, err
	}
	if !support.ImageVersions {
		return nil, updates.ErrUnsupported
	}
	if r.Login, err = u.h.hostDeploy.CheckLogin(host, support, r.GetReference()); err != nil {
		return nil, updates.ErrLogins
	}
	answer, err := client.CheckImageVersions(ctx, r)
	return answer, askError(err)
}

func (u updateSource) agent(ctx context.Context, host string) (agentapi.HostServiceClient, hostdeploy.Support, error) {
	support, err := u.h.hostDeploy.Supports(ctx, host)
	if err != nil {
		return nil, support, updates.ErrHost
	}
	client, err := u.h.deployClient(host)
	if err != nil {
		return nil, support, updates.ErrHost
	}
	return client, support, nil
}

func askError(err error) error {
	switch {
	case err == nil:
		return nil
	case status.Code(err) == codes.Unimplemented:
		return updates.ErrUnsupported
	}
	return updates.ErrHost
}

// ---------------------------------------------------------------- what is shown

// updateView is what the stack page says.
type updateView struct {
	Stack string `json:"-"`
	// MayCheck is whether to offer checking again, which a viewer may not.
	MayCheck bool `json:"-"`
	// MayChange is whether to offer editing the recipe, which is an owner's.
	MayChange bool `json:"-"`
	// OOB renders the versions to replace those of the page.
	OOB bool `json:"-"`
	// Enabled is whether checks run in the background.
	Enabled bool `json:"enabled"`
	// Known is false until the stack's current deploy has been checked.
	Known    bool              `json:"known"`
	Checked  *time.Time        `json:"checked_at,omitempty"`
	Note     string            `json:"note,omitempty"`
	Services []updates.Service `json:"services"`
	// NoVersions says the host's agent cannot look for later versions.
	NoVersions bool `json:"no_versions,omitempty"`
	// Current is set when a service was found to run what the registry has.
	Current bool `json:"-"`
	// Available names the services with an update.
	Available []string `json:"-"`
	// Newer names the services whose tag has a later version.
	Newer   []string          `json:"-"`
	Pinned  []updates.Service `json:"-"`
	Unclear []updates.Service `json:"-"`
}

func (h *Handler) updateViewOf(st *store.Stack) *updateView {
	c := h.imageUpdates.checker
	if c == nil {
		return nil
	}
	v := &updateView{Stack: st.Name, Enabled: c.Enabled(), Services: []updates.Service{}}
	if err := c.Err(); err != nil {
		v.Note = sentence(err.Error()) + "."
		return v
	}
	r, ok := c.Result(updateStack(st))
	if !ok {
		return v
	}
	v.Known, v.Checked, v.Note, v.NoVersions = r.Note == "", r.Asked(), r.Note, r.NoVersions
	for _, s := range r.Services {
		s.ImageID = ""
		if s.Versions != nil {
			s.Versions.Source = releaseNotes(s.Versions.Source)
			if len(s.Versions.Newer) > 0 {
				v.Newer = append(v.Newer, s.Service)
			}
		}
		v.Services = append(v.Services, s)
		switch s.State {
		case updates.Current:
			v.Current = true
		case updates.Available:
			v.Available = append(v.Available, s.Service)
		case updates.PinOutdated:
			v.Pinned = append(v.Pinned, s)
		case updates.CannotTell:
			v.Unclear = append(v.Unclear, s)
		}
	}
	return v
}

// shownUpdates is updateViewOf for a stack that has been deployed, else nil:
// there is nothing to say of one that never was.
func (h *Handler) shownUpdates(st *store.Stack) *updateView {
	if h.imageUpdates.checker == nil {
		return nil
	}
	if d, err := (updateSource{h}).Deploy(updateStack(st)); err != nil || d.ID == "" {
		return nil
	}
	return h.updateViewOf(st)
}

// updateCounts are how many of the stack's services have an update, and a tag
// past their pinned digest, for the list.
func (h *Handler) updateCounts(st *store.Stack) (available, pinned int) {
	if c := h.imageUpdates.checker; c != nil {
		if r, ok := c.Result(updateStack(st)); ok {
			return r.Count(updates.Available), r.Count(updates.PinOutdated)
		}
	}
	return 0, 0
}

// updateRequest admits an account and reads the stack. The role table says
// which may read what was found and which may ask again.
func (h *Handler) updateRequest(w http.ResponseWriter, r *http.Request) (*store.Stack, bool) {
	w.Header().Set("Cache-Control", "no-store")
	if h.imageUpdates.checker == nil {
		http.NotFound(w, r)
		return nil, false
	}
	if !auth.IsAccount(r) {
		http.Error(w, "Sign in to see or check for updates", http.StatusForbidden)
		return nil, false
	}
	st, err := h.store.Get(chi.URLParam(r, "name"))
	if errors.Is(err, store.ErrStackNotFound) {
		http.Error(w, "Stack not found", http.StatusNotFound)
		return nil, false
	}
	if err != nil {
		http.Error(w, "Stack metadata unavailable", http.StatusInternalServerError)
		return nil, false
	}
	return st, true
}

// checkNow checks one stack while the request waits.
func (h *Handler) checkNow(r *http.Request, st *store.Stack) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Minute)
	defer cancel()
	err := h.imageUpdates.checker.Check(ctx, updateStack(st))
	if err != nil {
		log.Printf("update check of %s: %v", st.Name, err)
	}
	return err
}

// StackUpdates answers GET /api/stacks/{name}/updates, and POST .../check.
func (h *Handler) StackUpdates(w http.ResponseWriter, r *http.Request) {
	st, ok := h.updateRequest(w, r)
	if !ok {
		return
	}
	if r.Method == http.MethodPost && h.checkNow(r, st) != nil {
		http.Error(w, "The check could not be saved", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(h.updateViewOf(st))
}

func (h *Handler) stackUpdates(w http.ResponseWriter, r *http.Request) {
	st, ok := h.updateRequest(w, r)
	if !ok {
		return
	}
	failed := r.Method == http.MethodPost && h.checkNow(r, st) != nil
	v := h.updateViewOf(st)
	if failed {
		v.Note = "The check could not be saved."
	}
	v.MayCheck, v.MayChange, v.OOB = true, mayOf(r).CanOwn(), true // the route is a deployer's
	h.renderPartial(w, r, "stack-updates-check", v)
}

// settingsImageUpdates turns the background checks on or off.
func (h *Handler) settingsImageUpdates(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if h.imageUpdates.checker == nil {
		http.NotFound(w, r)
		return
	}
	if !auth.IsOwner(r) || !auth.CookieAuthenticated(r) {
		http.Error(w, "Sign in with a browser session to change this.", http.StatusForbidden)
		return
	}
	// A checkbox that is off sends nothing.
	if err := h.imageUpdates.checker.SetEnabled(r.PostFormValue("enabled") == "on"); err != nil {
		log.Printf("update checks setting: %v", err)
		http.Error(w, "The setting could not be saved.", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
