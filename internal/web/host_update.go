package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/distribution/reference"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hostengine"
	"github.com/umayr/brine/internal/store"
)

// An update pulls the images on the stack's host through its agent, then plans
// with pull policy never, so the review shows exactly what will change and an
// apply pulls nothing. Nothing is recreated before the review is applied.

// PullError is an update stopped at an image, before any plan. Unknown is set
// when whether the image was pulled is not known.
type PullError struct {
	Image   string
	Unknown bool
}

func (e *PullError) Error() string {
	if e.Unknown {
		return "the pull of " + e.Image + " could not be confirmed"
	}
	return "the pull of " + e.Image + " failed"
}

// ErrRegistryLogin refuses credentials that are not for the registry of an
// image the update pulls. Nothing is pulled.
var ErrRegistryLogin = errors.New("registry credentials need a registry named by one of the images, a username and a password or token; Docker Hub is not accepted")

var ErrProjectImages = errors.New("Brine could not read which images this project may pull")

// PlatformNeverError refuses an update that could only pull as it applies, for
// a service's platform, while another service must never be pulled: that pull
// policy would be overridden for every service.
type PlatformNeverError struct{ Platform, Never []string }

func (e *PlatformNeverError) Error() string {
	return "platform set by " + strings.Join(e.Platform, ", ") + "; pull policy never on " + strings.Join(e.Never, ", ")
}

// UpdateReview is an update that was pulled, where it could be, and planned.
type UpdateReview struct {
	Record *hostdeploy.Record
	Pulls  hostdeploy.UpdatePulls
}

// SetServiceImages is startup-only: it replaces the project evaluation, for the
// browser fixture and tests.
func (h *Handler) SetServiceImages(fn func(context.Context, *store.Stack) (map[string]hostdeploy.ServiceImage, error)) {
	h.serviceImages = fn
}

func (h *Handler) projectImages(ctx context.Context, stack *store.Stack) (map[string]hostdeploy.ServiceImage, error) {
	if h.serviceImages != nil {
		return h.serviceImages(ctx, stack)
	}
	if h.agent == nil || h.agent.Dill() == nil {
		return nil, ErrProjectImages
	}
	found, err := h.agent.Dill().ServiceImages(ctx, stack.PklPath)
	if err != nil {
		return nil, err
	}
	out := make(map[string]hostdeploy.ServiceImage, len(found))
	for name, s := range found {
		out[name] = hostdeploy.ServiceImage(s)
	}
	return out, nil
}

// updateDiscover asks the host, without saving anything, what an update would
// pull. The plan's checks, an unresolved request among them, apply before any
// image is fetched.
func (h *Handler) updateDiscover(ctx context.Context, name, actor string, notes *[]string) (hostdeploy.PlanInput, hostdeploy.UpdatePulls, bool, error) {
	var none hostdeploy.UpdatePulls
	in, err := h.automateInput(ctx, name, actor, hostdeploy.ActionUpdate, "", nil)
	if err != nil {
		return in, none, false, err
	}
	stack, err := h.store.Get(name)
	if err != nil {
		return in, none, false, err
	}
	if notes != nil {
		if in.Source, err = h.hostSourceNoted(ctx, stack, notes); err != nil {
			return in, none, false, fmt.Errorf("%w: %v", ErrHostSource, err)
		}
	}
	probe := in
	probe.Transient = true
	rec, err := h.hostDeploy.Plan(ctx, probe)
	if err != nil {
		return in, none, false, err
	}
	plan, err := hostdeploy.PlanOf(rec)
	if err != nil {
		return in, none, false, err
	}
	services, err := h.projectImages(ctx, stack)
	if err != nil {
		return in, none, false, fmt.Errorf("%w: %v", ErrProjectImages, err)
	}
	pulls, err := hostdeploy.PullsOf(plan, services)
	if err != nil {
		return in, none, false, fmt.Errorf("%w: %v", ErrProjectImages, err)
	}
	return in, pulls, rec.TakeOver, nil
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

// updatePlan pulls the images and saves the plan to review. A project that sets
// a platform is not pulled beforehand: its plan pulls when it is applied, unless
// a service's policy is never, which refuses the update. Any pull that does not
// finish stops the update before the plan.
func (h *Handler) updatePlan(ctx context.Context, in hostdeploy.PlanInput, pulls hostdeploy.UpdatePulls, logins []engine.RegistryPullCredentials, progress func(string)) (*hostdeploy.Record, error) {
	if len(pulls.Platform) > 0 && len(pulls.Kept) > 0 {
		return nil, &PlatformNeverError{Platform: pulls.Platform, Never: pulls.Kept}
	}
	if len(pulls.Platform) == 0 {
		if err := checkLogins(pulls.Images, logins); err != nil {
			return nil, err
		}
		host := hostengine.New(h.hostDeploy.Dir, in.Host)
		for i, ref := range pulls.Images {
			position := fmt.Sprintf("%d of %d: %s", i+1, len(pulls.Images), ref)
			progress("Pulling " + position)
			if err := pullImage(ctx, host, ref, logins, progress); err != nil {
				return nil, err
			}
			progress("Pulled " + position)
		}
		in.Pulled = true
	} else if len(logins) > 0 {
		return nil, ErrRegistryLogin
	}
	return h.hostDeploy.Plan(ctx, in)
}

// pullImage makes one pull. Only progress that ended cleanly is a success.
func pullImage(ctx context.Context, host *hostengine.Engine, ref string, logins []engine.RegistryPullCredentials, progress func(string)) error {
	var stream io.ReadCloser
	var err error
	if i := slices.IndexFunc(logins, func(c engine.RegistryPullCredentials) bool { return c.Registry == registryOf(ref) }); i >= 0 {
		stream, err = host.PullImageWithRegistryCredentials(ctx, ref, logins[i])
	} else {
		stream, err = host.PullImage(ctx, ref)
	}
	if err != nil {
		// These say the agent or engine refused, or was never reached.
		refused := errors.Is(err, cerrdefs.ErrPermissionDenied) || errors.Is(err, cerrdefs.ErrInvalidArgument) || errors.Is(err, cerrdefs.ErrNotFound) ||
			errors.Is(err, cerrdefs.ErrConflict) || (errors.Is(err, cerrdefs.ErrUnavailable) && !isReadTimeout(err))
		return &PullError{Image: ref, Unknown: !refused || errors.Is(err, hostengine.ErrResultUnknown) || ctx.Err() != nil}
	}
	defer stream.Close()
	failed, complete := readImagePullProgress(io.TeeReader(stream, &layerProgress{emit: progress}))
	switch {
	case failed:
		return &PullError{Image: ref}
	case !complete || ctx.Err() != nil:
		return &PullError{Image: ref, Unknown: true}
	}
	return nil
}

// layerProgress passes on the engine's steps for each layer. Only fixed status
// words and a short hex ID are repeated, never other text of the registry's.
type layerProgress struct {
	emit func(string)
	line []byte
}

func (p *layerProgress) Write(b []byte) (int, error) {
	for _, c := range b {
		if c != '\n' {
			if len(p.line) < 4096 {
				p.line = append(p.line, c)
			}
			continue
		}
		var record struct{ Status, ID string }
		if json.Unmarshal(p.line, &record) == nil && slices.Contains([]string{"Pulling fs layer", "Download complete", "Pull complete", "Already exists"}, record.Status) && len(record.ID) <= 64 && strings.Trim(record.ID, "0123456789abcdef") == "" {
			p.emit("  " + record.Status + " " + record.ID)
		}
		p.line = p.line[:0]
	}
	return len(b), nil
}

// UpdatePull is the first step of an update made without the page: pull, then
// plan, and save the plan to be applied by its request ID. A plan that needs a
// take-over confirmation is discarded. rollback makes the plan put the previous
// containers back if it fails; a host that cannot is refused before any pull.
func (h *Handler) UpdatePull(ctx context.Context, name, actor string, logins []engine.RegistryPullCredentials, rollback bool) (UpdateReview, error) {
	in, pulls, takeOver, err := h.updateDiscover(ctx, name, actor, nil)
	if err != nil {
		return UpdateReview{}, err
	}
	if rollback {
		actions, err := h.hostDeploy.Actions(ctx, in.Host)
		if err != nil {
			return UpdateReview{}, err
		}
		if !slices.Contains(actions, hostdeploy.ActionRecover) {
			return UpdateReview{}, hostdeploy.ErrRollbackUnsupported
		}
		in.Rollback = true
	}
	if takeOver { // nobody here to confirm it, so nothing is pulled either
		return UpdateReview{}, hostdeploy.ErrNeedsTakeOver
	}
	rec, err := h.updatePlan(ctx, in, pulls, logins, func(string) {})
	if err != nil {
		return UpdateReview{}, err
	}
	if rec.TakeOver {
		_ = h.hostDeploy.Discard(name, rec.RequestID)
		return UpdateReview{}, hostdeploy.ErrNeedsTakeOver
	}
	return UpdateReview{Record: rec, Pulls: pulls}, nil
}

// ApplyUpdate is the second step: it applies the update UpdatePull planned.
func (h *Handler) ApplyUpdate(ctx context.Context, name, actor, requestID string) (hostdeploy.AutomateResult, error) {
	in, err := h.automateInput(ctx, name, actor, hostdeploy.ActionUpdate, "", nil)
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	return h.hostDeploy.ApplyReviewedUpdate(ctx, in, requestID)
}

// DiscardUpdate forgets an update that has nothing to apply.
func (h *Handler) DiscardUpdate(stack, requestID string) { _ = h.hostDeploy.Discard(stack, requestID) }

// ---------------------------------------------------------------- page

type hostUpdateData struct {
	Stack, HostName string
	Images          []string
	Registries      []string // those of the images that can take credentials
	Kept            []string
	// Rollback is the choice made on an earlier review, carried to the plan.
	Rollback string
}

// chooseRollback applies the page's choice: "" is on where the host can.
func chooseRollback(in *hostdeploy.PlanInput, choice string) {
	in.Rollback, in.RollbackIfSupported = choice == "on", choice == ""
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
	switch {
	case errors.As(err, &mixed):
		return hostNoticeData{Tone: "warn", Title: "Not updated", Text: "Brine cannot pull for the platform set by " + strings.Join(mixed.Platform, ", ") +
			", so those images could only be pulled while applying, which would also pull " + strings.Join(mixed.Never, ", ") +
			", set to pull policy never. Nothing was pulled or recreated."}
	case errors.As(err, &pull):
		text := "The pull of " + pull.Image + " failed. Check the image reference and, for a private registry, the credentials."
		if pull.Unknown {
			text = "The pull of " + pull.Image + " could not be confirmed. Check the images on the host before trying again."
		}
		return hostNoticeData{Tone: "err", Title: "Update stopped", Text: text + " Nothing was planned or recreated. Images pulled before this stay on the host."}
	case errors.Is(err, ErrRegistryLogin):
		return hostNoticeData{Tone: "warn", Title: "Nothing was pulled", Text: sentence(err.Error()) + "."}
	case errors.Is(err, ErrProjectImages):
		return hostNoticeData{Tone: "err", Title: "Not updated", Text: ErrProjectImages.Error() + ". Nothing was pulled."}
	case errors.Is(err, ErrHostSource):
		return hostNoticeData{Tone: "err", Title: "The source cannot be read", Text: safeError(err)}
	case errors.Is(err, ErrHostVariables):
		return hostNoticeData{Tone: "err", Title: "Variables unavailable", Text: "Nothing was sent."}
	case errors.Is(err, ErrHostEngine):
		return hostNoticeData{Tone: "warn", Title: "Engine mismatch", Text: sentence(err.Error()) + ". Nothing was sent."}
	}
	if timeout := (*hostdeploy.TimeoutError)(nil); errors.As(err, &timeout) {
		return hostNoticeData{Tone: "warn", Title: planTimeoutTitles[timeout.Phase], Text: "Nothing was planned; try again."}
	}
	return h.stackMessage(stack, err)
}

func (h *Handler) renderUpdateReview(w http.ResponseWriter, r *http.Request, stack *store.Stack, rec *hostdeploy.Record, pulls hostdeploy.UpdatePulls, notes []string) {
	d, err := reviewView(h, rec, h.csrf(r))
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
	chooseRollback(&in, rollback)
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
	d := hostUpdateData{Stack: stack.Name, HostName: h.hostName(in.Host), Images: pulls.Images, Kept: pulls.NotPulled, Rollback: rollback}
	for _, ref := range pulls.Images {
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
	if rollback != "off" {
		offerWithoutRollback(&n, hostdeploy.ActionUpdate, err)
	}
	h.hostNotice(w, r, n)
}

// htmlMarker ends the progress lines of a pull; the review or notice follows.
const htmlMarker = "[brine] html"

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
	if _, deploys := h.deployHost(stack); !deploys {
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
	progress := func(line string) {
		fmt.Fprintln(w, line)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}
	var notes []string
	var rec *hostdeploy.Record
	in, pulls, _, err := h.updateDiscover(ctx, stack.Name, auth.Identity(r), &notes)
	rollback := r.PostFormValue("rollback")
	if err == nil {
		chooseRollback(&in, rollback)
		rec, err = h.updatePlan(ctx, in, pulls, logins, progress)
	}
	progress(htmlMarker)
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
