package web

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/legacybroker"
	"github.com/umayr/brine/internal/secretbroker"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/secrets"
)

// brokerMigratable is true for a stack the retired broker still protects.
func (h *Handler) brokerMigratable(stack string) bool {
	if h.legacy == nil || h.brokerMigrations == nil {
		return false
	}
	protected, err := h.legacy.Protected(stack)
	return err == nil && protected
}

// brokerForm bounds and checks a form: only the listed fields, each once.
func brokerForm(r *http.Request, w http.ResponseWriter, keys ...string) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if r.URL.RawQuery != "" || r.ParseForm() != nil {
		return false
	}
	allowed := map[string]bool{"_csrf": true}
	for _, k := range keys {
		allowed[k] = true
	}
	for k, v := range r.PostForm {
		if !allowed[k] || len(v) != 1 {
			return false
		}
	}
	return true
}

type brokerMigrationSecret struct {
	Name, Connection, Reference, Problem string
	binding                              secretfiles.Binding
}

type brokerMigrationReview struct {
	Name, CSRF   string
	Registration string
	Secrets      []brokerMigrationSecret
	Removal      string
	// ByLabels says why the down runs by the stack's labels, without the
	// project, as brokerDown sends it then; empty when it uses the project.
	ByLabels string
	Digest   string
	Blocked  []string
	// Remove* are the review of removing the stack instead: every registration
	// the broker holds for it, and what refuses a removal.
	Registrations []string
	RemoveDigest  string
	RemoveBlocked []string
	// Done is set after a completed migration, Removed after a removal.
	Done, Removed bool
}

type secretFileSupport interface {
	SecretFilesSupported(context.Context) (bool, error)
}

// brokerMigrationReviewFor reads everything the review shows. It never changes
// anything: the removal list is Dill's own dry run.
func (h *Handler) brokerMigrationReviewFor(ctx context.Context, name string) (*brokerMigrationReview, secretbroker.Scope, bool) {
	d := &brokerMigrationReview{Name: name}
	block := func(format string, a ...any) { d.Blocked = append(d.Blocked, fmt.Sprintf(format, a...)) }
	stack, err := h.store.Get(name)
	if err != nil || !h.brokerMigratable(name) || h.secrets == nil || h.agent == nil {
		return nil, secretbroker.Scope{}, false
	}
	var scope secretbroker.Scope
	scopes, err := h.legacy.Scopes(name)
	for _, s := range scopes {
		d.Registrations = append(d.Registrations, s.RegistrationID)
	}
	slices.Sort(d.Registrations)
	switch {
	case err != nil:
		d.Registrations = nil
		d.RemoveBlocked = append(d.RemoveBlocked, "The broker's registration state could not be read.")
		block("The broker's registration state could not be read.")
	case len(scopes) == 0:
		d.RemoveBlocked = append(d.RemoveBlocked, "The broker has no registration recorded for this stack.")
		block("The broker has no registration recorded for this stack.")
	case len(scopes) != 1:
		block("This stack has %d broker registrations; only a single registration can be migrated, and the broker is going away. Remove the stack and create it again with managed secrets.", len(scopes))
	default:
		scope = scopes[0]
		d.Registration = scope.RegistrationID
	}
	if stack.Host != "" || stack.RemoteGit != nil {
		block("This stack deploys to a host. Broker stacks ran on this machine only.")
		d.RemoveBlocked = append(d.RemoveBlocked, "This stack deploys to a host. Delete it from the stack page instead.")
	}
	if scope.RegistrationID != "" {
		snapshot, err := h.legacy.Load(scope)
		if err != nil {
			block("The broker's saved references could not be read.")
		}
		var connections []string
		if h.secrets.Providers != nil {
			for _, c := range h.secrets.Providers.ManagedConnections() {
				connections = append(connections, c.ID)
			}
		}
		current, _ := h.secrets.Store.Load(name)
		for _, b := range snapshot.Bindings {
			row := brokerMigrationSecret{Name: b.Name, Connection: b.ConnectionID}
			var mapped bool
			if row.binding, mapped = managedBinding(b); !mapped {
				row.Problem = "A local file reference cannot be carried over. Change the stack's source to read this secret from a Vault or Infisical reference, then run the migration again, or remove the stack."
			}
			if row.Problem == "" {
				row.Reference = bindingReference(row.binding)
				switch existing, ok := current.Bindings[b.Name]; {
				case !secretfiles.ValidName(b.Name):
					row.Problem = "The name is not valid for a managed secret."
				case !slices.Contains(connections, b.ConnectionID):
					row.Problem = "No provider connection with this ID is configured."
				case ok && !sameBinding(existing, row.binding):
					row.Problem = "A different managed binding with this name already exists."
				}
			}
			if row.Problem != "" {
				block("%s: %s", b.Name, row.Problem)
			}
			d.Secrets = append(d.Secrets, row)
		}
	}
	if engine, ok := h.agent.Engine().(secretFileSupport); !ok {
		block("This engine cannot be checked for secret file support.")
	} else if supported, err := engine.SecretFilesSupported(ctx); err != nil || !supported {
		block("Secret files need a rootful engine that does not remap user namespaces. This engine is not, or did not say, so the stack stays on the broker and nothing is removed.")
	}
	switch removal, byLabels, err := h.brokerRemovalPlan(ctx, stack.Name); {
	case errors.Is(err, hostdeploy.ErrNotDeployedByBrine):
		const why = "Brine did not deploy this stack's containers, so it does not remove them here."
		block(why)
		d.RemoveBlocked = append(d.RemoveBlocked, why)
	case err != nil:
		block("Dill could not list what a removal would do.")
		d.RemoveBlocked = append(d.RemoveBlocked, "Dill could not list what a removal would do.")
	default:
		if d.Removal, d.ByLabels = removal, byLabels; len(d.Removal) > 4096 {
			d.Removal = d.Removal[:4096] + "…"
		}
	}
	d.Digest = d.digest()
	d.RemoveDigest = d.removeDigest()
	return d, scope, true
}

// digest binds a confirmation to what was shown: the registration, each
// reference and Dill's removal list. Its prefix keeps it apart from removeDigest.
func (d *brokerMigrationReview) digest() string {
	h := sha256.New()
	fmt.Fprintf(h, "migrate\x00%s\x00%s\x00%s\x00%s\x00", d.Name, d.Registration, d.Removal, d.ByLabels)
	for _, row := range d.Secrets {
		fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s\x00", row.Name, row.Connection, row.Reference, row.Problem)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// removeDigest binds a removal to the stack, every registration it records and
// Dill's removal list. It differs from the migration digest so neither form can
// confirm the other.
func (d *brokerMigrationReview) removeDigest() string {
	h := sha256.New()
	fmt.Fprintf(h, "remove\x00%s\x00%s\x00%s\x00", d.Name, d.Removal, d.ByLabels)
	for _, id := range d.Registrations {
		fmt.Fprintf(h, "%s\x00", id)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// removalFinished reads the engine: the containers count as removed only when
// none labelled with this stack remain. Dill's label-only down removes them but
// exits with an error when it keeps the stack network, so its exit status and
// text say nothing either way. A read that fails, or an unknown process outcome,
// is not removed.
// brokerRemovalPlan is what Brine's own agent says the down that migrating or
// removing the stack sends would remove, a line a change: with the broker's
// labels acknowledged, as brokerDown sends it, and why it runs by labels when
// it does. Nothing is saved or sent.
func (h *Handler) brokerRemovalPlan(ctx context.Context, name string) (removal, byLabels string, err error) {
	in, err := h.automateInput(ctx, name, "broker review", hostdeploy.ActionDown, "", nil)
	if err != nil {
		return "", "", err
	}
	rec, err := h.hostDeploy.PreviewBrokerRemoval(ctx, in)
	if err != nil {
		return "", "", err
	}
	plan, err := hostdeploy.PlanOf(rec)
	if err != nil {
		return "", "", err
	}
	var lines []string
	for _, ch := range plan.GetChanges() {
		res := ch.GetResource()
		lines = append(lines, strings.TrimSpace(ch.GetVerb()+" "+res.GetKind()+" "+res.GetName()))
	}
	return strings.Join(lines, "\n"), fallbackText(rec.Fallback), nil
}

// brokerDown takes the stack down through Brine's own agent for the broker's
// migration or removal: planned and applied once, recorded in its History,
// with the broker's labels acknowledged, and by its labels when its project
// cannot be used, since the person typed the stack's name in the broker's
// review. It reports whether the down succeeded.
func (h *Handler) brokerDown(ctx context.Context, name, actor string) bool {
	in, err := h.automateInput(ctx, name, "broker: "+actor, hostdeploy.ActionDown, name, nil)
	var out hostdeploy.AutomateResult
	if err == nil {
		out, err = h.hostDeploy.RemoveForBroker(ctx, in)
	}
	rec := out.Record
	ok := err == nil && out.Sent && rec != nil && rec.Final() && rec.Outcome == hostdeploy.OutcomeSucceeded
	if !ok {
		log.Printf("broker: the down of %q was refused, failed or is unknown; its History says which", name)
	}
	return ok
}

// removalFinished checks that the down left no container of the stack.
func (h *Handler) removalFinished(ctx context.Context, name string, downOK bool) bool {
	if !downOK {
		return false
	}
	list, err := h.agent.Engine().ListContainers(ctx)
	if err != nil {
		return false
	}
	return !slices.ContainsFunc(list, func(c engine.ContainerInfo) bool { return c.Labels["dill.stack"] == name })
}

// managedBinding maps a broker reference to a managed binding. Version zero
// means the current version in both, so it stays zero. A local file reference
// has no managed equivalent.
func managedBinding(b secretbroker.Binding) (secretfiles.Binding, bool) {
	switch b.Kind {
	case secretbroker.ProviderVault:
		return secretfiles.Binding{Connection: b.ConnectionID, Kind: secrets.KindVault, Path: b.Vault.Path, Key: b.Vault.Property, Revision: uint64(b.Vault.Version)}, true
	case secretbroker.ProviderInfisical:
		return secretfiles.Binding{Connection: b.ConnectionID, Kind: secrets.KindInfisical, Folder: b.Infisical.Folder, Key: b.Infisical.Key, Revision: uint64(b.Infisical.Version)}, true
	}
	return secretfiles.Binding{}, false
}

func sameBinding(a, b secretfiles.Binding) bool {
	return a.Connection == b.Connection && a.Kind == b.Kind && a.Path == b.Path && a.Folder == b.Folder && a.Key == b.Key && a.Revision == b.Revision
}

// brokerMigration shows the review. It reads and removes nothing.
func (h *Handler) brokerMigration(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.migrationOwner(r) {
		http.Error(w, "Browser authentication required", http.StatusForbidden)
		return
	}
	name := chi.URLParam(r, "name")
	unlock, ok := h.admitStack(w, r, name)
	if !ok {
		return
	}
	defer unlock()
	d, _, ok := h.brokerMigrationReviewFor(r.Context(), name)
	if !ok {
		http.Error(w, "Stack unavailable", http.StatusNotFound)
		return
	}
	d.CSRF = h.auth.CSRFFor(r)
	h.renderPartial(w, r, "broker-migration", d)
}

// brokerMigrate removes the stack's containers with a reviewed Dill down,
// carries the references over as managed bindings, and records the migration.
// The only destructive step is the removal; volumes and images are kept.
func (h *Handler) brokerMigrate(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.migrationOwner(r) {
		http.Error(w, "Browser authentication required", http.StatusForbidden)
		return
	}
	if !brokerForm(r, w, "confirm", "review") {
		http.Error(w, "Invalid migration", http.StatusBadRequest)
		return
	}
	name := chi.URLParam(r, "name")
	unlock, ok := h.admitStack(w, r, name)
	if !ok {
		return
	}
	defer unlock()
	ctx, cancel := httpx.Detached(r.Context(), h.deployTimeout)
	defer cancel()
	d, scope, ok := h.brokerMigrationReviewFor(ctx, name)
	if !ok {
		http.Error(w, "Stack unavailable", http.StatusNotFound)
		return
	}
	if len(d.Blocked) > 0 {
		h.renderAlert(w, "error", "This stack cannot be migrated:\n"+strings.Join(d.Blocked, "\n")+"\nNothing was removed.")
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.PostForm.Get("review")), []byte(d.Digest)) != 1 {
		h.renderAlert(w, "error", "The review changed since it was shown. Nothing was removed. Reload the review and check it again.")
		return
	}
	if r.PostForm.Get("confirm") != name {
		h.renderAlert(w, "error", "Type the stack name exactly to confirm. Nothing was removed.")
		return
	}
	lease, release, leased := h.auth.SubmissionLease(r)
	if !leased || lease.Err() != nil {
		http.Error(w, "Session unavailable", http.StatusForbidden)
		return
	}
	defer release()
	stack, err := h.store.Get(name)
	if err != nil {
		http.Error(w, "Stack unavailable", http.StatusNotFound)
		return
	}
	if !h.removalFinished(ctx, name, h.brokerDown(ctx, stack.Name, h.auth.User(r))) {
		h.renderAlert(w, "error", "Removing the containers failed or could not be confirmed, so the stack stays on the broker. Nothing was migrated.")
		return
	}
	actor := h.auth.User(r)
	for _, row := range d.Secrets {
		snapshot, err := h.secrets.Store.Load(name)
		if err != nil {
			h.renderAlert(w, "error", "The containers were removed, but the bindings could not be saved. Run the migration again to finish.")
			return
		}
		if existing, ok := snapshot.Bindings[row.Name]; ok && sameBinding(existing, row.binding) {
			continue
		}
		binding := row.binding
		if err := h.secrets.Store.Set(name, row.Name, snapshot.Revision, actor, &binding); err != nil {
			h.renderAlert(w, "error", "The containers were removed, but binding "+row.Name+" could not be saved. Run the migration again to finish.")
			return
		}
	}
	names := make([]string, 0, len(d.Secrets))
	for _, row := range d.Secrets {
		names = append(names, row.Name)
	}
	record := legacybroker.Record{Stack: name, Actor: actor, At: time.Now().UTC(), Secrets: len(names), Bindings: names}
	if err := h.brokerMigrations.Save([]string{scope.RegistrationID}, record); err != nil {
		h.renderAlert(w, "error", "The containers were removed and the bindings saved, but the migration could not be recorded. Run it again to finish.")
		return
	}
	d.Done = true
	// The result replaces the whole review: no form, typed name or header remains.
	w.Header().Set("HX-Retarget", "#broker-migration")
	w.Header().Set("HX-Reswap", "innerHTML")
	h.renderPartial(w, r, "broker-migration", d)
}

// migrationOwner is true only for the owner's browser session.
func (h *Handler) migrationOwner(r *http.Request) bool {
	return h.auth != nil && auth.CookieAuthenticated(r) && auth.IsOwner(r)
}
