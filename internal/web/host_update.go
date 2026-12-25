package web

import (
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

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

// updateFailure is the notice for an update that stopped before its review.
func (h *Handler) updateFailure(stack *store.Stack, err error) hostNoticeData {
	var pull *deploys.PullError
	var mixed *deploys.PlatformNeverError
	var login *deploys.PlatformLoginError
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
	case errors.Is(err, deploys.ErrRegistryLogin):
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
	u, err := h.deploys.Discover(r.Context(), stack.Name, auth.Identity(r), &notes)
	if err != nil {
		h.hostNotice(w, r, h.updateFailure(stack, err))
		return
	}
	rollback := updateChoices(r, u)
	if err := dataChoices(r, &u.In); err != nil {
		h.hostNotice(w, r, hostNoticeData{Tone: "err", Title: "Not updated", Text: sentence(err.Error()) + "."})
		return
	}
	h.deploys.KeepPulled(u, r.PostFormValue("request"))
	if u.In.Pulled || len(u.Pulls.Images) == 0 || len(u.Pulls.Platform) > 0 {
		rec, err := h.deploys.PlanUpdate(r.Context(), u, nil, nil)
		if err != nil {
			h.updateRefused(w, r, stack, rollback, err)
			return
		}
		h.renderUpdateReview(w, r, stack, rec, u.Pulls, notes)
		return
	}
	d := hostUpdateData{Stack: stack.Name, HostName: h.hostName(u.In.Host), Kept: u.Pulls.NotPulled, Rollback: rollback, Remove: r.PostFormValue("remove"), Prune: r.PostFormValue("prune")}
	for _, pull := range u.Pulls.Images {
		d.Images = append(d.Images, pull.Name())
	}
	if d.SavedLogins, d.Registries, err = h.deploys.Registries(r.Context(), u); err != nil {
		h.hostNotice(w, r, h.updateFailure(stack, err))
		return
	}
	h.renderPartial(w, r, "host-update", d)
}

// updateChoices puts the choices of a review's form in an update.
func updateChoices(r *http.Request, u *deploys.Update) (rollback string) {
	rollback = r.PostFormValue("rollback")
	u.In.Rollback, u.In.RemoveSnapshots = chosen(rollback), chosen(r.PostFormValue("remove"))
	chooseServiceRemoval(&u.In, r.PostFormValue("prune"))
	return rollback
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
	u, err := h.deploys.Discover(ctx, stack.Name, auth.Identity(r), &notes)
	if err == nil {
		updateChoices(r, u)
		rec, err = h.deploys.PlanUpdate(ctx, u, logins, progress)
	}
	progress(pagePart)
	if err != nil {
		h.updateRefused(w, r, stack, r.PostFormValue("rollback"), err)
		return
	}
	h.renderUpdateReview(w, r, stack, rec, u.Pulls, notes)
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
