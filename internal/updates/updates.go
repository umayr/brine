// Package updates keeps what is known of newer images for deployed stacks, and
// checks again in the background. It pulls and deploys nothing: what it says
// is acted on through the update review.
package updates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/ownerfile"
	"github.com/umayr/brine/internal/registrycheck"
	"github.com/umayr/brine/internal/settingsfile"
	"github.com/umayr/brine/internal/store"
)

const (
	// Interval is how often a stack is checked, and Spread how far that is
	// drawn apart at random, so stacks do not all ask at once.
	Interval = 6 * time.Hour
	Spread   = time.Hour
	// firstSpread spreads the first checks of stacks not checked before.
	firstSpread = 10 * time.Minute
	// retrySoon is when a host that could not be asked is tried again.
	retrySoon = 15 * time.Minute
	// backoff doubles for each failure of a registry, up to maxBackoff.
	backoff    = 30 * time.Minute
	maxBackoff = 24 * time.Hour
	askTimeout = 45 * time.Second
	// maxNotified bounds the digests and versions remembered as told of.
	maxNotified = 200
)

// The states of a service, as the pages and the API name them.
const (
	Available = "available"
	Current   = "current"
	// PinOutdated is a tag that moved past the digest the recipe pins. An
	// update does not fetch it.
	PinOutdated = "pin_outdated"
	CannotTell  = "cannot_tell"
	NotRunning  = "not_running"
)

var (
	// ErrUnsupported is a host whose agent may not deploy, and so asks no
	// registry.
	ErrUnsupported = errors.New("the host's agent cannot check for updates")
	// ErrHost is a host that could not be asked.
	ErrHost = errors.New("the host could not be asked")
	// ErrRegistry is a host that was asked and could not tell from the registry.
	ErrRegistry = errors.New("the registry could not be asked")
	// ErrLogins is a registry not asked, as whether Brine has a login for it is
	// not known.
	ErrLogins = errors.New("the saved registry logins cannot be read")
	// ErrState is state that cannot be read; nothing is written over it.
	ErrState = errors.New("the saved update checks cannot be read")
)

// ReasonEarlier is why nothing is checked while an earlier version runs.
const ReasonEarlier = "not checked while an earlier version runs"

// Stack is a stack Brine has.
type Stack struct {
	ID      store.StackID
	Name    string
	Created time.Time
	Host    string // empty for Brine's own machine
}

// Image is what a service was last deployed with.
type Image struct {
	Service, Reference string
	// Never is pull policy never: an update would not pull it.
	Never bool
	// Earlier is that Never is Brine's doing: an earlier version runs, which
	// going back deployed without pulling.
	Earlier bool
}

// Deploy is a stack's last successful deploy. ID is empty for a stack that was
// never deployed.
type Deploy struct {
	ID     string
	Host   string
	Images []Image
}

// Source is what the checker reads and asks.
type Source interface {
	Stacks() ([]Stack, error)
	Deploy(Stack) (Deploy, error)
	Ask(ctx context.Context, host string, r *agentapi.CheckImageUpdateRequest) (*agentapi.CheckImageUpdateResponse, error)
	AskVersions(ctx context.Context, host string, r *agentapi.CheckImageVersionsRequest) (*agentapi.CheckImageVersionsResponse, error)
}

// Service is what is known of one service.
type Service struct {
	Service string `json:"service"`
	Image   string `json:"image"`
	State   string `json:"state"`
	Reason  string `json:"reason,omitempty"`
	// Digest is what the registry had under the tag.
	Digest string `json:"digest,omitempty"`
	// Checked is when the host was last asked about this service.
	Checked *time.Time `json:"checked_at,omitempty"`
	// Since is when this digest was first seen to differ.
	Since   *time.Time `json:"since,omitempty"`
	ImageID string     `json:"image_id,omitempty"`
	// Versions is filled in by Result and saved apart, under the image.
	Versions *Version `json:"versions,omitempty"`
}

// Result is the last check of a stack.
type Result struct {
	Created time.Time `json:"created"`
	Host    string    `json:"host,omitempty"`
	// Deploy is the request ID of the deploy that was checked.
	Deploy  string    `json:"deploy,omitempty"`
	Checked time.Time `json:"checked"`
	Due     time.Time `json:"due"`
	// Note says why nothing is known of the stack's services.
	Note     string    `json:"note,omitempty"`
	Services []Service `json:"services,omitempty"`
	// Notified are the digests and versions an event was published for.
	Notified []string `json:"notified,omitempty"`
}

// Count is how many services are in the state.
func (r Result) Count(state string) (n int) {
	for _, s := range r.Services {
		if s.State == state {
			n++
		}
	}
	return n
}

// Asked is the oldest time a service's answer is from, or nil when none was
// asked about.
func (r Result) Asked() (oldest *time.Time) {
	for _, s := range r.Services {
		if s.Checked != nil && (oldest == nil || s.Checked.Before(*oldest)) {
			oldest = s.Checked
		}
	}
	return oldest
}

type state struct {
	Off bool `json:"off,omitempty"`
	// AgentsKept turns "Upgrade agents by themselves" off.
	AgentsKept bool                     `json:"agents_kept,omitempty"`
	Stacks     map[store.StackID]Result `json:"stacks,omitempty"`
	// Versions are by "host repository:tag", with no host for this machine.
	Versions map[string]Version `json:"versions,omitempty"`
	// WaitDays is the default wait of update rules, and Seen when digests were
	// first seen, by "repository@digest"; see wait.go.
	WaitDays int                 `json:"wait_days,omitempty"`
	Seen     map[string]sighting `json:"seen,omitempty"`
}

type failure struct {
	count  int
	until  time.Time
	reason agentapi.UpdateReason
}

// Checker keeps and renews the results.
type Checker struct {
	path   string
	source Source
	// Publish, when set, is told once of each new digest of a stack, and whether
	// it is one the recipe's pin keeps an update from fetching.
	Publish func(ctx context.Context, stack Stack, digest string, pinned bool) error
	// PublishVersion, when set, is told once of each later version of a stack,
	// as "repository:tag".
	PublishVersion func(ctx context.Context, stack Stack, version string) error
	// Wait, when set, is how many days the stack's update rule waits: only then
	// is a registry asked about versions offered before the newest.
	Wait func(context.Context, Stack) int

	now    func() time.Time
	random func(time.Duration) time.Duration

	work sync.Mutex // one stack is checked at a time
	mu   sync.Mutex // guards what follows
	st   state
	err  error
	// file is what the settings file names, read in place of st.
	file settingsfile.Updates
	// turned counts the changes of the setting, so that a check in flight over
	// one is dropped.
	turned int
	// failed holds the registries that are not answering, by host and registry.
	failed map[string]failure
	// logins counts the changes of saved logins.
	logins int
}

// Open reads the results saved at path.
func Open(path string, source Source) *Checker {
	c := &Checker{path: path, source: source, now: time.Now, failed: map[string]failure{},
		random: func(d time.Duration) time.Duration { return rand.N(d) }}
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil || json.Unmarshal(data, &c.st) != nil:
		c.st, c.err = state{}, ErrState
		log.Printf("update checks are off: %v", ErrState)
	}
	if c.st.Stacks == nil {
		c.st.Stacks = map[store.StackID]Result{}
	}
	return c
}

// Enabled reports whether checks run in the background, and Err why nothing is
// known at all.
func (c *Checker) Enabled() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err == nil && settingsfile.Or(c.file.Check, !c.st.Off)
}

func (c *Checker) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// SetEnabled turns the background checks on or off. Off forgets the results,
// which would otherwise go stale on the pages.
func (c *Checker) SetEnabled(on bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return c.err
	}
	c.st.Off = !on
	c.turned++
	if !on {
		c.st.Versions = nil
		for name, r := range c.st.Stacks {
			c.st.Stacks[name] = Result{Created: r.Created, Host: r.Host, Notified: r.Notified}
		}
	}
	return c.save()
}

// UpgradesAgents is whether Brine upgrades its hosts' agents by itself. It is
// false while the settings cannot be read.
func (c *Checker) UpgradesAgents() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err == nil && settingsfile.Or(c.file.UpgradeAgents, !c.st.AgentsKept)
}

// SetUpgradesAgents keeps the setting.
func (c *Checker) SetUpgradesAgents(on bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return c.err
	}
	c.st.AgentsKept = !on
	return c.save()
}

// Result is the last check of the stack, if it still says something of the
// deploy it runs now.
func (c *Checker) Result(s Stack) (Result, bool) {
	c.mu.Lock()
	r, ok := c.st.Stacks[s.ID]
	c.mu.Unlock()
	if !ok || r.Checked.IsZero() || !r.Created.Equal(s.Created) || r.Host != s.Host {
		return Result{}, false
	}
	d, err := c.source.Deploy(s)
	if err != nil || d.ID != r.Deploy {
		return Result{}, false
	}
	r.Services = slices.Clone(r.Services)
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, service := range r.Services {
		at := slices.IndexFunc(d.Images, func(image Image) bool { return image.Service == service.Service })
		if at >= 0 && service.State != NotRunning {
			r.Services[i].Versions = c.attach(s.Host, d.Images[at])
		}
	}
	return r, true
}

// Run checks what is due, every minute until ctx ends.
func (c *Checker) Run(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.Pass(ctx)
		}
	}
}

// Pass checks the stacks that are due, one after the other.
func (c *Checker) Pass(ctx context.Context) {
	if !c.Enabled() {
		return
	}
	stacks, err := c.source.Stacks()
	if err != nil {
		return // what is not listed is not known to be gone
	}
	c.prune(stacks)
	for _, s := range stacks {
		if ctx.Err() != nil || !c.Enabled() {
			return
		}
		if !c.due(s) {
			continue
		}
		c.work.Lock()
		err := c.check(ctx, s, false)
		c.work.Unlock()
		if err != nil {
			log.Printf("update check of %s: %v", s.Name, err)
		}
	}
}

// Check checks one stack now, whatever is due or backing off.
func (c *Checker) Check(ctx context.Context, s Stack) error {
	c.work.Lock()
	defer c.work.Unlock()
	if err := c.check(ctx, s, true); err != nil {
		return err
	}
	c.mu.Lock()
	of := c.st.Stacks[s.ID].Deploy
	c.mu.Unlock()
	// A deploy that ended meanwhile leaves an answer about the one before it.
	if d, err := c.source.Deploy(s); of == "" || err != nil || d.ID == of {
		return nil
	}
	return c.check(ctx, s, true)
}

func (c *Checker) prune(stacks []Stack) {
	c.mu.Lock()
	defer c.mu.Unlock()
	present := map[store.StackID]bool{}
	for _, s := range stacks {
		present[s.ID] = true
	}
	before := len(c.st.Stacks)
	for id := range c.st.Stacks {
		if !present[id] {
			delete(c.st.Stacks, id)
		}
	}
	stale := len(c.st.Versions)
	maps.DeleteFunc(c.st.Versions, func(_ string, v Version) bool { return c.now().Sub(v.Checked) > versionsKept })
	if c.pruneSeen() || len(c.st.Stacks) != before || len(c.st.Versions) != stale {
		if err := c.save(); err != nil {
			log.Printf("update checks: %v", err)
		}
	}
}

// due says whether s is to be checked, and sets when a stack new to Brine is.
func (c *Checker) due(s Stack) bool {
	now := c.now()
	c.mu.Lock()
	r, ok := c.st.Stacks[s.ID]
	if !ok || !r.Created.Equal(s.Created) || r.Host != s.Host {
		c.st.Stacks[s.ID] = Result{Created: s.Created, Host: s.Host, Due: now.Add(c.random(firstSpread))}
		c.mu.Unlock()
		return false
	}
	c.mu.Unlock()
	if !now.Before(r.Due) {
		return true
	}
	// A deploy since the last check is looked at without waiting.
	if r.Checked.IsZero() {
		return false
	}
	d, err := c.source.Deploy(s)
	return err == nil && d.ID != r.Deploy
}

func (c *Checker) check(ctx context.Context, s Stack, asked bool) error {
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return c.err
	}
	old, turned := c.st.Stacks[s.ID], c.turned
	c.mu.Unlock()
	if !old.Created.Equal(s.Created) || old.Host != s.Host {
		old = Result{}
	}
	d, err := c.source.Deploy(s)
	if err != nil {
		old.Due = c.now().Add(Interval)
		return c.keep(s, old, turned)
	}
	now := c.now()
	r := Result{Created: s.Created, Host: s.Host, Deploy: d.ID, Checked: now, Due: now.Add(Interval + c.random(Spread)), Notified: old.Notified}
	before := map[string]Service{}
	for _, service := range old.Services {
		before[service.Service] = service
	}
	// refused are the registries that refused the saved login in this check. It
	// is not tried again for each service, which could lock the account.
	refused := map[string]bool{}
	wait := 0
	if c.Wait != nil {
		wait = c.Wait(ctx, s)
	}
	for _, image := range d.Images {
		was := before[image.Service]
		// What was found before a deploy says nothing of what it started.
		if was.Image != image.Reference || old.Deploy != d.ID {
			was = Service{}
		}
		next := Service{Service: image.Service, Image: image.Reference}
		key := d.Host + " " + registry(image.Reference)
		c.mu.Lock()
		failed, logins := c.failed[key], c.logins
		c.mu.Unlock()
		tagged, _, pinned := registrycheck.Pin(image.Reference)
		switch {
		case pinned && tagged == "":
			next.State, next.Reason = CannotTell, reasons[agentapi.UpdateReason_UPDATE_REASON_PINNED]
		// An update pulls no pinned image anyway, so the policy says no more.
		case image.Never && !pinned:
			next.State, next.Reason = CannotTell, "the service is set to never pull"
			if image.Earlier {
				next.Reason = ReasonEarlier
			}
		case refused[key]:
			next.State, next.Reason = CannotTell, reasons[loginRefused]
		case !asked && now.Before(failed.until):
			// The registry is left alone, and what was known of it stays.
			next = was
			if next.State == "" {
				next = Service{Service: image.Service, Image: image.Reference, State: CannotTell, Reason: reasons[failed.reason]}
			}
			if failed.until.Before(r.Due) {
				r.Due = failed.until
			}
		default:
			request := &agentapi.CheckImageUpdateRequest{Stack: s.Name, Service: image.Service, Reference: image.Reference}
			if was.State == Available || was.State == Current || was.State == PinOutdated {
				request.KnownDigest, request.KnownImageId = was.Digest, was.ImageID
			}
			ask, cancel := context.WithTimeout(ctx, askTimeout)
			answer, err := c.source.Ask(ask, d.Host, request)
			cancel()
			if ctx.Err() != nil {
				return ctx.Err() // a stopping Brine learns nothing
			}
			if errors.Is(err, ErrUnsupported) {
				r.Note, r.Services = "The host's agent has no deploy access, so it cannot check for updates.", nil
				return c.keep(s, r, turned)
			}
			if errors.Is(err, ErrLogins) {
				r.Note, r.Services = "The saved registry logins cannot be read, so no registry was asked.", nil
				return c.keep(s, r, turned)
			}
			if err != nil {
				r.Note, r.Services, r.Due = "The host could not be asked.", nil, now.Add(retrySoon)
				if old.Deploy == d.ID {
					r.Services = old.Services // as of when each was asked
				}
				return c.keep(s, r, turned)
			}
			refused[key] = c.noteRegistry(key, answer.GetReason(), logins) && answer.GetReason() == loginRefused
			next.Digest, next.ImageID = answer.GetDigest(), answer.GetImageId()
			switch answer.GetState() {
			case agentapi.UpdateState_UPDATE_STATE_UNCHANGED:
				next = was
			case agentapi.UpdateState_UPDATE_STATE_CURRENT:
				next.State = Current
			case agentapi.UpdateState_UPDATE_STATE_AVAILABLE, agentapi.UpdateState_UPDATE_STATE_PIN_OUTDATED:
				next.State, next.Since = Available, &now
				if answer.GetState() == agentapi.UpdateState_UPDATE_STATE_PIN_OUTDATED {
					next.State = PinOutdated
				}
				if was.State == next.State && was.Digest == next.Digest {
					next.Since = was.Since
				}
			case agentapi.UpdateState_UPDATE_STATE_NOT_RUNNING:
				next.State = NotRunning
			default:
				next.State, next.Reason = CannotTell, reasonText(answer.GetReason(), answer.GetNotSent())
			}
			next.Checked = &now
		}
		// Since is older than this check for what was found before.
		first := now
		if next.Since != nil {
			first = *next.Since
		}
		c.see(image.Reference, next.Digest, first)
		if next.State != NotRunning {
			c.versions(ctx, s, d.Host, image, wait, asked, turned, refused)
			if ctx.Err() != nil {
				return ctx.Err()
			}
		}
		r.Services = append(r.Services, next)
	}
	c.mu.Lock()
	dropped := c.turned != turned
	c.mu.Unlock()
	if !dropped {
		c.publish(ctx, s, d.Images, &r)
	}
	return c.keep(s, r, turned)
}

// reasonText says why a host could not tell. Of notSent only what
// host.LoginBlock knows is repeated.
func reasonText(reason agentapi.UpdateReason, notSent string) string {
	text := reasons[reason]
	if why := host.LoginBlock(notSent); why != nil {
		text += ": " + why.Error()
	}
	if text == "" {
		return "the host gave no clear answer"
	}
	return text
}

var reasons = map[agentapi.UpdateReason]string{
	agentapi.UpdateReason_UPDATE_REASON_PINNED:          "pinned to a digest",
	agentapi.UpdateReason_UPDATE_REASON_LOCAL_IMAGE:     "the image was built or loaded on the host",
	agentapi.UpdateReason_UPDATE_REASON_LOGIN_REQUIRED:  "the registry needs a login, or has no such repository",
	agentapi.UpdateReason_UPDATE_REASON_NOT_FOUND:       "the registry does not have this tag",
	agentapi.UpdateReason_UPDATE_REASON_RATE_LIMITED:    "the registry's rate limit is reached",
	agentapi.UpdateReason_UPDATE_REASON_NO_ANSWER:       "the registry did not answer",
	agentapi.UpdateReason_UPDATE_REASON_NO_PLATFORM:     "the registry has no image for this platform",
	agentapi.UpdateReason_UPDATE_REASON_ENGINE:          "the engine could not say where the image came from",
	agentapi.UpdateReason_UPDATE_REASON_LOGIN_NO_ACCESS: "the saved login has no access to this repository, or there is none",
	loginRefused: "the registry refused the saved login",
	agentapi.UpdateReason_UPDATE_REASON_LOGIN_NOT_SENT: "the saved login was not sent",
	agentapi.UpdateReason_UPDATE_REASON_PRIVATE_TOKENS: "the registry's token service is at a private address, which is not asked",
	agentapi.UpdateReason_UPDATE_REASON_TAG_UNCLEAR:    "the tag cannot be read as a version",
	agentapi.UpdateReason_UPDATE_REASON_TOO_MANY_TAGS:  "the repository has too many tags to list",
}

// Passing reports whether a service's reason for not telling ends by itself: the
// registry did not answer, or is asked too often.
func (s Service) Passing() bool { return passing(s.Reason) }

// Passing is Service.Passing for its versions.
func (v Version) Passing() bool { return passing(v.Reason) }

func passing(reason string) bool {
	return reason == reasons[agentapi.UpdateReason_UPDATE_REASON_RATE_LIMITED] || reason == reasons[agentapi.UpdateReason_UPDATE_REASON_NO_ANSWER]
}

const loginRefused = agentapi.UpdateReason_UPDATE_REASON_LOGIN_REFUSED

// registry is who a check of ref asks, as saved logins name it.
func registry(ref string) string { return host.LoginRegistry(host.Docker, ref) }

// noteRegistry keeps what the registry answered to a question that began when
// logins was c.logins. An answer to one from before a login changed says nothing
// of the login there is now, and is not kept.
func (c *Checker) noteRegistry(key string, reason agentapi.UpdateReason, logins int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if logins != c.logins {
		return false
	}
	f := c.failed[key]
	switch reason {
	case loginRefused:
		// Trying it again soon changes nothing until the owner does.
		c.failed[key] = failure{until: c.now().Add(maxBackoff), reason: reason}
	case agentapi.UpdateReason_UPDATE_REASON_NO_ANSWER, agentapi.UpdateReason_UPDATE_REASON_RATE_LIMITED:
		// Several services of one pass are one failure.
		if c.now().Before(f.until) {
			return true
		}
		c.failed[key] = failure{count: f.count + 1, until: c.now().Add(min(backoff<<min(f.count, 10), maxBackoff)), reason: reason}
	default:
		delete(c.failed, key)
	}
	return true
}

// LoginChanged has the registry asked again when its stacks are next due.
func (c *Checker) LoginChanged(registry string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.logins++
	maps.DeleteFunc(c.failed, func(key string, _ failure) bool { return strings.HasSuffix(key, " "+registry) })
	// A listing made with the old login, or without one, says nothing now.
	c.forgetVersions(registry)
	if err := c.save(); err != nil {
		log.Printf("update checks: %v", err)
	}
}

func (c *Checker) publish(ctx context.Context, s Stack, images []Image, r *Result) {
	c.publishVersions(ctx, s, images, r)
	if c.Publish == nil {
		return
	}
	for _, service := range r.Services {
		pinned := service.State == PinOutdated
		if (service.State != Available && !pinned) || service.Digest == "" {
			continue
		}
		key := service.Digest
		if pinned {
			key = "pin " + key
		}
		if slices.Contains(r.Notified, key) {
			continue
		}
		if err := c.Publish(ctx, s, service.Digest, pinned); err != nil {
			notTold(s, err)
			continue
		}
		r.notified(key)
	}
}

// publishVersions tells of each later version once.
func (c *Checker) publishVersions(ctx context.Context, s Stack, images []Image, r *Result) {
	if c.PublishVersion == nil {
		return
	}
	for _, image := range images {
		if !slices.ContainsFunc(r.Services, func(x Service) bool { return x.Service == image.Service && x.State != NotRunning }) {
			continue
		}
		c.mu.Lock()
		found := c.attach(s.Host, image)
		c.mu.Unlock()
		if found == nil || found.State != Available {
			continue
		}
		ref, tag, _ := Tagged(image.Reference)
		repository := strings.TrimSuffix(ref, tag)
		for _, newer := range found.Newer {
			version := repository + newer.Tag
			if slices.Contains(r.Notified, "version "+version) {
				continue
			}
			if err := c.PublishVersion(ctx, s, version); err != nil {
				notTold(s, err)
				continue
			}
			r.notified("version " + version)
		}
	}
}

func (r *Result) notified(key string) {
	r.Notified = append(r.Notified, key)
	r.Notified = r.Notified[max(0, len(r.Notified)-maxNotified):]
}

func (c *Checker) keep(s Stack, r Result, turned int) error {
	r.Created, r.Host = s.Created, s.Host
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return c.err
	}
	// The setting changed while this was asked: what it forgot stays forgotten.
	if c.turned != turned {
		return nil
	}
	c.st.Stacks[s.ID] = r
	return c.save()
}

// save replaces the file; c.mu is held.
func (c *Checker) save() error {
	data, err := json.Marshal(c.st)
	if err != nil {
		return err
	}
	if err := ownerfile.Replace(c.path, data); err != nil {
		return fmt.Errorf("save update checks: %w", err)
	}
	return nil
}

// ErrNobodyToTell is what Publish and PublishVersion answer while nothing takes
// events. What was found is told once something does.
var ErrNobodyToTell = errors.New("nothing takes events now")

func notTold(s Stack, err error) {
	if !errors.Is(err, ErrNobodyToTell) {
		log.Printf("update event of %s: %v", s.Name, err)
	}
}
