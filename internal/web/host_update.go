package web

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/distribution/reference"

	dill "github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hostengine"
	"github.com/umayr/brine/internal/store"
)

// An update pulls the images on the stack's host through its agent, then plans
// with pull policy never, so the review shows exactly what will change and an
// apply pulls nothing. Nothing is recreated before the review is applied.

// PullError is an update stopped at an image, before any plan. Unknown is set
// when whether the image was pulled is not known, and Login when the registry
// definitely refused for a missing or wrong login.
type PullError struct {
	Image   string
	Unknown bool
	Login   bool
	// Registry is who was asked, where that is known. Saved and Given say which
	// login was used, if any.
	Registry     string
	Saved, Given bool
	// NotSent is why the host did not send the saved login, so nothing was pulled.
	NotSent error
}

// Refusal says which registry refused, and whether a saved login was used.
func (e *PullError) Refusal() string {
	who := cmp.Or(e.Registry, "the registry")
	switch {
	case e.Saved:
		return who + " refused the saved login, or it has no access to this image"
	case e.Given:
		return who + " refused the login you gave, or it has no access to this image; no saved login was used"
	}
	return who + " refused it, and no saved login was used"
}

func (e *PullError) Error() string {
	if e.NotSent != nil {
		return "the login for " + cmp.Or(e.Registry, "the registry of "+e.Image) + " was not sent: " + e.NotSent.Error()
	}
	if e.Login {
		return "the pull of " + e.Image + " was refused: " + e.Refusal()
	}
	if e.Unknown {
		return "the pull of " + e.Image + " could not be confirmed"
	}
	return "the pull of " + e.Image + " failed"
}

// ErrRegistryLogin refuses credentials that are not for the registry of an
// image the update pulls. Nothing is pulled.
var ErrRegistryLogin = errors.New("registry credentials need a registry named by one of the images, a username and a password or token; Docker Hub is not accepted")

// PlatformNeverError refuses an update that could only pull as it applies, for
// a service's platform, while another service must never be pulled: that pull
// policy would be overridden for every service.
type PlatformNeverError struct{ Platform, Never []string }

func (e *PlatformNeverError) Error() string {
	return "platform set by " + strings.Join(e.Platform, ", ") + "; pull policy never on " + strings.Join(e.Never, ", ")
}

// PlatformLoginError refuses an update that could only pull as it applies, for
// a service's platform, while an image needs a login: an agent that cannot pull
// a platform is older than saved logins, so a review of it could never be
// applied.
type PlatformLoginError struct{ Platform, Login []string }

func (e *PlatformLoginError) Error() string {
	return "platform set by " + strings.Join(e.Platform, ", ") + "; registry login needed by " + strings.Join(e.Login, ", ") +
		"; pull the images on the host first, then deploy"
}

// imageAccessTimeout bounds each question about whether an image needs a login.
const imageAccessTimeout = 30 * time.Second

// loginNeeded names the services and jobs whose image the host's engine cannot
// read without a login. An image nothing clear is known about counts only when
// a login was given for its registry.
func loginNeeded(ctx context.Context, host *hostengine.Engine, pulls hostdeploy.UpdatePulls, logins []engine.RegistryPullCredentials) []string {
	var out []string
	for _, ref := range pulls.Refs() {
		probe, cancel := context.WithTimeout(ctx, imageAccessTimeout)
		access := host.CheckImageAccess(probe, ref)
		cancel()
		given := slices.ContainsFunc(logins, func(c engine.RegistryPullCredentials) bool { return c.Registry == registryOf(ref) })
		if access == engine.ImageAccessLoginRequired || (access == engine.ImageAccessUnknown && given) {
			out = append(out, pulls.Users[ref]...)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// UpdateReview is an update that was pulled, where it could be, and planned.
type UpdateReview struct {
	Record *hostdeploy.Record
	Pulls  hostdeploy.UpdatePulls
	// Unsettled: the last deploy did not succeed, so a plan without changes does
	// not mean the stack is up to date.
	Unsettled bool
}

// updateDiscover asks the host, without saving anything, what an update would
// pull. The plan's checks, an unresolved request among them, apply before any
// image is fetched. rec is that plan.
func (h *Handler) updateDiscover(ctx context.Context, name, actor string, notes *[]string) (in hostdeploy.PlanInput, pulls hostdeploy.UpdatePulls, rec *hostdeploy.Record, err error) {
	var none hostdeploy.UpdatePulls
	// An update pulls before its plan is seen, and with saved logins, so nothing
	// that only an agent has named is pulled, for a person neither.
	if err := cmp.Or(h.hostDeploy.NotMoving(ctx, name), h.hostDeploy.AgentSourceHeld(name)); err != nil {
		return in, none, nil, err
	}
	in, _, err = h.deploys.Input(ctx, name, actor, hostdeploy.ActionUpdate, "", nil)
	if err != nil {
		return in, none, nil, err
	}
	stack, err := h.store.Get(name)
	if err != nil {
		return in, none, nil, err
	}
	if notes != nil {
		if in.Source, err = h.deploys.Source(ctx, stack, notes); err != nil {
			return in, none, nil, fmt.Errorf("%w: %v", deploys.ErrSource, err)
		}
	}
	// A plain up, so that the plan reports each image's own pull policy.
	probe := in
	probe.Transient, probe.Action = true, hostdeploy.ActionUp
	rec, err = h.hostDeploy.Plan(ctx, probe)
	if err != nil {
		return in, none, nil, err
	}
	plan, err := hostdeploy.PlanOf(rec)
	if err != nil {
		return in, none, nil, err
	}
	support, err := h.hostDeploy.Supports(ctx, in.Host)
	if err != nil {
		return in, none, nil, err
	}
	pulls, err = hostdeploy.PullsOf(plan, support.PullPlatform)
	if err != nil {
		return in, none, nil, err
	}
	// A draft may have been accepted before the source was read.
	if err := cmp.Or(h.hostDeploy.NotMoving(ctx, name), h.hostDeploy.AgentSourceHeld(name)); err != nil {
		return in, none, nil, err
	}
	return in, pulls, rec, nil
}

func registryOf(ref string) string {
	named, err := reference.ParseNormalizedNamed(ref)
	if err != nil {
		return ""
	}
	return reference.Domain(named)
}

// checkLogins refuses, before anything is pulled, a login that no image of the
// update can take.
func checkLogins(images []string, logins []engine.RegistryPullCredentials) error {
	seen := map[string]bool{}
	for _, login := range logins {
		if seen[login.Registry] || !slices.ContainsFunc(images, func(ref string) bool {
			return registryOf(ref) == login.Registry && engine.ValidRegistryPull(ref, login)
		}) {
			return ErrRegistryLogin
		}
		seen[login.Registry] = true
	}
	return nil
}

// updatePlan pulls the images and saves the plan to review. Where the agent
// cannot pull a platform the project sets, nothing is pulled beforehand: the
// plan pulls when it is applied, unless a service's policy is never or an image
// needs a login, which refuse the update. Any pull that does not finish stops
// the update before the plan.
func (h *Handler) updatePlan(ctx context.Context, in hostdeploy.PlanInput, pulls hostdeploy.UpdatePulls, logins []engine.RegistryPullCredentials, progress func(string)) (*hostdeploy.Record, error) {
	in, err := h.updateImages(ctx, in, pulls, logins, progress)
	if err != nil {
		return nil, err
	}
	return h.hostDeploy.Plan(ctx, in)
}

// updateImages pulls what an update plans with, and returns the input to plan.
func (h *Handler) updateImages(ctx context.Context, in hostdeploy.PlanInput, pulls hostdeploy.UpdatePulls, logins []engine.RegistryPullCredentials, progress func(string)) (hostdeploy.PlanInput, error) {
	if len(pulls.Platform) > 0 && len(pulls.Kept) > 0 {
		return in, &PlatformNeverError{Platform: pulls.Platform, Never: pulls.Kept}
	}
	if len(pulls.Platform) == 0 {
		if err := checkLogins(pulls.Refs(), logins); err != nil {
			return in, err
		}
		support, err := h.hostDeploy.Supports(ctx, in.Host)
		if err != nil {
			return in, err
		}
		// All of them before the first pull, so that saved logins that cannot be
		// read stop the update while nothing was pulled.
		used, err := h.updateLogins(in.Host, support, pulls.Refs(), logins)
		if err != nil {
			return in, err
		}
		host := hostengine.New(h.hostDeploy.Dir, in.Host)
		checked := map[string]bool{} // registries the host asked before their first pull
		for i, pull := range pulls.Images {
			position := fmt.Sprintf("%d of %d: %s", i+1, len(pulls.Images), pullName(pull))
			login := used[pull.Ref]
			if login != nil && login.Saved {
				progress("Pulling " + position + " with the saved login for " + login.Registry)
				login.Checked = checked[login.Registry]
				checked[login.Registry] = true
			} else {
				progress("Pulling " + position)
			}
			if err := pullImage(ctx, host, pull, login, progress); err != nil {
				if refused := (*PullError)(nil); errors.As(err, &refused) {
					refused.Registry = support.Registry(pull.Ref)
				}
				return in, err
			}
			progress("Pulled " + position)
		}
		in.Pulled = true
	} else {
		if len(logins) > 0 {
			if err := checkLogins(pulls.Refs(), logins); err != nil {
				return in, err
			}
		}
		if need := loginNeeded(ctx, hostengine.New(h.hostDeploy.Dir, in.Host), pulls, logins); len(need) > 0 {
			return in, &PlatformLoginError{Platform: pulls.Platform, Login: need}
		}
		// A login for an image that needs none has nothing to be used for.
		if len(logins) > 0 {
			return in, ErrRegistryLogin
		}
	}
	return in, nil
}

// updateLogins are the login each image is pulled with: the one given for its
// registry, or else the one saved in Brine.
func (h *Handler) updateLogins(host string, support hostdeploy.Support, refs []string, given []engine.RegistryPullCredentials) (map[string]*engine.RegistryPullCredentials, error) {
	out := map[string]*engine.RegistryPullCredentials{}
	for _, ref := range refs {
		if i := slices.IndexFunc(given, func(c engine.RegistryPullCredentials) bool { return c.Registry == registryOf(ref) }); i >= 0 {
			out[ref] = &given[i]
			continue
		}
		saved, err := h.hostDeploy.PullLogin(host, support, ref)
		if err != nil {
			return nil, err
		}
		if saved != nil {
			out[ref] = &engine.RegistryPullCredentials{Registry: saved.GetRegistry(), Username: saved.GetUsername(), Password: saved.GetPassword(), Saved: true}
		}
	}
	return out, nil
}

// pullImage makes one pull. Only progress that ended cleanly is a success.
func pullImage(ctx context.Context, host *hostengine.Engine, pull hostdeploy.Pull, login *engine.RegistryPullCredentials, progress func(string)) error {
	var stream io.ReadCloser
	var err error
	ref := pull.Ref
	switch {
	case pull.Platform != "":
		stream, err = host.PullImagePlatform(ctx, ref, pull.Platform, login)
	case login != nil:
		stream, err = host.PullImageWithRegistryCredentials(ctx, ref, *login)
	default:
		stream, err = host.PullImage(ctx, ref)
	}
	if err != nil {
		// These say the agent or engine refused, or was never reached.
		refused := errors.Is(err, cerrdefs.ErrPermissionDenied) || errors.Is(err, cerrdefs.ErrInvalidArgument) || errors.Is(err, cerrdefs.ErrNotFound) ||
			errors.Is(err, cerrdefs.ErrConflict) || (errors.Is(err, cerrdefs.ErrUnavailable) && !isReadTimeout(err))
		return &PullError{Image: ref, Unknown: !refused || errors.Is(err, hostengine.ErrResultUnknown) || ctx.Err() != nil}
	}
	defer stream.Close()
	steps := &layerProgress{emit: progress}
	failed, complete := readImagePullProgress(io.TeeReader(stream, steps))
	switch {
	case failed && steps.notSent != nil:
		return &PullError{Image: ref, NotSent: steps.notSent}
	case failed && steps.login:
		return &PullError{Image: ref, Login: true, Saved: login != nil && login.Saved, Given: login != nil && !login.Saved}
	case failed:
		return &PullError{Image: ref}
	case !complete || ctx.Err() != nil:
		return &PullError{Image: ref, Unknown: true}
	}
	return nil
}

// pullName is an image as the pages name it, with the platform a service sets.
func pullName(p hostdeploy.Pull) string {
	if p.Platform != "" {
		return p.Ref + " (" + p.Platform + ")"
	}
	return p.Ref
}

// errNotSaid stands for a reason only a newer agent knows.
var errNotSaid = errors.New("the host found it unsafe")

// layerProgress passes on the engine's steps for each layer. Only fixed status
// words and a short hex ID are repeated, never other text of the registry's.
type layerProgress struct {
	emit  func(string)
	line  []byte
	login bool // the agent reported that the registry needs a login
	// notSent is why the agent did not send the login.
	notSent error
}

func (p *layerProgress) Write(b []byte) (int, error) {
	for _, c := range b {
		if c != '\n' {
			if len(p.line) < 4096 {
				p.line = append(p.line, c)
			}
			continue
		}
		var record struct{ Status, ID, Error string }
		err := json.Unmarshal(p.line, &record)
		p.login = p.login || (err == nil && record.Error == agentapi.PullLoginText)
		if why, ok := strings.CutPrefix(record.Error, agentapi.PullNotSentText); err == nil && ok {
			p.notSent = cmp.Or(dill.LoginBlock(why), errNotSaid)
		}
		if err == nil && slices.Contains([]string{"Pulling fs layer", "Download complete", "Pull complete", "Already exists"}, record.Status) && len(record.ID) <= 64 && strings.Trim(record.ID, "0123456789abcdef") == "" {
			p.emit("  " + record.Status + " " + record.ID)
		}
		p.line = p.line[:0]
	}
	return len(b), nil
}

// UpdatePull is the first step of an update made without the page: pull, then
// plan, and save the plan to be applied by its request ID. A plan that needs a
// take-over confirmation is discarded. rollback makes the plan put the previous
// containers back if it fails, and remove makes it delete the expired snapshots
// it lists; a host that cannot do what is asked is refused before any pull.
func (h *Handler) UpdatePull(ctx context.Context, name, actor string, logins []engine.RegistryPullCredentials, rollback, remove bool) (UpdateReview, error) {
	in, pulls, probe, err := h.updateDiscover(ctx, name, actor, nil)
	if err != nil {
		return UpdateReview{}, err
	}
	if remove {
		support, err := h.hostDeploy.Supports(ctx, in.Host)
		if err != nil {
			return UpdateReview{}, err
		}
		if !support.SnapshotRemoval {
			return UpdateReview{}, hostdeploy.ErrRemovalUnsupported
		}
		in.RemoveSnapshots = hostdeploy.Must
	}
	if rollback {
		actions, err := h.hostDeploy.Actions(ctx, in.Host)
		if err != nil {
			return UpdateReview{}, err
		}
		if !slices.Contains(actions, hostdeploy.ActionRecover) {
			return UpdateReview{}, hostdeploy.ErrRollbackUnsupported
		}
		in.Rollback = hostdeploy.Must
	}
	if err := probe.ConfirmTakeOver(ctx); err != nil { // nobody here to confirm it, so nothing is pulled either
		return UpdateReview{}, err
	}
	rec, err := h.updatePlan(ctx, in, pulls, logins, func(string) {})
	if err != nil {
		return UpdateReview{}, err
	}
	if err := rec.ConfirmTakeOver(ctx); err != nil {
		_ = h.hostDeploy.Discard(name, rec.RequestID)
		return UpdateReview{}, err
	}
	return UpdateReview{Record: rec, Pulls: pulls, Unsettled: h.deploys.Unsettled(name)}, nil
}

// AutomateUnattendedUpdate is Update for triggers and schedules: it pulls on
// the stack's host, saves data as a review would, and applies, with rollback as
// the stack's setting chooses. An image that needs a login Brine has not saved
// stops it, as there is nobody to give one. It sends nothing when nothing is
// newer, or when the stack is stopped.
func (h *Handler) AutomateUnattendedUpdate(ctx context.Context, name, actor string, before func() error) (hostdeploy.AutomateResult, error) {
	st, err := h.store.Get(name)
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	if err := h.leaveStopped(ctx, st); err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	return h.automateUpdate(ctx, name, actor, nil, before)
}

// automateUpdate is AutomateUnattendedUpdate. adjust, when set, may refuse or
// change what is pulled and planned, knowing the plan of the stack as it is.
func (h *Handler) automateUpdate(ctx context.Context, name, actor string, adjust func(probe *hostdeploy.Record, in *hostdeploy.PlanInput, pulls *hostdeploy.UpdatePulls) error, before func() error) (hostdeploy.AutomateResult, error) {
	var out hostdeploy.AutomateResult
	in, pulls, probe, err := h.updateDiscover(ctx, name, actor, nil)
	if err != nil {
		return out, err
	}
	if err := probe.ConfirmTakeOver(ctx); err != nil {
		return out, err
	}
	stack, err := h.store.Get(name)
	if err != nil {
		return out, err
	}
	in.Rollback, in.RollbackBySetting = hostdeploy.MustIf(stack.AutoRollback), true
	if stack.AutoRollback {
		actions, err := h.hostDeploy.Actions(ctx, in.Host)
		if err != nil {
			return out, err
		}
		if !slices.Contains(actions, hostdeploy.ActionRecover) {
			return out, hostdeploy.ErrRollbackUnsupported
		}
	}
	in.RemoveSnapshots, in.SkipUnchanged = hostdeploy.IfSupported, true
	if adjust != nil {
		if err := adjust(probe, &in, &pulls); err != nil {
			return out, err
		}
	}
	if in, err = h.updateImages(ctx, in, pulls, nil, func(string) {}); err != nil {
		return out, err
	}
	out, err = h.hostDeploy.Automate(ctx, in, before)
	if stack.AutoRollback && !out.Sent && hostdeploy.ReasonOf(err) == hostdeploy.ReasonUnsupported {
		err = fmt.Errorf("%w: %w", hostdeploy.ErrRollbackRefused, err)
	}
	return out, err
}

// ApplyUpdate is the second step: it applies the update UpdatePull planned.
func (h *Handler) ApplyUpdate(ctx context.Context, name, actor, requestID string) (hostdeploy.AutomateResult, error) {
	in, _, err := h.deploys.Input(ctx, name, actor, hostdeploy.ActionUpdate, "", nil)
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	return h.hostDeploy.ApplyReviewed(ctx, in, requestID)
}

// DiscardUpdate forgets an update that has nothing to apply.
func (h *Handler) DiscardUpdate(stack, requestID string) { _ = h.hostDeploy.Discard(stack, requestID) }

// ---------------------------------------------------------------- page

type hostUpdateData struct {
	Stack, HostName string
	Images          []string
	// Registries are those of the images that can take credentials here, and
	// SavedLogins those pulled from with a saved login.
	Registries, SavedLogins []string
	Kept                    []string
	// Rollback and Remove are the choices made on an earlier review, carried to
	// the plan.
	Rollback, Remove, Prune string
}

// chosen reads the page's choice of rollback or of removing expired snapshots: ""
// is on where the host and the action can, and anything but "on" is off.
func chosen(choice string) hostdeploy.Choice {
	if choice == "" {
		return hostdeploy.IfSupported
	}
	return hostdeploy.MustIf(choice == "on")
}

// pulledAgain is whether an update planned again, to change its rollback, may
// keep to the images already pulled for the review it replaces.
func (h *Handler) pulledAgain(stack, host, request string, pulls hostdeploy.UpdatePulls) bool {
	if request == "" || len(pulls.Platform) > 0 {
		return false
	}
	rec, err := h.hostDeploy.Store.Load(stack, request)
	return err == nil && rec.Host == host && rec.State == hostdeploy.StateReviewed && rec.PulledFirst()
}

// updateFailure is the notice for an update that stopped before its review.
func (h *Handler) updateFailure(stack *store.Stack, err error) hostNoticeData {
	var pull *PullError
	var mixed *PlatformNeverError
	var login *PlatformLoginError
	switch {
	case errors.As(err, &login):
		return hostNoticeData{Tone: "warn", Title: "Not updated", Text: "Registry login needed by " + strings.Join(login.Login, ", ") +
			", and platform set by " + strings.Join(login.Platform, ", ") + ". Brine cannot pull for a platform, so these images could only be pulled while applying, which has no login. Nothing was pulled or recreated. Pull the images on the host first (docker login, then docker pull, with --platform where the service sets one), then Deploy."}
	case errors.As(err, &mixed):
		return hostNoticeData{Tone: "warn", Title: "Not updated", Text: "Brine cannot pull for the platform set by " + strings.Join(mixed.Platform, ", ") +
			", so those images could only be pulled while applying, which would also pull " + strings.Join(mixed.Never, ", ") +
			", set to pull policy never. Nothing was pulled or recreated."}
	case errors.As(err, &pull):
		text := "The pull of " + pull.Image + " failed. Check the image reference and, for a private registry, the credentials."
		if pull.Login || pull.NotSent != nil {
			text = sentence(pull.Error()) + "."
		} else if pull.Unknown {
			text = "The pull of " + pull.Image + " could not be confirmed. Check the images on the host before trying again."
		}
		return hostNoticeData{Tone: "err", Title: "Update stopped", Text: text + " Nothing was planned or recreated. Images pulled before this stay on the host."}
	case errors.Is(err, ErrRegistryLogin):
		return hostNoticeData{Tone: "warn", Title: "Nothing was pulled", Text: sentence(err.Error()) + "."}
	case errors.Is(err, hostdeploy.ErrNoImages), errors.Is(err, hostdeploy.ErrImageName):
		return hostNoticeData{Tone: "err", Title: "Not updated", Text: sentence(err.Error()) + ". Nothing was pulled."}
	case errors.Is(err, deploys.ErrSource):
		return hostNoticeData{Tone: "err", Title: "The source cannot be read", Text: safeError(err)}
	case errors.Is(err, deploys.ErrVariables):
		return hostNoticeData{Tone: "err", Title: "Variables unavailable", Text: "Nothing was sent."}
	case errors.Is(err, deploys.ErrEngine):
		return hostNoticeData{Tone: "warn", Title: "Engine mismatch", Text: sentence(err.Error()) + ". Nothing was sent."}
	}
	if timeout := (*hostdeploy.TimeoutError)(nil); errors.As(err, &timeout) {
		return hostNoticeData{Tone: "warn", Title: planTimeoutTitles[timeout.Phase], Text: "Nothing was planned; try again."}
	}
	return h.stackMessage(stack, err)
}

func (h *Handler) renderUpdateReview(w http.ResponseWriter, r *http.Request, stack *store.Stack, rec *hostdeploy.Record, pulls hostdeploy.UpdatePulls, notes []string) {
	d, err := reviewView(r.Context(), h, rec, h.csrf(r))
	if err != nil {
		h.hostNotice(w, r, hostNoticeData{Tone: "err", Title: "The plan cannot be shown", Text: "It was stored but could not be read back."})
		return
	}
	d.Notes, d.NeverPulled, d.PlatformServices = notes, pulls.NotPulled, pulls.Platform
	h.renderPartial(w, r, "host-review", d)
}

// hostUpdatePlan answers the Update button: the images to pull, to be started
// by the person, or the review at once when there is nothing to pull first.
func (h *Handler) hostUpdatePlan(w http.ResponseWriter, r *http.Request, stack *store.Stack) {
	var notes []string
	in, pulls, _, err := h.updateDiscover(r.Context(), stack.Name, auth.Identity(r), &notes)
	if err != nil {
		h.hostNotice(w, r, h.updateFailure(stack, err))
		return
	}
	rollback := r.PostFormValue("rollback")
	in.Rollback = chosen(rollback)
	remove := r.PostFormValue("remove")
	in.RemoveSnapshots = chosen(remove)
	prune := r.PostFormValue("prune")
	chooseServiceRemoval(&in, prune)
	if err := dataChoices(r, &in); err != nil {
		h.hostNotice(w, r, hostNoticeData{Tone: "err", Title: "Not updated", Text: sentence(err.Error()) + "."})
		return
	}
	again := h.pulledAgain(stack.Name, in.Host, r.PostFormValue("request"), pulls)
	if again || len(pulls.Images) == 0 || len(pulls.Platform) > 0 {
		var rec *hostdeploy.Record
		if again {
			in.Pulled = true
			rec, err = h.hostDeploy.Plan(r.Context(), in)
		} else {
			rec, err = h.updatePlan(r.Context(), in, pulls, nil, nil)
		}
		if err != nil {
			h.updateRefused(w, r, stack, rollback, err)
			return
		}
		h.renderUpdateReview(w, r, stack, rec, pulls, notes)
		return
	}
	d := hostUpdateData{Stack: stack.Name, HostName: h.hostName(in.Host), Kept: pulls.NotPulled, Rollback: rollback, Remove: remove, Prune: prune}
	for _, pull := range pulls.Images {
		d.Images = append(d.Images, pullName(pull))
	}
	support, err := h.hostDeploy.Supports(r.Context(), in.Host)
	if err != nil {
		h.hostNotice(w, r, h.updateFailure(stack, err))
		return
	}
	saved, err := h.updateLogins(in.Host, support, pulls.Refs(), nil)
	if err != nil {
		h.hostNotice(w, r, h.updateFailure(stack, err))
		return
	}
	for _, ref := range pulls.Refs() {
		// Nothing to type where a login is saved.
		if login := saved[ref]; login != nil {
			if !slices.Contains(d.SavedLogins, login.Registry) {
				d.SavedLogins = append(d.SavedLogins, login.Registry)
			}
			continue
		}
		registry := registryOf(ref)
		probe := engine.RegistryPullCredentials{Registry: registry, Username: "u", Password: "p"}
		if !slices.Contains(d.Registries, registry) && engine.ValidRegistryPull(ref, probe) {
			d.Registries = append(d.Registries, registry)
		}
	}
	h.renderPartial(w, r, "host-update", d)
}

// updateRefused is the notice for an update with no review, offering one without
// rollback when rollback is why.
func (h *Handler) updateRefused(w http.ResponseWriter, r *http.Request, stack *store.Stack, rollback string, err error) {
	n := h.updateFailure(stack, err)
	n.Remove = r.PostFormValue("remove")
	if rollback != "off" {
		offerWithoutRollback(&n, hostdeploy.ActionUpdate, err)
	}
	h.hostNotice(w, r, n)
}

// pagePartHeader names the line that ends the progress of a pull; the review or
// notice follows as HTML. The line is another for each answer, so that nothing a
// host says can stand for it.
const pagePartHeader = "X-Brine-Page-Part"

// hostUpdatePull pulls the images of an update, streaming progress, and ends
// with the review or with why there is none. The image list is read again from
// the host's plan: the request names no image. Leaving the page stops it.
func (h *Handler) hostUpdatePull(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.hostAccess(w, r, true)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if r.ParseForm() != nil {
		http.Error(w, "Invalid request", http.StatusBadRequest)
		return
	}
	logins, ok := pullLogins(r)
	if !ok {
		http.Error(w, "Enter both a username and a password or token for a registry, or neither.", http.StatusBadRequest)
		return
	}
	if _, deploys := h.deploys.Host(stack); !deploys {
		http.Error(w, "This stack cannot deploy. Nothing was pulled.", http.StatusConflict)
		return
	}
	ctx := r.Context()
	if len(logins) > 0 {
		if r.Header.Get("X-CSRF-Token") == "" || h.auth == nil {
			http.Error(w, "A CSRF header is required for registry credentials", http.StatusForbidden)
			return
		}
		live, release, ok := h.auth.SessionContext(r)
		if !ok {
			http.Error(w, "Sign in to use registry credentials", http.StatusForbidden)
			return
		}
		defer release()
		ctx = live
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	pagePart := rand.Text()
	w.Header().Set(pagePartHeader, pagePart)
	progress := func(line string) {
		fmt.Fprintln(w, cleanLogText(line))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}
	var notes []string
	var rec *hostdeploy.Record
	in, pulls, _, err := h.updateDiscover(ctx, stack.Name, auth.Identity(r), &notes)
	rollback := r.PostFormValue("rollback")
	if err == nil {
		in.Rollback = chosen(rollback)
		in.RemoveSnapshots = chosen(r.PostFormValue("remove"))
		chooseServiceRemoval(&in, r.PostFormValue("prune"))
		rec, err = h.updatePlan(ctx, in, pulls, logins, progress)
	}
	progress(pagePart)
	if err != nil {
		h.updateRefused(w, r, stack, rollback, err)
		return
	}
	h.renderUpdateReview(w, r, stack, rec, pulls, notes)
}

// pullLogins reads the one-time credentials of the pull form: a registry,
// username and password for each registry, left empty when not used. They are
// read from the body only, and kept nowhere.
func pullLogins(r *http.Request) ([]engine.RegistryPullCredentials, bool) {
	registries, users, passwords := r.PostForm["registry"], r.PostForm["registry_user"], r.PostForm["registry_password"]
	if len(users) != len(registries) || len(passwords) != len(registries) {
		return nil, false
	}
	for _, field := range []string{"registry", "registry_user", "registry_password"} {
		if r.URL.Query().Has(field) {
			return nil, false
		}
	}
	var out []engine.RegistryPullCredentials
	for i, registry := range registries {
		switch {
		case users[i] == "" && passwords[i] == "":
		case registry == "" || users[i] == "" || passwords[i] == "":
			return nil, false
		default:
			out = append(out, engine.RegistryPullCredentials{Registry: registry, Username: users[i], Password: passwords[i]})
		}
	}
	return out, true
}
