package deploys

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/updates"
	"github.com/umayr/brine/internal/webhooks"
)

// Whether a newer image exists. The checker (internal/updates) asks each
// stack's host; pages, the API and /metrics show what it last answered, and
// update rules act on it.

// Updates is the checker, or nil where nothing is checked.
func (s *Service) Updates() *updates.Checker {
	if s == nil {
		return nil
	}
	return s.updates
}

// CheckedUpdates is what the last check found of the stack's current deploy. ok
// is false when it was not checked.
func (s *Service) CheckedUpdates(st *store.Stack) (r updates.Result, ok bool) {
	if s.Updates() == nil {
		return r, false
	}
	return s.updates.Result(checkedStack(st))
}

// CheckUpdates checks one stack now.
func (s *Service) CheckUpdates(ctx context.Context, st *store.Stack) error {
	return s.updates.Check(ctx, checkedStack(st))
}

// startChecks opens the results of earlier checks at path.
func (s *Service) startChecks(path string) {
	s.updates = updates.Open(path, checkSource{s})
	if s.webhooks == nil {
		return
	}
	s.updates.Wait = s.ruleWait
	s.updates.Publish = func(ctx context.Context, st updates.Stack, digest string, pinned bool) error {
		// A pinned digest is its own event: an update would not fetch it.
		if pinned {
			return s.publishUpdate(ctx, st, "image.pin_outdated", digest)
		}
		return s.publishUpdate(ctx, st, "image.update_available", digest)
	}
	s.updates.PublishVersion = func(ctx context.Context, st updates.Stack, version string) error {
		return s.publishUpdate(ctx, st, "image.version_available", version)
	}
}

// publishUpdate tells the webhooks of something found for a stack, once.
func (s *Service) publishUpdate(ctx context.Context, st updates.Stack, kind, found string) error {
	hooks := s.webhooks()
	if hooks == nil {
		return updates.ErrNobodyToTell
	}
	id := webhooks.StackID(st.ID, st.Created)
	sum := sha256.Sum256([]byte(id + "\x00" + kind + "\x00" + found))
	err := hooks.Publish(ctx, webhooks.Event{ID: "evt_update_" + hex.EncodeToString(sum[:16]), SchemaVersion: 1,
		Type: kind, OccurredAt: time.Now().UTC(), Stack: webhooks.Resource{ID: id, Name: st.Name, Kind: "stack"}})
	// Published before, at another time.
	if errors.Is(err, webhooks.ErrConflict) {
		return nil
	}
	return err
}

// checkSource is what the checker reads of Brine.
type checkSource struct{ s *Service }

func (u checkSource) Stacks() ([]updates.Stack, error) {
	stacks, err := u.s.stacks.List()
	if err != nil {
		return nil, err
	}
	out := make([]updates.Stack, len(stacks))
	for i, st := range stacks {
		out[i] = checkedStack(st)
	}
	return out, nil
}

func checkedStack(st *store.Stack) updates.Stack {
	return updates.Stack{ID: st.ID, Name: st.Name, Created: st.CreatedAt, Host: st.Host}
}

func (u checkSource) Deploy(st updates.Stack) (updates.Deploy, error) {
	return u.s.DeployedImages(&store.Stack{ID: st.ID, Name: st.Name, CreatedAt: st.Created, Host: st.Host})
}

// DeployedImages are the images of the stack's newest successful deploy.
func (s *Service) DeployedImages(st *store.Stack) (updates.Deploy, error) {
	facts, err := s.Facts(st, cmp.Or(st.Host, hostdeploy.LocalHost))
	return facts.Images, err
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
		if newest == nil || r.Sent().After(newest.Sent()) {
			newest = r
		}
		if !r.Succeeded() {
			continue
		}
		var plan agentapi.DeployPlan
		if protojson.Unmarshal(r.Plan, &plan) != nil || plan.GetImages() == nil {
			continue
		}
		if deployed == nil || r.Sent().After(deployed.Sent()) {
			deployed, images = r, plan.GetImages().GetItems()
		}
		// An update applies with pull policy never, whatever the recipe says,
		// so the recipe's own is read from a deploy that pulled by it.
		if !r.PulledFirst() && (own == nil || r.Sent().After(own.Sent())) {
			own, policies = r, plan.GetImages().GetItems()
		}
	}
	if deployed == nil {
		return d
	}
	d.ID = newest.RequestID + " " + string(newest.Outcome)
	// Going back deploys with pull policy never. Whether the recipe itself says
	// so is read from the newest deploy of the source.
	earlier := wentBack(records, deployed)
	recipeNever := map[string]bool{}
	if earlier {
		var source *hostdeploy.Record
		var forward []*agentapi.PlannedImage
		for _, r := range records {
			var plan agentapi.DeployPlan
			if r.Host == host && r.Succeeded() && r.ActionName() != hostdeploy.ActionJob && !r.PulledFirst() && !wentBack(records, r) &&
				(source == nil || r.Sent().After(source.Sent())) && protojson.Unmarshal(r.Plan, &plan) == nil && plan.GetImages() != nil {
				source, forward = r, plan.GetImages().GetItems()
			}
		}
		for _, image := range forward {
			for _, service := range image.GetServices() {
				recipeNever[service] = image.GetPull() == "never"
			}
		}
	}
	never := map[string]bool{}
	for _, image := range policies {
		for _, service := range image.GetServices() {
			never[service+" "+image.GetReference()] = image.GetPull() == "never"
		}
	}
	for _, image := range images {
		for _, service := range image.GetServices() {
			held := never[service+" "+image.GetReference()]
			d.Images = append(d.Images, updates.Image{Service: service, Reference: image.GetReference(), Never: held, Earlier: earlier && held && !recipeNever[service]})
		}
	}
	slices.SortFunc(d.Images, func(a, b updates.Image) int { return strings.Compare(a.Service, b.Service) })
	return d
}

// wentBack reports whether r ran an earlier version: it went back, or restored
// data with the files of a deploy that had.
func wentBack(records []*hostdeploy.Record, r *hostdeploy.Record) bool {
	for r.GoBack == "" && r.Base != "" {
		i := slices.IndexFunc(records, func(b *hostdeploy.Record) bool { return b.RequestID == r.Base })
		if i < 0 {
			return false
		}
		r = records[i]
	}
	return r.GoBack != ""
}

func (u checkSource) Ask(ctx context.Context, host string, r *agentapi.CheckImageUpdateRequest) (*agentapi.CheckImageUpdateResponse, error) {
	client, support, err := u.agent(ctx, host)
	if err != nil {
		return nil, err
	}
	if !support.Deploy {
		return nil, updates.ErrUnsupported
	}
	if r.Login, err = u.s.Requests.CheckLogin(host, support, r.GetReference()); err != nil {
		return nil, updates.ErrLogins
	}
	answer, err := client.CheckImageUpdate(ctx, r)
	return answer, askError(err)
}

func (u checkSource) AskVersions(ctx context.Context, host string, r *agentapi.CheckImageVersionsRequest) (*agentapi.CheckImageVersionsResponse, error) {
	client, support, err := u.agent(ctx, host)
	if err != nil {
		return nil, err
	}
	if !support.Deploy {
		return nil, updates.ErrUnsupported
	}
	if r.Login, err = u.s.Requests.CheckLogin(host, support, r.GetReference()); err != nil {
		return nil, updates.ErrLogins
	}
	answer, err := client.CheckImageVersions(ctx, r)
	return answer, askError(err)
}

func (u checkSource) agent(ctx context.Context, host string) (agentapi.HostServiceClient, hostdeploy.Support, error) {
	support, err := u.s.Requests.Supports(ctx, host)
	if err != nil {
		return nil, support, updates.ErrHost
	}
	client, err := u.s.Client(host)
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
