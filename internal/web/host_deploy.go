package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/registrylogin"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// Deploying a stack to a paired host. The stack's target is the host named in
// its own record; no request can name another one. Brine keeps what it asked
// for and Dill's answers; Dill owns the plan and the outcome.

// EnableHostDeploys is startup-only. Without it, stacks cannot be given a host.
func (h *Handler) EnableHostDeploys(svc *hostdeploy.Service) {
	if svc != nil && svc.Approval == nil {
		svc.Approval = func(stack string) (*store.Approval, error) {
			st, err := h.store.Get(stack)
			if err != nil {
				return nil, err
			}
			return st.Approval, nil
		}
		svc.Changers = func(stack string) ([]string, error) { return h.store.Changers(stack) }
		svc.ChangesDeployed = func(stack string, through time.Time) error { return h.store.ChangesDeployed(stack, through) }
	}
	if svc != nil && svc.Agents == nil && h.store != nil {
		svc.Agents = h.store
	}
	if svc != nil && svc.Confined == nil && h.agent != nil && h.agent.Dill() != nil {
		svc.Confined = h.confinedSecrets
	}
	if svc != nil && svc.Current == nil {
		svc.Current = func(ctx context.Context, name string) (hostdeploy.Source, string, error) {
			st, err := h.store.Get(name)
			if err != nil {
				return hostdeploy.Source{}, "", err
			}
			source, err := h.hostSource(ctx, st)
			return source, st.EffectiveEntrypoint(), err
		}
	}
	h.hostDeploy = svc
}

// confinedSecrets is hostdeploy.Service.Confined.
func (h *Handler) confinedSecrets(ctx context.Context, name string) ([]secretfiles.Requirement, error) {
	stack, err := h.store.Get(name)
	if err != nil {
		return nil, err
	}
	grants, err := h.agent.Dill().ConfinedSecrets(ctx, stack.PklPath)
	if err != nil {
		return nil, err
	}
	out := make([]secretfiles.Requirement, len(grants))
	for i, g := range grants {
		out[i] = secretfiles.Requirement{Name: g.Name, UID: uint32(g.UID), GID: uint32(g.GID), Mode: fmt.Sprintf("%04o", g.Mode)}
	}
	return out, nil
}

func (h *Handler) hostDeployOn() bool { return h.hosts != nil && h.hostDeploy != nil }

// localDeployOn reports whether stacks on this machine deploy through Brine's
// own agent.
func (h *Handler) localDeployOn() bool {
	return h.localDeploys && h.hostDeploy != nil && h.localDeploysOff == ""
}

// SetLocalDeploysOff is startup-only: stacks on this machine cannot deploy, for
// reason, which the pages show.
func (h *Handler) SetLocalDeploysOff(reason string) { h.localDeploysOff = reason }

// localDeploysOffReason is why stacks on this machine cannot deploy, or "" when
// they can.
func (h *Handler) localDeploysOffReason() string {
	switch {
	case h.localDeployOn():
		return ""
	case h.localDeploysOff != "":
		return h.localDeploysOff
	}
	return "Brine's own agent is not running, so stacks on Brine's own host cannot deploy"
}

// EnableLocalDeploys is startup-only, after EnableHostDeploys. Local stacks then
// plan, deploy, stop and take down through Brine's own agent with the review host
// stacks use, as hostdeploy.LocalHost.
func (h *Handler) EnableLocalDeploys() { h.localDeploys = true }

// SetLocalStackData is startup-only: the folder in which Brine's own agent keeps
// each stack's bind-mounted files and the data its containers write there, so
// that the stack page can name it. Deleting a stack never removes it.
func (h *Handler) SetLocalStackData(dir string) { h.localStackData = dir }

// deployHost says which host deploys the stack, and whether it can deploy now.
// It is the one place the pages decide that: a paired host when the stack names
// one, else Brine's own agent; a stack on this machine cannot deploy while that
// agent cannot (see localDeploysOffReason).
func (h *Handler) deployHost(stack *store.Stack) (string, bool) {
	if stack.Host != "" {
		return stack.Host, h.hostDeployOn()
	}
	if h.localDeployOn() {
		return hostdeploy.LocalHost, true
	}
	return "", false
}

// deployClient reaches a host that deploys stacks, Brine's own agent included.
func (h *Handler) deployClient(id string) (agentapi.HostServiceClient, error) {
	if h.hostDeploy != nil {
		return h.hostDeploy.Dir.Client(id)
	}
	return h.hosts.dir.Client(id)
}

// mountHostDeploys registers the routes. They answer 404 while host deploys are
// off, and are always registered so the audit table is the same either way.
func (h *Handler) mountHostDeploys(r chi.Router) {
	// The output stream must not be cut by a request timeout.
	r.Post("/web/stacks/{name}/host/apply", h.hostApply)
	r.Get("/web/stacks/{name}/host/output", h.hostOutput)
	r.Post("/web/stacks/{name}/host/update-pull", h.hostUpdatePull)
	r.Group(func(r chi.Router) {
		r.Post("/web/stacks/{name}/host/plan", h.hostPlan)
		r.Post("/web/stacks/{name}/host/discard", h.hostRecordAction("discard"))
		r.Get("/web/stacks/{name}/host/review", h.hostWaiting)
		r.Post("/web/stacks/{name}/host/cancel", h.hostRecordAction("cancel"))
		r.Post("/web/stacks/{name}/host/acknowledge", h.hostRecordAction("acknowledge"))
		r.Post("/web/stacks/{name}/host/fence", h.hostRecordAction("fence"))
		r.Post("/web/stacks/{name}/host", h.hostSetTarget)
		r.Get("/web/stacks/{name}/host/status", h.hostStatus)
		r.Get("/web/stacks/{name}/host/history", h.hostHistory)
		r.Get("/web/stacks/{name}/host/snapshots", h.hostSnapshots)
		r.Get("/web/stacks/{name}/drift", h.stackDrift)
		r.Get("/web/stacks/{name}/jobs", h.stackJobs)
		r.Get("/web/stacks/{name}/volumes", h.stackVolumeNote)
	})
}

// stackVolumeNote says which volumes deleting the stack leaves behind, for the
// question asked before it.
func (h *Handler) stackVolumeNote(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.hostAccess(w, r, false)
	if !ok {
		return
	}
	if stack.Approval != nil && stack.Approval.Required {
		http.Error(w, "This stack needs a second person. Turn that off under Details before deleting it.", http.StatusConflict)
		return
	}
	host, _ := h.deployHost(stack)
	on := h.hostName(host)
	names, unknown := []string(nil), true
	if host != "" && h.hostDeploy != nil {
		names, unknown = h.hostDeploy.StackVolumes(r.Context(), host, stack.Name)
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	// The dialog offers to remove the files Brine wrote, when there are any.
	if host != "" && h.hostDeploy != nil {
		if n, err := h.hostDeploy.SecretFilesWritten(stack.Name, host); err == nil && n > 0 {
			w.Header().Set("X-Brine-Secret-Files", strconv.Itoa(n))
		}
	}
	// Said before the delete it goes with, a line for each.
	defer h.triggerNote(r.Context(), w, stack)
	if host != "" {
		defer fmt.Fprintf(w, "\nSecret files and uploaded project files stay on %s."+
			"\nImages left there stay; Teardown removes them."+
			"\nSaved data stays where the stack file's save command put it.", on)
	}
	switch {
	case host == "":
		fmt.Fprint(w, "Which volumes stay is unknown.")
	case unknown:
		fmt.Fprintf(w, "Which volumes stay on %s is unknown.", on)
	case len(names) == 0:
		fmt.Fprintf(w, "No volumes of this stack are on %s.", on)
	default:
		fmt.Fprintf(w, "These volumes stay on %s: %s.", on, strings.Join(names, ", "))
	}
}

// triggerNote adds what deleting the stack does to its schedules and triggers,
// when it has any or they cannot be read.
func (h *Handler) triggerNote(ctx context.Context, w io.Writer, stack *store.Stack) {
	if h.webhooks == nil {
		return
	}
	triggers, err := h.webhooks.Triggers(ctx)
	id := webhooks.StackID(stack.Name, stack.CreatedAt)
	if err != nil || slices.ContainsFunc(triggers, func(t webhooks.Trigger) bool { return t.StackID == id }) {
		fmt.Fprint(w, "\nIts schedules and triggers are deleted too.")
	}
}

// RemoveSecretFiles removes the secret files Brine wrote for stack on its
// host, for a delete that asked to.
func (h *Handler) RemoveSecretFiles(ctx context.Context, stack *store.Stack) error {
	host, ok := h.deployHost(stack)
	if !ok || h.hostDeploy == nil {
		return errors.New("the stack's host cannot be asked")
	}
	return h.hostDeploy.RemoveSecretFiles(ctx, stack.Name, host)
}

type stackJobsData struct {
	Jobs []string
	// Problem says why the jobs are not known. Held says that nothing evaluated
	// the recipe, because an agent wrote it.
	Problem string
	Held    bool
}

// stackJobs lists the jobs of the stack's recipe for Run job, evaluated from the
// files and variables a plan would send.
func (h *Handler) stackJobs(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.hostAccess(w, r, false)
	if !ok {
		return
	}
	var data stackJobsData
	var err error
	if h.agent == nil || h.agent.Dill() == nil {
		err = errors.New("Brine cannot evaluate recipes")
	} else {
		data.Jobs, err = h.agent.Dill().Jobs(r.Context(), stack.PklPath)
	}
	if err != nil {
		_, held := hostdeploy.HeldReason(err)
		data.Problem, data.Held = cmp.Or(held, err.Error()), held != ""
	}
	h.renderPartial(w, r, "stack-jobs", data)
}

// hostAccess lets only a signed-in account in, whose role the route already
// checked. Changes also need the browser session that passed the CSRF check; the
// same people who may run a deploy here may run it on the stack's host, and the
// metrics key never reaches these pages.
func (h *Handler) hostAccess(w http.ResponseWriter, r *http.Request, write bool) (*store.Stack, bool) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.hostDeployOn() && !h.localDeployOn() {
		http.NotFound(w, r)
		return nil, false
	}
	if !auth.Authenticated(r) {
		http.Error(w, "Authentication is required", http.StatusUnauthorized)
		return nil, false
	}
	if !auth.IsAccount(r) || (write && !auth.CookieAuthenticated(r)) {
		http.Error(w, "Only the owner, signed in with a browser session, can use host deploys", http.StatusForbidden)
		return nil, false
	}
	stack, err := h.store.Get(chi.URLParam(r, "name"))
	if err != nil {
		if errors.Is(err, store.ErrStackNotFound) {
			http.Error(w, "Stack not found", http.StatusNotFound)
		} else {
			http.Error(w, "Stack metadata unavailable", http.StatusInternalServerError)
		}
		return nil, false
	}
	return stack, true
}

// ---------------------------------------------------------------- view models

type hostField struct {
	Name, Before, After string
	Redacted            bool
}

type hostChange struct {
	Verb, Kind, Name, Service string
	External                  bool
	// Detail is why a teardown keeps a volume or a network.
	Detail string
	Fields []hostField
	// Container is the container as it is now, which only a recover's plan has.
	Container *hostContainer
}

// hostContainer tells containers of one service apart. Image is empty and
// Created zero when the engine did not say.
type hostContainer struct {
	Image, ID string
	Created   time.Time
}

// hostCommands are the commands of one job or snapshot block that differ from
// what the host last deployed or ran.
type hostCommands struct {
	Title string
	Items []*agentapi.PlannedCommand
}

// commandsOf groups a plan's commands by whose they are.
func commandsOf(plan *agentapi.DeployPlan) []hostCommands {
	var out []hostCommands
	for _, c := range plan.GetCommands().GetItems() {
		title := "job " + c.GetJob()
		if c.GetJob() == "" {
			title = "snapshot of service " + c.GetService()
		}
		i := slices.IndexFunc(out, func(g hostCommands) bool { return g.Title == title })
		if i < 0 {
			i, out = len(out), append(out, hostCommands{Title: title})
		}
		out[i].Items = append(out[i].Items, c)
	}
	return out
}

type hostHook struct {
	Phase, Job string
	Manual     bool
}

// hostOtherVolume is a volume Dill did not make, and the Compose project that
// labelled it, if one did.
type hostOtherVolume struct{ Name, Project string }

// goneService is a service that left the recipe and still has a container on
// the host. Shares names the recipe's services that mount what it mounts, which
// only a host with a newer agent reports.
type goneService struct {
	Name   string
	Shares []string
}

type hostReviewData struct {
	Stack, HostName, RequestID, Engine string
	Source, Revision, Digest           string
	Changes                            []hostChange
	// SavedLogins names the registries pulled from with a saved login.
	SavedLogins []string
	// Destination is where the stack's variables send its copies.
	Destination *stackDestination
	// Kept are resources the host leaves in place on purpose: those it plans
	// as keep, and the networks of a down.
	Kept []hostChange
	// Commands are of jobs and snapshot blocks, and CommandsUnreported that
	// the host of an up or a job run says nothing of them.
	Commands           []hostCommands
	CommandsLeftOut    uint32
	CommandsUnreported bool
	// TeardownRemovesNetworks lets a down's review say what would remove them.
	TeardownRemovesNetworks bool
	// Gone are the services a deploy's review names as no longer in the recipe,
	// and RemovesGone says it removes their containers.
	Gone        []goneService
	RemovesGone bool
	// Recreates says it recreates every container, changed or not.
	Recreates bool
	Quiet     int
	Hooks     []hostHook
	TakeOver  bool
	// Approval is set where a second person is needed.
	Approval *approvalView
	// OwnerOnly leaves out what only an owner may choose.
	OwnerOnly bool
	// What a take-over is about: resources on the host, volumes that hold
	// existing data, or volumes that could not be read.
	TakeOverResources bool
	Volumes           []string
	VolumesUnknown    bool
	// Volumes split by who made them: Dill, for an earlier stack, or not.
	EarlierVolumes []string
	OtherVolumes   []hostOtherVolume
	CSRF           string
	Hint           string
	// Action is deploy, update, start, stop, restart, down or teardown in the words of
	// the page. Fallback says why the project was not used, and is empty when it
	// was. Removal is any action but a deploy or update; Teardown asks for the stack's name.
	Action, Fallback string
	// Job is the job a job review runs, and Retry that it starts one again whose
	// last attempt has no known exit.
	Job      string
	Retry    bool
	Removal  bool
	Teardown bool
	// DeleteDataSupported offers a teardown to delete the stack's volumes.
	// DeletesData says this one does, and DeletedVolumes names them.
	DeleteDataSupported, DeletesData bool
	DeletedVolumes                   []string
	// Update is a deploy of fresh images. Pulled says they were pulled before
	// the plan; otherwise applying pulls them and the plan cannot say what that
	// will bring, so it is always offered to apply.
	Update, Pulled bool
	// GoBack names the deploy whose version this goes back to, and GoBackWhat
	// says which. HasData warns that storage stays as it is; PauseAutoDeploy
	// offers to stop Git deploying the new version again.
	GoBack, GoBackWhat       string
	GoBackAt                 *time.Time
	HasData, PauseAutoDeploy bool
	// Changed names the variables that differ from the deploy gone back to, and
	// ChangedKnown is false when Brine cannot tell.
	Changed      []string
	ChangedKnown bool
	// NeverPulled and PlatformServices name the services an update did not pull
	// for, and why it pulls at apply.
	NeverPulled, PlatformServices []string
	// FileFolders names the folders this plan makes that are named like a file,
	// such as nginx.conf: a bound config that is not in the project, which the
	// host makes as an empty folder and the engine then refuses to mount.
	FileFolders []string
	// Notes are what the search for the project's files left out, such as a
	// folder of container data too big to search for modules.
	Notes []string
	// Foreign is a stop or down of a stack Brine did not deploy: shown, not confirmed.
	Foreign bool
	// Nothing is a plan that would change nothing on the host: no change, no
	// hook and no take-over. It offers no apply.
	Nothing bool
	// Unsettled is a deploy that would change nothing after one that did not
	// succeed. It is still offered: it waits for what that one left.
	Unsettled bool
	// AgentSource is a deploy that changes nothing, of source an agent wrote:
	// applying it is how a person lets the stack deploy on its own again.
	AgentSource bool

	// Deploys is a deploy or update, ActionName its action word. Rollback is
	// whether it puts the previous containers back if it fails, and
	// RollbackSupported whether the host can.
	Deploys, Rollback, RollbackSupported bool
	ActionName                           string
	// Recover is "previous" or "current" for a recover's review.
	Recover string
	// Checked is that the host's plan of a deploy reports its checks. Checks are
	// those to read, failures first, and Failed how many of them stop the deploy.
	Checked        bool
	Checks, Passed []hostCheck
	Failed         int
	// Data is what the plan saves, restores and accepts.
	Data hostDataReview
	// Redeploys is what a restore or an accept runs again. NoEarlierDeploy
	// says there is none, so it deploys the current source.
	Redeploys       *redeployView
	NoEarlierDeploy bool
	// DeployTriggers is "yes" or "unknown" on a review of an earlier deploy
	// that a trigger could deploy over.
	DeployTriggers string
}

type hostResourceRow struct {
	Kind, Name, Verb, State, Reason, Detail string
}

type hostRecordView struct {
	Stack, HostName, RequestID string
	Action, Fallback           string
	Job                        string
	Retry                      bool
	CSRF                       string
	State, Outcome, Reason     string
	Label, Tone                string
	// Words and Why are how a request that did not simply succeed ended, as
	// every page says it, and why.
	Words, Why string
	// Done is the line a request that succeeded is told with.
	Done             string
	Source, Revision string
	Actor            string
	// PlannedBy is who planned what Actor approved, where a second person was
	// needed.
	PlannedBy            string
	CreatedAt, UpdatedAt time.Time
	Resources            []hostResourceRow
	// Output is what failed jobs and unready containers last wrote. It is set
	// only when one request is opened, and is stored nowhere.
	Output []hostdeploy.Output
	// Checks and Detail are what Dill declined the request with.
	Checks                    []hostCheck
	Detail                    string
	Unresolved                bool
	Poll                      bool
	CanCancel, CanAcknowledge bool
	CanFence                  bool
	Cancelling                bool
	Acknowledged, Fenced      bool
	TakeOver                  bool
	NoRollback                string
	// Note explains what is not known. It is never empty for an unresolved or
	// unavailable record.
	Note string
	// Unavailable is set when Dill could not be asked just now.
	Unavailable string
	// Changes is what the deploy changed; GoBackName what going back to it goes
	// to.
	Changes    []string
	GoBackName string
	// CanGoBack offers this deploy's version again; GoBackMissing says why an
	// earlier successful one cannot be.
	CanGoBack     bool
	GoBackMissing string
	// RolledBack is hostdeploy.RolledBack or RollbackUncertain for a request with
	// rollback that ended so.
	RolledBack string
	// SaveNotes say what a failed or unknown save left. ConfirmStopped words
	// the acknowledgement as a command that no longer runs.
	SaveNotes      []string
	ConfirmStopped bool
	// RemovalNotes say which expired snapshots were not, or perhaps not, deleted.
	RemovalNotes []string
	// Restored says what a restore that worked leaves behind.
	Restored string
	// KeptImages counts the images left on purpose, which are not listed.
	KeptImages int
	// Compact shows a settled record of the history as one line.
	Compact bool
}

type hostNoticeData struct {
	Tone, Title, Text string
	// SecretsOf names the stack whose Secrets panel settles the refusal.
	SecretsOf string
	// RetryJob names the job whose retry the page may offer: set only when Dill
	// refused it for having no known exit.
	RetryJob    string
	Diagnostics []string
	Detail      string
	// GoBack keeps a review offered from a refusal on the same earlier version,
	// and Remove on the same choice about expired snapshots.
	GoBack, Remove string
	// WithoutRollback is the deploy or update to offer a review of without
	// rollback, after a refusal that rollback caused. Recover offers recovery.
	WithoutRollback string
	Recover         bool
	// Unknown are the services a data_unknown refusal is over, with the ways on.
	Unknown []unknownView
	// Network is an external network the host does not have, which may be made
	// there before the same Plan is asked for again.
	Network *missingNetwork
}

// hostName is how the pages name a stack's host. One that was revoked has no
// name left, and its ID says nothing to a person.
func (h *Handler) hostName(id string) string {
	if id == hostdeploy.LocalHost {
		return h.machineName(context.Background())
	}
	if h.hosts != nil {
		if name, ok := h.hostNames(context.Background())[id]; ok {
			return name
		}
		return "its removed host"
	}
	return id
}

func reviewView(ctx context.Context, h *Handler, rec *hostdeploy.Record, csrf string) (*hostReviewData, error) {
	plan, err := hostdeploy.PlanOf(rec)
	if err != nil {
		return nil, err
	}
	d := &hostReviewData{Stack: rec.Stack, HostName: h.hostName(rec.Host), RequestID: rec.RequestID, Engine: rec.EngineID,
		Source: rec.Source, Revision: rec.Revision, Digest: rec.ArchiveDigest, TakeOver: rec.TakeOver, CSRF: csrf,
		Action: actionLabel(rec.ActionName()), Fallback: fallbackText(rec.Fallback), Removal: !hostdeploy.IsDeploy(rec.ActionName()), Update: rec.ActionName() == hostdeploy.ActionUpdate,
		Pulled: rec.PulledFirst(), Teardown: rec.ActionName() == hostdeploy.ActionTeardown, Foreign: rec.NotDeployedByBrine}
	d.OwnerOnly = !mayOfContext(ctx).CanOwn()
	d.SavedLogins = rec.SavedLogins
	d.Approval = h.approvalOf(ctx, rec)
	d.Job, d.Retry = rec.Job()
	d.DeleteDataSupported, d.DeletesData, d.DeletedVolumes = rec.DeleteDataSupported, rec.DeletesData(), rec.DeletedVolumes()
	if rec.ActionName() == hostdeploy.ActionDown {
		// The teardown of an agent that deletes no volumes keeps networks too.
		if c, err := h.hostDeploy.Dir.Client(rec.Host); err == nil {
			desc, err := c.Describe(ctx, &agentapi.DescribeRequest{})
			d.TeardownRemovesNetworks = err == nil && desc.GetDeploy().GetDeleteVolumes()
		}
	}
	d.Deploys, d.ActionName, d.Recover = hostdeploy.IsDeploy(rec.ActionName()), rec.ActionName(), rec.Recover()
	d.Rollback, d.RollbackSupported = rec.Rollback(), rec.RollbackSupported
	d.RemovesGone, d.Recreates = rec.RemovesServices(), rec.Recreates()
	d.Volumes, d.VolumesUnknown = rec.TakeOverVolumes, rec.VolumesUnknown
	for _, name := range d.Volumes {
		if project, ok := rec.OtherVolumes[name]; ok {
			d.OtherVolumes = append(d.OtherVolumes, hostOtherVolume{name, project})
		} else {
			d.EarlierVolumes = append(d.EarlierVolumes, name)
		}
	}
	d.TakeOverResources = rec.TakeOverResources || (len(d.Volumes) == 0 && !d.VolumesUnknown)
	if d.GoBack, d.GoBackWhat = rec.GoBack, earlierWhat(rec); d.GoBack != "" {
		d.GoBackAt = earlierAt(rec)
		d.HasData = hasData(plan)
		d.Changed, d.ChangedKnown = h.changedSince(rec)
	}
	d.Commands, d.CommandsLeftOut = commandsOf(plan), plan.GetCommands().GetLeftOut()
	d.CommandsUnreported = plan.GetCommands() == nil && (d.Deploys || d.ActionName == hostdeploy.ActionJob)
	// Records that cannot be read leave the IDs without their tags.
	records, _ := h.ownRecords(rec.Stack)
	refs, planned := imageRefs(records), imagesOf(rec)
	// tagOf is what the service's image with this ID was deployed as.
	tagOf := func(service, id string) string {
		short := hostdeploy.ShortImageID(id)
		if image := planned[service]; short != "" && image.id == short && !bareImage(image.ref) {
			return image.ref
		}
		return refs[[2]string{service, short}]
	}
	for _, c := range plan.GetChanges() {
		if c.GetVerb() == "none" {
			d.Quiet++
			continue
		}
		ch := hostChange{Verb: c.GetVerb(), Kind: c.GetResource().GetKind(), Name: c.GetResource().GetName(), Service: c.GetResource().GetService(), External: c.GetExternal(), Detail: c.GetDetail()}
		for _, f := range c.GetFields() {
			before, after := f.GetBefore(), f.GetAfter()
			switch f.GetName() {
			case "image_id":
				before = taggedImage(rec, tagOf(ch.Service, before), before)
				after = taggedImage(rec, tagOf(ch.Service, after), after)
			case "image":
				if ref := tagOf(ch.Service, before); bareImage(before) && ref != "" {
					before = taggedImage(rec, ref, hostdeploy.ShortImageID(before))
				}
			}
			ch.Fields = append(ch.Fields, hostField{Name: fieldLabel(f.GetName()), Before: before, After: after, Redacted: f.GetRedacted()})
		}
		if info := c.GetContainer(); info != nil {
			ch.Container = &hostContainer{Image: info.GetImage(), ID: info.GetId()}
			if ref := tagOf(ch.Service, info.GetImage()); bareImage(info.GetImage()) && ref != "" {
				ch.Container.Image = ref
			}
			if info.GetCreated() != nil {
				ch.Container.Created = info.GetCreated().AsTime()
			}
		}
		// A deploy keeps, or with "Also remove" removes, only the containers of
		// services that left the recipe.
		if d.Deploys && ch.Kind == "container" && (ch.Verb == "keep" || ch.Verb == "remove") {
			d.Gone = append(d.Gone, goneService{Name: cmp.Or(ch.Service, ch.Name), Shares: c.GetServices()})
		}
		// keep is retained on purpose. A down never removes a network either,
		// though an older host lists the stack's as one to remove. A recover's
		// kept containers are its choice, and are listed with the rest.
		if (ch.Verb == "keep" && d.Recover == "") || (d.ActionName == hostdeploy.ActionDown && ch.Verb == "remove" && ch.Kind == "network") {
			d.Kept = append(d.Kept, ch)
			continue
		}
		d.Changes = append(d.Changes, ch)
		if ch.Kind == "folder" && ch.Verb == "create" && namedLikeAFile(ch.Name) {
			d.FileFolders = append(d.FileFolders, ch.Name)
		}
	}
	for _, hk := range plan.GetHooks() {
		d.Hooks = append(d.Hooks, hostHook{Phase: hk.GetPhase(), Job: hk.GetJob(), Manual: hk.GetManual()})
	}
	// A job run's checks are those of what it binds.
	if checks := plan.GetChecks(); checks != nil && (d.Deploys || d.Job != "") {
		d.Checked = true
		d.Checks, d.Passed, d.Failed = hostChecks(checks.GetItems())
	}
	// A plan never pulls, so an empty one says an update has nothing to do only
	// when the images were pulled first.
	d.Data = h.dataReview(ctx, rec, plan)
	d.Unsettled = d.Deploys && len(d.Changes) == 0 && h.unsettled(rec.Stack)
	d.AgentSource = rec.AgentSource && d.Deploys && len(d.Changes) == 0 && rec.GoBack == "" && rec.Base == ""
	d.Nothing = len(d.Changes) == 0 && len(d.Hooks) == 0 && !d.TakeOver && d.Failed == 0 && (!d.Update || d.Pulled) && len(d.Data.Accepting) == 0 && !d.Data.Removing && !d.Unsettled && !d.AgentSource
	return d, nil
}

// unsettled is hostdeploy.Unsettled for a stack. Records that cannot be read do
// not say that all is well.
func (h *Handler) unsettled(stack string) bool {
	records, err := h.ownRecords(stack)
	return err != nil || hostdeploy.Unsettled(records)
}

// fileExtensions are the endings of the files a stack commonly binds, which a
// folder for data is not given.
var fileExtensions = map[string]bool{
	".conf": true, ".cfg": true, ".cnf": true, ".ini": true, ".yml": true, ".yaml": true, ".json": true, ".toml": true,
	".xml": true, ".env": true, ".pem": true, ".crt": true, ".key": true, ".cert": true, ".sh": true, ".txt": true,
	".properties": true, ".lua": true, ".htpasswd": true, ".sql": true,
}

// namedLikeAFile reports whether a path the host would make as a folder ends in
// a name that is a file for most stacks. It only words a warning: a folder with
// such a name is made as asked.
func namedLikeAFile(name string) bool {
	return fileExtensions[strings.ToLower(path.Ext(name))]
}

// doneWords says what a request that succeeded did.
func doneWords(action string) string {
	switch action {
	case hostdeploy.ActionUpdate:
		return "Updated."
	case hostdeploy.ActionStart:
		return "Started."
	case hostdeploy.ActionStop:
		return "Stopped."
	case hostdeploy.ActionRestart:
		return "Restarted."
	case hostdeploy.ActionDown:
		return "Taken down."
	case hostdeploy.ActionTeardown:
		return "Torn down."
	case hostdeploy.ActionJob:
		return "Job run."
	case hostdeploy.ActionRecover:
		return "Recovered."
	}
	return "Deployed."
}

func actionLabel(a string) string {
	switch a {
	case hostdeploy.ActionUpdate:
		return "Update"
	case hostdeploy.ActionStart:
		return "Start"
	case hostdeploy.ActionStop:
		return "Stop"
	case hostdeploy.ActionRestart:
		return "Restart"
	case hostdeploy.ActionDown:
		return "Down"
	case hostdeploy.ActionTeardown:
		return "Teardown"
	case hostdeploy.ActionJob:
		return "Run job"
	case hostdeploy.ActionRecover:
		return "Recover"
	}
	return "Deploy"
}

func fallbackText(f string) string {
	switch f {
	case hostdeploy.FallbackSource:
		return "Brine could not read this stack's files, so the host found its containers by their labels, without the project. No hooks run and no dependency order is known."
	case hostdeploy.FallbackEvaluate:
		return "The host could not evaluate this stack's files, so it found its containers by their labels, without the project. No hooks run and no dependency order is known."
	case hostdeploy.FallbackHeld:
		return "An agent wrote this stack's files, or its repository moved, and nobody has applied a plan of them yet, so nothing reads them: the host found the stack's containers by their labels, without the project. No hooks run and no dependency order is known."
	}
	return ""
}

// recordView is what a page says of rec. records are those of its stack, or nil
// when they cannot be read, which leaves what changed unsaid.
func (h *Handler) recordView(rec *hostdeploy.Record, records []*hostdeploy.Record, csrf string) *hostRecordView {
	v := &hostRecordView{
		Stack: rec.Stack, HostName: h.hostName(rec.Host), RequestID: rec.RequestID, CSRF: csrf,
		Action: actionLabel(rec.ActionName()), Fallback: fallbackText(rec.Fallback),
		State: rec.State, Outcome: rec.Outcome, Reason: rec.Reason, Source: rec.Source, Revision: rec.Revision,
		Actor: rec.Actor, CreatedAt: rec.CreatedAt, UpdatedAt: rec.UpdatedAt, Unresolved: rec.Unresolved(),
		Acknowledged: rec.Acknowledged, Fenced: rec.Fenced, TakeOver: rec.TakeOver, Cancelling: rec.CancelRequestedAt != nil && rec.Unresolved(),
		NoRollback: rec.NoRollback,
	}
	if rec.ApprovedBy != "" {
		v.PlannedBy = plannerName(rec)
	}
	v.Job, v.Retry = rec.Job()
	if records != nil {
		v.Changes = changesOf(rec, records)
		v.GoBackName = goBackName(rec, records)
	}
	if rec.GoBack != "" {
		v.Action = capitalize(recordAction(rec))
	}
	if choice := rec.Recover(); choice != "" {
		v.Action = "Recover " + choice + " containers"
	}
	if rec.DeletesData() {
		v.Action = "Teardown and delete data"
	}
	v.RolledBack = rec.RollbackState()
	if res := hostdeploy.ResultOf(rec); res != nil {
		v.Checks, _, _ = hostChecks(res.GetChecks())
		// Dill's own words for why nothing ran, such as an image that is no
		// longer on the host.
		v.Detail = res.GetDetail()
		for _, r := range res.GetResources() {
			row := hostResourceRow{Kind: r.GetResource().GetKind(), Name: r.GetResource().GetName(), Verb: r.GetVerb(), State: r.GetState(), Reason: r.GetReason(), Detail: r.GetDetail()}
			if row.Kind == "image" && row.State == "kept" {
				v.KeptImages++
				continue
			}
			if row.Kind == "snapshot" {
				row.Name, row.State = r.GetResource().GetService(), hostdeploy.SnapshotWord(row.Verb, row.State)
				if row.Verb == "keep" && row.State == "kept" {
					row.Verb, row.State = "expire", "expired"
					row.Detail = fmt.Sprintf("Snapshot %.8s is older than the stack file keeps. Its data is still stored; it may no longer be restorable.", r.GetResource().GetName())
				} else if row.Verb == "remove" {
					row.Detail = strings.TrimSuffix("Snapshot "+r.GetResource().GetName()+". "+row.Detail, " ")
				}
			}
			// What the paragraph above the rows says is not said again in them.
			if len(v.Checks) == 0 && strings.Contains(v.Detail, row.Detail) {
				row.Detail = ""
			}
			v.Resources = append(v.Resources, row)
		}
	}
	switch {
	case rec.State == hostdeploy.StateReviewed:
		v.Label, v.Tone = "Reviewed, not sent", "neutral"
	case rec.State == hostdeploy.StateSending && !rec.Fenced:
		v.Label, v.Tone = "Sent, no answer yet", "unknown"
		v.Note = "Brine sent the request and has not read the host's record of it. It is not sent again. The outcome is unknown until the host answers."
		v.CanFence, v.CanCancel = true, true
	case rec.Fenced:
		v.Label, v.Tone = "Never ran (fenced)", "neutral"
		v.Note = "The host refuses this request ID from now on. Nothing was changed by it."
	case rec.Outcome == hostdeploy.OutcomeRunning:
		v.Label, v.Tone = "Running", "run"
		v.CanCancel = true
	case rec.Outcome == hostdeploy.OutcomeSucceeded:
		v.Label, v.Tone, v.Done = "Succeeded", "ok", doneWords(rec.ActionName())
	case rec.Outcome == hostdeploy.OutcomeDeclined:
		v.Label, v.Tone = "Declined", "warn"
		v.Note = "The host refused the request before changing anything."
		if rec.Reason == "check_failed" {
			v.Note = "A check failed on the host, so nothing was changed. Images may have been pulled."
		}
		if hostdeploy.HeldByRemoval(rec) {
			v.Note = HeldByRemovalNote
		}
	case rec.Outcome == hostdeploy.OutcomeCancelled:
		v.Label, v.Tone = "Cancelled", "warn"
	case rec.Outcome == hostdeploy.OutcomeFailed:
		v.Label, v.Tone = "Failed", "err"
	case rec.Outcome == hostdeploy.OutcomeUnknown:
		v.Label, v.Tone = "Unknown", "unknown"
		v.Note = "The host cannot tell what happened on the engine. The stack stays blocked until someone inspects it and acknowledges. The outcome stays unknown."
		v.CanAcknowledge = !rec.Acknowledged
	default:
		v.Label, v.Tone = rec.Outcome, "unknown"
	}
	switch v.RolledBack {
	case hostdeploy.RolledBack:
		v.Label, v.Tone = v.Label+" · previous containers restored", "err"
		v.Note = rolledBackNote(rec)
	case hostdeploy.RollbackUncertain:
		v.Note = rollbackUncertainNote(rec) + " The stack stays blocked until someone inspects it and acknowledges."
	}
	if v.RemovalNotes = RemovalNotes(rec); len(v.RemovalNotes) > 0 && rec.Outcome == hostdeploy.OutcomeSucceeded {
		v.Label, v.Tone = "Succeeded · expired snapshot not deleted", "warn"
		if slices.ContainsFunc(hostdeploy.SnapshotResults(rec), func(x hostdeploy.SnapshotResult) bool { return x.State == "remove_unknown" }) {
			v.Label = "Succeeded · snapshot removal unknown"
		}
	}
	v.Words, v.Why = outcomeWords(rec), v.Note
	switch rec.Outcome {
	case hostdeploy.OutcomeSucceeded:
		v.Words += strings.TrimPrefix(v.Label, "Succeeded")
	case hostdeploy.OutcomeDeclined, hostdeploy.OutcomeFailed, hostdeploy.OutcomeCancelled:
		if len(v.Checks) == 0 { // they are listed below with what to do
			v.Why = outcomeReason(rec)
		}
	}
	if v.Note == v.Why {
		v.Note = ""
	}
	if strings.Contains(v.Why, sentence(v.Detail)) {
		v.Detail = ""
	}
	v.SaveNotes, v.ConfirmStopped = saveNotes(rec)
	v.Restored = RestoredNote(rec)
	if len(rec.Restores()) > 0 {
		v.Action = "Restore data"
	} else if len(rec.Accepts()) > 0 {
		v.Action = rec.DataAction()
	}
	v.Poll = v.Unresolved
	return v
}

// rolledBackNote says what a request with rollback left when the previous
// containers are back.
func rolledBackNote(rec *hostdeploy.Record) string {
	what := "failed"
	if rec.Outcome == hostdeploy.OutcomeCancelled {
		what = "was cancelled"
	}
	return "The update " + what + " and the previous containers are back. Data is not restored: what the new version wrote stays."
}

// rollbackUncertainNote says what a request with rollback left when its outcome
// is unknown. There are previous containers to speak of only when it was to
// replace some.
func rollbackUncertainNote(rec *hostdeploy.Record) string {
	if !rec.Replaces() {
		return "The outcome is unknown: the host cannot tell what happened on the engine. Inspect the containers."
	}
	note := "The outcome is unknown: the host cannot tell whether the previous containers are all back. Data is not restored. Inspect the containers."
	if rec.RootlessPodman {
		note += " On rootless Podman, AppArmor can cause this by reporting a failed clean-up although the containers are back."
	}
	return note
}

// refusedSecretFiles names the files behind a "secret_file_unavailable"
// refusal with the status the host reported, such as "db-password (owner_mismatch)".
func refusedSecretFiles(r *agentapi.Refusal) string {
	var names []string
	for _, s := range r.GetSecrets() {
		status := s.GetStatus()
		if status == "" {
			status = "unavailable"
		}
		names = append(names, s.GetGrant().GetName()+" ("+status+")")
	}
	return strings.Join(names, ", ")
}

// tooNewFor says what of the recipe an older agent refuses, or "": its Dill
// answers a property from after it as an unknown one, in these words.
func tooNewFor(r *agentapi.Refusal) string {
	if hostdeploy.BaseReason(r.GetReason()) != "invalid_config" {
		return ""
	}
	for property, what := range map[string]string{
		"remove": "a remove command for expired snapshots",
		"gpus":   "a service with GPUs",
	} {
		words := fmt.Sprintf("unknown property %q", property)
		if strings.Contains(r.GetDetail(), words) ||
			slices.ContainsFunc(r.GetDiagnostics(), func(d *agentapi.Diagnostic) bool { return strings.Contains(d.GetMessage(), words) }) {
			return what
		}
	}
	return ""
}

// RefusalWords is what the stack page says of a refusal, for the API to say
// too: the notice's text and its located lines. Like the page, it names secrets
// and files and never a value.
func (h *Handler) RefusalWords(stack string, err error) string {
	n := h.hostMessage(err)
	if st, getErr := h.store.Get(stack); getErr == nil {
		n = h.stackMessage(st, err)
	}
	full := func(s string) string { return strings.TrimSuffix(sentence(s), ".") + "." }
	words := []string{full(n.Text)}
	// Where the text points at the names below it, they are part of it.
	if n.Detail != "" && strings.Contains(n.Text, "named below") {
		words = append(words, full(n.Detail))
	}
	// A located line starts with a file name, which keeps its case.
	for _, d := range n.Diagnostics {
		words = append(words, strings.TrimSuffix(d, ".")+".")
	}
	return strings.Join(words, " ")
}

// stackMessage is hostMessage for an error about stack. Pkl's refusal of a
// file outside the stack's folder is put in Brine's words, naming the folder
// and the import instead of the path the host copied the folder to.
func (h *Handler) stackMessage(stack *store.Stack, err error) hostNoticeData {
	n := h.hostMessage(err)
	var refused *hostdeploy.Refused
	if !errors.As(err, &refused) {
		return n
	}
	if hostdeploy.BaseReason(refused.Refusal.GetReason()) == "secret_file_unavailable" {
		n.SecretsOf = stack.Name
	}
	if refused.Refusal.GetReason() == hostdeploy.ReasonDataUnknown {
		n.Unknown = h.unknownData(stack, nil, nil, nil)
	}
	if what := tooNewFor(refused.Refusal); what != "" {
		n.Title = "Update this host's agent"
		n.Text = "The stack file has " + what + ", which the agent on this host is too old for. Update the agent, or take that out of the stack file. Nothing was sent. Reason reported: " + refused.Refusal.GetReason()
	}
	raw := refused.Refusal.GetDetail()
	for _, d := range refused.Refusal.GetDiagnostics() {
		if dill.IsOutsideFolder(d.GetMessage()) && !dill.IsOutsideFolder(raw) {
			raw = d.GetMessage()
		}
	}
	outside, ok := dill.OutsideFolder(raw, filepath.Dir(stack.PklPath))
	if !ok {
		return n
	}
	n.Text = "Reason: " + refused.Refusal.GetReason() + ". " + outside + "."
	n.Detail = ""
	var kept []string
	for _, d := range refused.Refusal.GetDiagnostics() {
		if !dill.IsOutsideFolder(d.GetMessage()) {
			kept = append(kept, fmt.Sprintf("%s:%d: %s", d.GetFile(), d.GetLine(), d.GetMessage()))
		}
	}
	n.Diagnostics = kept
	return n
}

// refusalSentences say what a refusal of Dill's means where its reason alone
// does not tell an operator what to do.
var refusalSentences = map[string]string{
	"secret_files_unsupported": "Secret files need a rootful engine without user-namespace remapping; this engine is rootless or remapped.",
	"secret_file_unavailable":  "A secret file this stack needs cannot be used on the host. Give each secret a source in the stack's Secrets panel, a provider binding or a typed value, or fix each file named on the host as its status says, then plan again.",
	"secret_file_external":     "A secret file on the host was not written by Dill, so Dill will not replace it. Move or delete that file on the host, then plan again.",
	"secret_unavailable":       "The stack file needs secret configuration or a secret source that is not available on the host.",
	"update_interrupted":       "An update of this stack was interrupted before it could put the previous containers back or remove them. Recover it by choosing which containers to keep.",
	"data_unknown":             "A restore left the data of a service unknown, so it is not started. Choose a way on, here or at the top of the stack page.",
	"snapshot_failed":          "A save did not succeed or an earlier one may still be running, so the service was not replaced. If there is nothing worth saving, as after its volume was deleted, the review can skip the save.",
}

// hostMessage turns an error into words for the page. Dill's refusals are shown
// as the host gave them.
func (h *Handler) hostMessage(err error) hostNoticeData {
	n := hostNoticeData{Tone: "warn", Title: "Not done"}
	var refused *hostdeploy.Refused
	var blocked *hostdeploy.BlockedError
	var secret *secretfiles.Error
	var refusedHost *hosts.RefusedError
	var source *hostdeploy.SourceError
	_, held := hostdeploy.HeldReason(err)
	switch {
	case errors.Is(err, hostdeploy.ErrNeedsApproval):
		n.Title = "Waiting for approval"
		n.Text = approvalWhy(err) + " Nothing was sent."
	case errors.Is(err, hostdeploy.ErrApprovalOff):
		n.Text = approvalWhy(err) + " Nothing was sent."
	case held != "":
		n.Text = sentence(held) + ". Nothing was sent."
	case errors.As(err, &blocked):
		n.Title = "An earlier request is not resolved"
		n.Text = "Request " + blocked.Record.RequestID + " on this stack has no final answer yet. Resolve it before planning or deploying again."
	case errors.As(err, &refused):
		n.Title = "The host refused the request"
		n.Text = "Reason: " + refused.Refusal.GetReason()
		if sentence, ok := refusalSentences[refused.Refusal.GetReason()]; ok {
			// The reason as reported stays beside the sentence.
			n.Text = sentence + " Nothing was sent. Reason reported: " + refused.Refusal.GetReason()
		}
		if refused.Upgrade != "" {
			n.Text += ". " + refused.Upgrade
		}
		if refused.Refusal.GetReason() == "bind_conflict" {
			// Dill's detail names the paths, relative to the stack's folder on the host.
			n.Title = "Files on the host would be overwritten"
			n.Text += ". Nothing was changed. Move or delete the files named below on the host, then try again"
		}
		// An agent from before Dill v0.29.0 reports this as invalid_config, and
		// only its wording says what it is.
		if reason := refused.Refusal.GetReason(); reason == "data_left_behind" ||
			reason == "invalid_config" && strings.Contains(refused.Refusal.GetDetail(), "move the data first") {
			n.Title = "Data would be left behind"
			n.Text += ". Nothing was changed. Move the data to the new path on the host, then try again"
		}
		if files := refusedSecretFiles(refused.Refusal); files != "" {
			n.Text += ". Secret files the host cannot use: " + files
		}
		for _, d := range refused.Refusal.GetDiagnostics() {
			n.Diagnostics = append(n.Diagnostics, fmt.Sprintf("%s:%d: %s", d.GetFile(), d.GetLine(), d.GetMessage()))
		}
		n.Diagnostics = append(n.Diagnostics, checkLines(refused.Refusal.GetChecks())...)
		n.Detail = refused.Refusal.GetDetail()
		// Which image is gone, or what the request got wrong, is in Dill's words
		// alone, so they are not folded away.
		if reason := refused.Refusal.GetReason(); (reason == "image_unavailable" || reason == "invalid_request") && n.Detail != "" {
			n.Text += ". " + sentence(n.Detail)
			n.Detail = ""
		}
		if refused.Refusal.GetBlockingRequestId() != "" {
			n.Text += ". Blocked by request " + refused.Refusal.GetBlockingRequestId() + " on the host."
		}
		n.Recover = refused.Refusal.GetReason() == hostdeploy.ReasonUpdateInterrupted
	case errors.Is(err, ErrPauseAutoDeploy):
		n.Title = "Nothing was sent"
		n.Text = "Git auto-deploy could not be paused. Turn it off in the stack's Git settings, or untick Pause Git auto-deploy."
	case errors.As(err, new(*hostdeploy.GoBackError)):
		n.Title = "Cannot go back to this version"
		if errors.Is(err, hostdeploy.ErrRestoreBase) {
			n.Title = "Cannot restore"
		}
		var missing *hostdeploy.GoBackError
		errors.As(err, &missing)
		n.Text = sentence(missing.Missing) + ". Nothing was sent."
	case errors.As(err, &secret):
		n.Title = "Secret files were not delivered"
		n.Text = secret.Error()
	case errors.As(err, &source):
		// Brine could not read or pack the stack's files, so the host was never
		// asked: this is not a failed call.
		n.Title, n.Tone = "The source cannot be read", "err"
		n.Text = safeError(source) + ". Nothing was sent."
	case errors.As(err, &refusedHost):
		n.Title, n.Tone = "Host refused", "err"
		n.Text = refusedHost.Reason + " Nothing was sent."
	case errors.Is(err, registrylogin.ErrUnreadable):
		n.Title, n.Tone = "Saved registry logins are unreadable", "err"
		n.Text = "Brine cannot tell whether this pull has a login. Nothing was sent."
	case errors.Is(err, hosts.ErrChecking):
		n.Title, n.Tone = "This host is not ready yet", "unknown"
		n.Text = "It has connected and is still being checked. Nothing was sent; try again."
	case errors.Is(err, hosts.ErrNotConnected):
		n.Title, n.Tone = "Host unavailable", "unknown"
		n.Text = "The host is not connected right now. Nothing is known about it from here."
	case errors.Is(err, hostdeploy.ErrNotReady):
		n.Title, n.Tone = "This host is not ready to deploy yet", "unknown"
		n.Text = "Its agent has not yet said that it can. It may still be starting, or its engine did not answer in time. Nothing was sent; try again."
	case errors.Is(err, hostdeploy.ErrNotDeployable):
		n.Title = "This host cannot deploy right now"
		n.Text = "It has read-only access, its engine is unreachable, or its agent does not support this version of deploying."
	case errors.Is(err, hostdeploy.ErrActionUnavailable):
		n.Title = "The host does not offer that"
		n.Text = "Its agent does not list this action, so it was not sent."
	case errors.Is(err, hostdeploy.ErrNotFound):
		n.Title = "The review changed"
		n.Text = "This review was replaced by a newer one or no longer exists, so nothing was sent. Plan again to review the current state."
	case errors.Is(err, hostdeploy.ErrUnreadable):
		n.Title, n.Tone = "Saved deploy state is unreadable", "err"
		n.Text = "Nothing was changed. Brine will not deploy this stack until the state under host-deploys can be read."
		if unreadable := (*hostdeploy.UnreadableError)(nil); errors.As(err, &unreadable) {
			n.Text = "Cannot read " + strings.Join(unreadable.Files, ", ") + ". It may be a request that is not resolved, so Brine will not deploy this stack until it can be read or is removed."
		}
	case errors.Is(err, hostdeploy.ErrEngineChanged), errors.Is(err, hostdeploy.ErrVariables), errors.Is(err, hostdeploy.ErrNeedsTakeOver),
		errors.Is(err, hostdeploy.ErrFilesChanged), errors.Is(err, hostdeploy.ErrBindingsChanged),
		errors.Is(err, hostdeploy.ErrTakeOverLabel), errors.Is(err, hostdeploy.ErrNotReviewed),
		errors.Is(err, hostdeploy.ErrConfirmStack),
		errors.Is(err, hostdeploy.ErrStackGone), errors.Is(err, hostdeploy.ErrJobName),
		errors.Is(err, hostdeploy.ErrRollbackUnsupported), errors.Is(err, hostdeploy.ErrRollbackAction), errors.Is(err, hostdeploy.ErrRecoverChoice), errors.Is(err, hostdeploy.ErrNothingToRecover),
		errors.Is(err, hostdeploy.ErrSnapshotsUnsupported), errors.Is(err, hostdeploy.ErrRestoreUnsupported), errors.Is(err, hostdeploy.ErrSnapshotGone),
		errors.Is(err, hostdeploy.ErrImageMissing), errors.Is(err, hostdeploy.ErrNotUnknown), errors.Is(err, hostdeploy.ErrForeignSnapshot),
		errors.Is(err, hostdeploy.ErrUnrecordedSnapshot), errors.Is(err, hostdeploy.ErrDataRequest), errors.Is(err, hostdeploy.ErrHostBusy),
		errors.Is(err, hostdeploy.ErrRemovalUnsupported), errors.Is(err, hostdeploy.ErrRemovalRequest),
		errors.Is(err, hostdeploy.ErrDeleteDataUnsupported), errors.Is(err, hostdeploy.ErrDeleteDataRequest),
		errors.Is(err, hostdeploy.ErrRemoveServicesRequest), errors.Is(err, hostdeploy.ErrRecreateRequest), errors.Is(err, hostdeploy.ErrOwnerOnly):
		// Brine's own errors, lowercase as errors are; the page shows a sentence.
		n.Text = sentence(err.Error()) + ". Nothing was sent."
	default:
		n.Title, n.Tone = "Unavailable", "err"
		n.Text = "The call to the host failed: " + safeError(err) + ". Nothing is known about it from here."
	}
	return n
}

// sentence starts s with a capital letter.
func sentence(s string) string {
	r, size := utf8.DecodeRuneInString(s)
	if size == 0 || unicode.IsUpper(r) {
		return s
	}
	return string(unicode.ToUpper(r)) + s[size:]
}

func safeError(err error) string {
	s := err.Error()
	if len(s) > 200 {
		s = s[:200]
	}
	return strings.ReplaceAll(s, "\n", " ")
}

// ---------------------------------------------------------------- plan

func (h *Handler) hostVariables(stack string) (map[string]string, error) {
	if h.agent == nil || h.agent.Dill() == nil || h.agent.Dill().Variables == nil {
		return map[string]string{}, nil
	}
	return h.agent.Dill().Variables.Effective(stack)
}

func (h *Handler) hostSource(ctx context.Context, stack *store.Stack) (hostdeploy.Source, error) {
	return h.hostSourceNoted(ctx, stack, nil)
}

// hostSourceNoted is hostSource that also collects, in notes when it is not nil,
// what the search for the project's files left out. The archive is made while
// the plan is, so they are there once the plan is.
func (h *Handler) hostSourceNoted(ctx context.Context, stack *store.Stack, notes *[]string) (hostdeploy.Source, error) {
	if stack.Git == nil {
		// The retained revision whose files are the workspace, as the runner's
		// ledger records it. The plan holds no stack admission, so it is asked
		// before the files are listed and again once the archive is read, and
		// dropped if they differ.
		rev := h.RetainedRevisionOf(ctx, stack)
		return hostdeploy.Source{Kind: "workspace", Revision: rev, Archive: h.workspaceArchive(stack, notes, nil), Verify: func() bool { return h.RetainedRevisionOf(ctx, stack) == rev }}, nil
	}
	repo, err := h.store.RepoDir(stack.Name)
	if err != nil {
		return hostdeploy.Source{}, err
	}
	rev, _ := h.git.ShortRef(ctx, repo)
	return hostdeploy.Source{Kind: "git", Revision: rev, Archive: func() (io.ReadCloser, error) {
		if id := stack.Git.Repository; id != "" && h.repos != nil {
			if err := h.repos.Settled(id); err != nil {
				return nil, err
			}
		}
		// The project is what Git tracks in the folder, and the files Brine's
		// editor wrote there that are not committed yet. A relative bind mount
		// keeps its data in the same folder, and that is never read or sent.
		files, err := h.git.TrackedFiles(ctx, repo, stack.Git.Folder)
		if err != nil {
			return nil, err
		}
		if len(files) == 0 {
			folder := stack.Git.Folder
			if folder == "" {
				folder = "the repository"
			}
			return nil, fmt.Errorf("no files are tracked by Git in %s", folder)
		}
		if err := h.git.Unfetched(ctx, repo, stack.Git.Folder); err != nil {
			return nil, err
		}
		// The editor's own files are listed strictly: one that cannot be opened is
		// a source that cannot be read. A link is left to the archive, which keeps
		// one that stays inside the folder and refuses the others.
		own, err := h.store.GitSourceFiles(stack.Name)
		if err != nil {
			return nil, err
		}
		// A tracked file deleted from the checkout is left out of the archive, so
		// the entrypoint is looked for on disk.
		if _, err := os.Lstat(filepath.Join(repo, filepath.FromSlash(stack.Git.Folder), filepath.FromSlash(stack.EffectiveEntrypoint()))); err != nil {
			return nil, missingEntrypoint(stack)
		}
		return hostdeploy.ArchiveDir(repo, stack.Git.Folder, append(files, own...))
	}}, nil
}

// workspaceArchive reads the stack's files when it is called, strictly: one that
// cannot be opened, a link among them, is a source that cannot be read, not a
// file the deploy quietly lacks. changed are files to read as if they held this
// instead.
func (h *Handler) workspaceArchive(stack *store.Stack, notes *[]string, changed map[string]string) func() (io.ReadCloser, error) {
	return func() (io.ReadCloser, error) {
		names, left, err := h.store.SourceReport(stack.Name)
		if err != nil {
			return nil, err
		}
		if notes != nil {
			*notes = append(*notes, left...)
		}
		if !slices.Contains(names, stack.EffectiveEntrypoint()) {
			return nil, missingEntrypoint(stack)
		}
		return hostdeploy.ArchiveFiles(names, func(n string) (string, error) {
			if content, ok := changed[n]; ok {
				return content, nil
			}
			return h.store.ReadSourceFile(stack.Name, n)
		})
	}
}

// missingEntrypoint is the source error of a stack whose entrypoint is not
// among its files: there is nothing to plan, so nothing is uploaded.
func missingEntrypoint(stack *store.Stack) error {
	return fmt.Errorf("its entrypoint %s is not among the stack's files", stack.EffectiveEntrypoint())
}

// planTimeoutTitles say which phase of a Plan ran out of time.
var planTimeoutTitles = map[string]string{
	hostdeploy.PhaseStack:  "Another request on this stack didn't finish in time",
	hostdeploy.PhaseAnswer: "The host didn't answer in time",
	hostdeploy.PhaseUpload: "The upload to the host didn't finish in time",
}

func (h *Handler) hostPlan(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.hostAccess(w, r, true)
	if !ok {
		return
	}
	host, deploys := h.deployHost(stack)
	if !deploys {
		h.hostNotice(w, r, hostNoticeData{Tone: "warn", Title: "This stack deploys locally", Text: "Choose a host as its target first."})
		return
	}
	action := r.PostFormValue("action")
	if !hostdeploy.KnownAction(action) {
		h.hostNotice(w, r, hostNoticeData{Tone: "warn", Title: "Not done", Text: "That action is not available for host stacks."})
		return
	}
	// The engine gate is for the actions that use the project, as locally. Stop
	// and down stay available on a mismatched stack, so a wrong recipe can still
	// be taken down (by labels when the project does not evaluate).
	// Going back takes the files the host kept, not the workspace or checkout,
	// so what those say of the engine does not gate it.
	goBack := r.PostFormValue("goback")
	if goBack != "" && action != "" && action != hostdeploy.ActionUp {
		h.hostNotice(w, r, hostNoticeData{Tone: "warn", Title: "Not done", Text: "Only a deploy goes back to an earlier version. Nothing was sent."})
		return
	}
	if alignment := h.hostEngineAlignment(stack); alignment.Blocked && goBack == "" && hostdeploy.NeedsProject(action) {
		h.hostNotice(w, r, hostNoticeData{Tone: "warn", Title: "Engine mismatch", Text: alignment.Warning + " Update config.engine before planning. Nothing was sent."})
		return
	}
	if action == hostdeploy.ActionUpdate {
		h.hostUpdatePlan(w, r, stack)
		return
	}
	// A recover takes neither the project nor variables, so it works when the
	// stack's files are missing or broken.
	var vars map[string]string
	var notes []string
	var src hostdeploy.Source
	if action != hostdeploy.ActionRecover {
		var err error
		if vars, err = h.hostVariables(stack.Name); err != nil {
			h.hostNotice(w, r, hostNoticeData{Tone: "err", Title: "Variables unavailable", Text: "Nothing was sent."})
			return
		}
		if goBack != "" {
		} else if src, err = h.hostSourceNoted(r.Context(), stack, &notes); err != nil {
			if hostdeploy.NeedsProject(action) {
				h.hostNotice(w, r, hostNoticeData{Tone: "err", Title: "The source cannot be read", Text: safeError(err)})
				return
			}
			// Stop and down can go on without the project; the review says so.
			src = hostdeploy.Source{}
		}
	}
	// A deploy rolls back unless the review turned it off, or the host cannot.
	rollback := r.PostFormValue("rollback")
	isDeploy := hostdeploy.IsDeploy(action)
	// Each phase of the Plan has its own bound (hostdeploy.PlanAnswerTimeout,
	// PlanUploadTimeout); the page's request is not bounded again here.
	in := hostdeploy.PlanInput{
		Stack: stack.Name, Host: host, Actor: auth.Identity(r), Entrypoint: stack.EffectiveEntrypoint(),
		Variables: vars, Source: src, Action: action,
		Job: strings.TrimSpace(r.PostFormValue("job")), RetryJob: r.PostFormValue("retry_job") == "on",
		Rollback: isDeploy && rollback == "on", RollbackIfSupported: isDeploy && rollback == "",
		Recover: r.PostFormValue("recover"), GoBack: goBack,
		// Only this review asks to delete data, and only a teardown can.
		DeleteData: r.PostFormValue("volumes") == "delete",
		// A stop or down does without source that is held.
		Seen: hostdeploy.NeedsProject(action),
	}
	if err := dataChoices(r, &in); err != nil {
		h.hostNotice(w, r, hostNoticeData{Tone: "warn", Title: "Not done", Text: sentence(err.Error()) + ". Nothing was sent."})
		return
	}
	// A restore or an accept runs an earlier deploy, which has no rollback.
	if len(in.Restore)+len(in.AcceptData) > 0 {
		in.Rollback, in.RollbackIfSupported = false, false
	}
	chooseRemoval(&in, r.PostFormValue("remove"))
	chooseServiceRemoval(&in, r.PostFormValue("prune"))
	in.Recreate = r.PostFormValue("recreate") == "on"
	rec, err := h.hostDeploy.Plan(r.Context(), in)
	if timeout := (*hostdeploy.TimeoutError)(nil); errors.As(err, &timeout) {
		// Whatever was under way, no review was stored.
		h.hostNotice(w, r, hostNoticeData{Tone: "warn", Title: planTimeoutTitles[timeout.Phase], Text: "Nothing was planned; try again."})
		return
	}
	if err != nil {
		n := h.stackMessage(stack, err)
		if job := strings.TrimSpace(r.PostFormValue("job")); hostdeploy.NeedsRetry(err, job) {
			n.RetryJob = job
		}
		if isDeploy && rollback != "off" {
			offerWithoutRollback(&n, action, err)
		}
		n.GoBack, n.Remove = goBack, r.PostFormValue("remove")
		if name := missingExternalNetwork(err); name != "" {
			n.Network = &missingNetwork{Host: host, Name: name, Action: action, Rollback: rollback}
			n.Text = "The host has no network " + name + ", which the stack file names as external. Nothing was sent."
			n.Diagnostics = nil
		}
		h.hostNotice(w, r, n)
		return
	}
	d, err := reviewView(r.Context(), h, rec, h.csrf(r))
	if err != nil {
		h.hostNotice(w, r, hostNoticeData{Tone: "err", Title: "The plan cannot be shown", Text: "It was stored but could not be read back."})
		return
	}
	d.Notes, d.Destination = notes, h.reviewDestination(stack.Name)
	d.Redeploys = h.redeploys(r.Context(), stack, rec)
	d.NoEarlierDeploy = rec.Base == "" && rec.ActionName() == hostdeploy.ActionUp && len(rec.Restores())+len(rec.Accepts()) > 0
	if rec.GoBack != "" || rec.Base != "" {
		d.DeployTriggers = h.deployTriggers(r.Context(), stack)
	}
	d.PauseAutoDeploy = (d.GoBack != "" || d.Data.Restoring) && h.GitAutoDeploys(stack)
	h.renderPartial(w, r, "host-review", d)
}

// offerWithoutRollback answers a refusal that rollback caused: Dill refuses some
// rollbacks. Its reason is shown, and a review without is offered, never made
// silently.
func offerWithoutRollback(n *hostNoticeData, action string, err error) {
	var refused *hostdeploy.Refused
	unsupported := errors.As(err, &refused) && refused.Refusal.GetReason() == hostdeploy.ReasonUnsupported
	if !unsupported && !errors.Is(err, hostdeploy.ErrRollbackUnsupported) {
		return
	}
	if n.WithoutRollback = action; action == "" {
		n.WithoutRollback = hostdeploy.ActionUp
	}
	// The offer says that nothing was sent.
	n.Text = strings.TrimSuffix(n.Text, " Nothing was sent.")
	if unsupported && refused.Refusal.GetDetail() != "" {
		n.Text += ". " + sentence(refused.Refusal.GetDetail())
		n.Detail = ""
	}
}

func (h *Handler) csrf(r *http.Request) string {
	if h.auth == nil {
		return ""
	}
	return h.auth.CSRFFor(r)
}

func (h *Handler) hostNotice(w http.ResponseWriter, r *http.Request, n hostNoticeData) {
	if n.Tone == "err" || n.Tone == "warn" {
		audit.Failed(w)
	}
	// The panel is on the Variables tab, which only an owner has.
	if !mayOf(r).CanOwn() || h.secrets == nil {
		n.SecretsOf = ""
	}
	h.renderPartial(w, r, "host-notice", n)
}

// ---------------------------------------------------------------- apply

func (h *Handler) hostApply(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.hostAccess(w, r, true)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	r.Body = http.MaxBytesReader(w, r.Body, maxHostForm)
	if r.ParseForm() != nil {
		http.Error(w, "Invalid request", http.StatusBadRequest)
		return
	}
	host, deploys := h.deployHost(stack)
	if !deploys {
		http.Error(w, "This stack deploys locally. Nothing was sent.", http.StatusConflict)
		return
	}
	vars, err := h.hostVariables(stack.Name)
	if err != nil {
		// A recover takes none.
		rec, lerr := h.hostDeploy.Store.Load(stack.Name, r.PostFormValue("request"))
		if lerr != nil || rec.ActionName() != hostdeploy.ActionRecover {
			http.Error(w, "Variables unavailable. Nothing was sent.", http.StatusServiceUnavailable)
			return
		}
	}
	in := hostdeploy.ApplyInput{
		Stack: stack.Name, RequestID: r.PostFormValue("request"), Host: host,
		Actor: auth.Identity(r), Variables: vars, TakeOver: r.PostFormValue("take_over") == "on",
		Confirm: r.PostFormValue("confirm"), RestoreUnrecorded: r.PostForm["unrecorded"], Seen: true,
	}
	// Auto-deploy is turned off before a go back or a restore is sent, so that
	// it cannot deploy the new version over it.
	paused := false
	if reviewed, lerr := h.hostDeploy.Store.Load(stack.Name, in.RequestID); lerr == nil && (reviewed.GoBack != "" || len(reviewed.Restores()) > 0) && r.PostFormValue("pause_auto_deploy") == "on" {
		in.BeforeSend = func() error {
			err := h.pauseAutoDeploy(stack.Name)
			paused = err == nil
			return err
		}
	}
	run, err := h.hostDeploy.Apply(r.Context(), in)
	if err != nil {
		n := h.stackMessage(stack, err)
		w.Header().Set("X-Brine-Host-Apply", "not-sent")
		w.WriteHeader(http.StatusConflict)
		fmt.Fprintf(w, "%s. %s\n", n.Title, n.Text)
		for _, d := range n.Diagnostics {
			fmt.Fprintln(w, d)
		}
		return
	}
	w.Header().Set("X-Brine-Host-Apply", "sent")
	if paused {
		fmt.Fprintln(w, autoDeployPaused)
	}
	streamRun(w, r, run, 0)
}

func (h *Handler) hostOutput(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.hostAccess(w, r, false); !ok {
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	run := h.hostDeploy.Follow(chi.URLParam(r, "name"), r.URL.Query().Get("request"))
	if run == nil {
		fmt.Fprintln(w, "This request is no longer running.")
		return
	}
	from := 0
	fmt.Sscanf(r.URL.Query().Get("from"), "%d", &from)
	streamRun(w, r, run, from)
}

// streamRun writes the run's progress as lines. The result is left to the
// record, which the page reads when the stream ends. The
// browser going away stops the stream, never the operation.
func streamRun(w http.ResponseWriter, r *http.Request, run *hostdeploy.Run, from int) {
	flusher, _ := w.(http.Flusher)
	flush := func() {
		if flusher != nil {
			flusher.Flush()
		}
	}
	w.WriteHeader(http.StatusOK)
	flush()
	var shown progress
	// A reader that joins late is not shown what it has seen, but the errors
	// among it are still held.
	skip := from
	for from = 0; ; {
		p := run.Wait(r.Context(), from)
		for i, e := range p.Events {
			if line := shown.line(e); line != "" && p.Next-len(p.Events)+i >= skip {
				fmt.Fprintln(w, cleanLogText(line))
			}
		}
		from = p.Next
		flush()
		if r.Context().Err() != nil {
			return
		}
		if !p.Done {
			continue
		}
		for _, line := range shown.unsaid(p.Result) {
			fmt.Fprintln(w, cleanLogText(line))
		}
		switch {
		case p.Result != nil:
		case p.Refusal != nil:
			fmt.Fprintf(w, "The host refused the request. Reason reported: %s\n", cleanLogText(p.Refusal.GetReason()))
		default:
			fmt.Fprintln(w, "The host sent no result.")
		}
		flush()
		return
	}
}

// ---------------------------------------------------------------- record

func (h *Handler) hostStatus(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.hostAccess(w, r, false)
	if !ok {
		return
	}
	id := r.URL.Query().Get("request")
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	host, _ := h.deployHost(stack)
	rec, _, err := h.hostDeploy.Refresh(ctx, stack.Name, id, host)
	h.writeRecord(w, r, rec, err)
}

// limit takes from a record what the account may not do with it: cancelling and
// going back are a deployer's, and settling an unknown outcome is an owner's.
func (v *hostRecordView) limit(m may) {
	v.CanCancel = v.CanCancel && m.CanRun()
	v.CanGoBack = v.CanGoBack && m.CanRun()
	v.CanFence = v.CanFence && m.CanOwn()
	v.CanAcknowledge = v.CanAcknowledge && m.CanOwn()
}

func (h *Handler) writeRecord(w http.ResponseWriter, r *http.Request, rec *hostdeploy.Record, err error) {
	if rec == nil {
		if errors.Is(err, hostdeploy.ErrNotFound) {
			http.Error(w, "Request not found", http.StatusNotFound)
			return
		}
		h.hostNotice(w, r, h.hostMessage(err))
		return
	}
	records, _ := h.ownRecords(rec.Stack)
	v := h.recordView(rec, records, h.csrf(r))
	v.limit(mayOf(r))
	if err != nil {
		n := h.hostMessage(err)
		v.Unavailable = n.Title + ". " + n.Text
	}
	if !rec.Unresolved() {
		v.Output = h.FailedOutput(r.Context(), rec)
	}
	h.renderPartial(w, r, "host-record", v)
}

func (h *Handler) hostRecordAction(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		stack, ok := h.hostAccess(w, r, true)
		if !ok {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxHostForm)
		if r.ParseForm() != nil {
			http.Error(w, "Invalid request", http.StatusBadRequest)
			return
		}
		id := r.PostFormValue("request")
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		var rec *hostdeploy.Record
		var err error
		switch action {
		case "cancel":
			rec, err = h.hostDeploy.Cancel(ctx, stack.Name, id)
		case "acknowledge":
			rec, err = h.hostDeploy.Acknowledge(ctx, stack.Name, id)
		case "fence":
			rec, err = h.hostDeploy.Fence(ctx, stack.Name, id)
		case "discard":
			// Another person's waiting plan goes only from a page that showed
			// whose it is.
			if old, e := h.hostDeploy.Store.Load(stack.Name, id); e == nil && old.State == hostdeploy.StateReviewed && old.NeedsSecondPerson() &&
				stack.Approval != nil && stack.Approval.Required && old.PlannedBy != auth.By(r.Context()) {
				if r.PostFormValue("planned_by") != old.PlannedBy {
					h.hostNotice(w, r, hostNoticeData{Tone: "warn", Title: "Not discarded", Text: "This plan is " + personName(old.PlannedBy) + "'s and waits for approval. Show it from the stack page to discard it."})
					return
				}
				audit.NoteOption(r.Context(), "plan of "+old.PlannedBy)
			}
			if err = h.hostDeploy.Discard(stack.Name, id); err == nil {
				h.hostNotice(w, r, hostNoticeData{Tone: "neutral", Title: "Review discarded", Text: "Nothing was sent."})
				return
			}
		}
		h.writeRecord(w, r, rec, err)
	}
}

func (h *Handler) hostHistory(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.hostAccess(w, r, false)
	if !ok {
		return
	}
	all, err := h.hostDeploy.Store.ListSince(stack.Name, stack.CreatedAt)
	var unreadable *hostdeploy.UnreadableError
	if err != nil && !errors.As(err, &unreadable) {
		h.hostNotice(w, r, h.hostMessage(err))
		return
	}
	host, _ := h.deployHost(stack)
	whole := all
	if unreadable != nil {
		whole = nil
	}
	data := struct {
		Stack, HostName string
		Rows            []*hostRecordView
		Blocking        *hostRecordView
		// Unreadable names the records that are not among Rows.
		Unreadable string
		// Refusals are the updates the stack's rule left to a person.
		Refusals       []ruleRefusal
		RefusalsUnread bool
	}{Stack: stack.Name, HostName: h.hostName(host)}
	if unreadable != nil {
		data.Unreadable = h.hostMessage(err).Text
	}
	for _, rec := range all {
		if rec.State == hostdeploy.StateReviewed {
			continue
		}
		// The heading names a host only while every request below went to it.
		if rec.Host != host {
			data.HostName = ""
		}
		if rec.Unresolved() && data.Blocking == nil {
			// Whoever opens the page first asks the host what became of it, so a
			// request that is running is not shown as unanswered.
			ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
			fresh, _, err := h.hostDeploy.Refresh(ctx, stack.Name, rec.RequestID, host)
			cancel()
			if fresh != nil {
				rec = fresh
			}
			v := h.recordView(rec, whole, h.csrf(r))
			if err != nil {
				n := h.hostMessage(err)
				v.Unavailable = n.Title + ". " + n.Text
			}
			if rec.Unresolved() {
				data.Blocking = v
			} else {
				data.Rows = append(data.Rows, v)
			}
			continue
		}
		v := h.recordView(rec, whole, h.csrf(r))
		data.Rows = append(data.Rows, v)
	}
	refusals, err := h.ruleRefusals(r.Context(), stack)
	data.Refusals, data.RefusalsUnread = refusals, err != nil
	h.offerGoBack(r.Context(), stack.Name, host, data.Rows)
	for _, v := range data.Rows {
		v.Compact = !v.CanAcknowledge
		v.limit(mayOf(r))
	}
	if data.Blocking != nil {
		data.Blocking.limit(mayOf(r))
	}
	h.renderPartial(w, r, "host-history", data)
}

// HostDeployReady reports whether stacks can deploy to hosts at all.
func (h *Handler) HostDeployReady() bool { return h.hostDeployOn() || h.localDeployOn() }

// HoldHostStack keeps any request for the stack from being planned or sent
// until it is released.
func (h *Handler) HoldHostStack(ctx context.Context, stack string) (func(), error) {
	if h.hostDeploy == nil {
		return func() {}, ctx.Err()
	}
	return h.hostDeploy.Hold(ctx, stack)
}

// HostUnresolved reports whether a request the stack sent to its host is still
// unresolved. A reviewed record is not one: nothing was sent.
func (h *Handler) HostUnresolved(stack string) (bool, error) {
	if h.hostDeploy == nil {
		return false, nil
	}
	st, err := h.store.Get(stack)
	if err != nil {
		return false, err
	}
	rec, err := h.hostDeploy.Store.UnresolvedSince(stack, st.CreatedAt)
	return rec != nil, err
}

// HostActions returns what the host offers, or an error when it cannot be asked.
func (h *Handler) HostActions(ctx context.Context, host string) ([]string, error) {
	if !h.HostDeployReady() {
		return nil, hostdeploy.ErrNotDeployable
	}
	return h.hostDeploy.Actions(ctx, host)
}

// HostRunActive reports whether this process is still driving a host deploy
// request. A request that is sending or running but is not driven here was left
// by an earlier process and needs its status read.
func (h *Handler) HostRunActive(stack, id string) bool {
	return h.HostDeployReady() && h.hostDeploy.Follow(stack, id) != nil
}

// HostName returns the display name of a paired host.
func (h *Handler) HostName(id string) string { return h.hostName(id) }

// PairedHost is a paired host's name, and whether it is still paired.
func (h *Handler) PairedHost(id string) (string, bool) {
	if h.hosts == nil {
		return "", false
	}
	host, ok := h.hosts.dir.Get(id)
	return host.Name, ok
}

// AutomateHostDeploy plans a deploy of a stack to its host for automation, with
// the same inputs the review page uses, and applies it when apply is set.
// Nothing is sent until before returns nil. confirm is the stack name a person
// typed for a teardown; automation passes none, so it never tears down.
func (h *Handler) AutomateHostDeploy(ctx context.Context, name, actor, action, confirm string, apply bool, before func() error) (hostdeploy.AutomateResult, error) {
	return h.automate(ctx, name, actor, action, confirm, nil, apply, before)
}

// AutomateUnattendedDeploy is AutomateHostDeploy's up for Git auto-deploy,
// triggers and schedules, which have no person to choose rollback: the stack's
// setting chooses. A host that cannot roll back, or a Dill that refuses to for
// this recipe, gets nothing sent. The one deploy that goes without it is the one
// that replaces a bound file, and its record says so. before is run once the
// plan is made, as in AutomateHostDeploy.
func (h *Handler) AutomateUnattendedDeploy(ctx context.Context, name, actor string, before func() error) (hostdeploy.AutomateResult, error) {
	in, err := h.automateInput(ctx, name, actor, hostdeploy.ActionUp, "", nil)
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	stack, err := h.store.Get(name)
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	in.Rollback, in.RollbackBySetting = stack.AutoRollback, true
	// It deletes expired snapshots too, which takes the recipe's own remove
	// command; the setting says so.
	in.RemoveSnapshotsIfSupported = true
	out, err := h.hostDeploy.Automate(ctx, in, before)
	if refused := (*hostdeploy.Refused)(nil); in.Rollback && !out.Sent && errors.As(err, &refused) && refused.Refusal.GetReason() == hostdeploy.ReasonUnsupported {
		err = fmt.Errorf("%w: %w", hostdeploy.ErrRollbackRefused, err)
	}
	return out, err
}

// AutomateHostRestore plans and applies the restore of one snapshot, for the
// API's call, which carries the stack's name. Nothing else calls it: no trigger
// or Git deploy restores.
func (h *Handler) AutomateHostRestore(ctx context.Context, name, actor, service, snapshot, confirm string, unrecorded, pause bool) (hostdeploy.AutomateResult, error) {
	in, err := h.automateInput(ctx, name, actor, hostdeploy.ActionUp, confirm, nil)
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	in.Restore = map[string]string{service: snapshot}
	if unrecorded {
		in.RestoreUnrecorded = []string{snapshot}
	}
	if stack, err := h.store.Get(name); err != nil {
		return hostdeploy.AutomateResult{}, err
	} else if pause && h.GitAutoDeploys(stack) {
		in.BeforeSend = func() error { return h.pauseAutoDeploy(name) }
	}
	return h.hostDeploy.Automate(ctx, in, nil)
}

// HostSavedData lists what a stack's host has saved of its data, and which
// images that host has, nil when they could not be read.
func (h *Handler) HostSavedData(ctx context.Context, name string) ([]*agentapi.DataSnapshot, hostdeploy.ImagePresence, error) {
	stack, err := h.store.Get(name)
	if err != nil {
		return nil, nil, err
	}
	host, deploys := h.deployHost(stack)
	if !deploys {
		return nil, nil, hostdeploy.ErrNotDeployable
	}
	items, supported, _, err := h.hostDeploy.Snapshots(ctx, name, host)
	if err == nil && !supported {
		err = hostdeploy.ErrSnapshotsUnsupported
	}
	if err != nil || len(items) == 0 {
		return items, nil, err
	}
	return items, h.hostDeploy.HostImages(ctx, host), nil
}

// AutomateHostDeployService plans and applies start, stop or restart for one
// service of a stack, as AutomateHostDeploy does for the whole stack.
func (h *Handler) AutomateHostDeployService(ctx context.Context, name, actor, action, service string) (hostdeploy.AutomateResult, error) {
	return h.automate(ctx, name, actor, action, "", []string{service}, true, nil)
}

// AutomateHostJob plans and runs one job of a stack, as AutomateHostDeploy does
// an action. retry is the caller's explicit choice.
func (h *Handler) AutomateHostJob(ctx context.Context, name, actor, job string, retry bool) (hostdeploy.AutomateResult, error) {
	in, err := h.automateInput(ctx, name, actor, hostdeploy.ActionJob, "", nil)
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	in.Job, in.RetryJob = job, retry
	return h.hostDeploy.Automate(ctx, in, nil)
}

// backupIDVariable is what a backup job reads its run's ID from. Stack variables
// are all prefixed BRINE_VAR_, so none can stand in for it.
const backupIDVariable = "BRINE_BACKUP_ID"

// backupActor is who a scheduled or asked-for backup's records say ran it.
const backupActor = "stack backup"

// AutomateHostBackup runs a stack's backup job, as AutomateHostJob does, with the
// run's ID. It never retries a job whose last attempt has no known exit. before
// runs once the plan is accepted and before anything is sent.
func (h *Handler) AutomateHostBackup(ctx context.Context, name, job, backupID string, before func() error) (hostdeploy.AutomateResult, error) {
	in, err := h.automateInput(ctx, name, backupActor, hostdeploy.ActionJob, "", nil)
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	vars := map[string]string{backupIDVariable: backupID}
	maps.Copy(vars, in.Variables)
	in.Job, in.Variables, in.PerRunVariable = job, vars, backupIDVariable
	return h.hostDeploy.Automate(ctx, in, before)
}

// ownRecords are the deploy records of the stack Brine has now by this name,
// not of a deleted one before it.
func (h *Handler) ownRecords(name string) ([]*hostdeploy.Record, error) {
	st, err := h.store.Get(name)
	if err != nil {
		return nil, err
	}
	return h.hostDeploy.Store.ListSince(name, st.CreatedAt)
}

// knownJobs are the job names Brine has seen for a stack, which the backup form
// suggests: the hooks and image users a plan named, and the jobs it has run.
// This is never the whole list, and unreadable records give none.
func (h *Handler) knownJobs(stack string) []string {
	all, err := h.ownRecords(stack)
	if err != nil {
		return nil
	}
	var out []string
	for _, rec := range all {
		plan, err := hostdeploy.PlanOf(rec)
		if err != nil {
			continue
		}
		for _, hook := range plan.GetHooks() {
			out = append(out, hook.GetJob())
		}
		for _, c := range plan.GetChanges() {
			out = append(out, c.GetJobs()...)
			if c.GetResource().GetKind() == "job" {
				out = append(out, c.GetResource().GetName())
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// RemoveForDelete takes down a stack on this machine before it is deleted, as
// the dill program's down did. confirm is the stack name the person typed; with
// it, the down may run by the stack's labels when its project cannot be used,
// and removes exactly what a down by labels removes.
func (h *Handler) RemoveForDelete(ctx context.Context, name, actor, confirm string) (hostdeploy.AutomateResult, error) {
	stack, err := h.store.Get(name)
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	if host, ok := h.deployHost(stack); !ok || host != hostdeploy.LocalHost {
		return hostdeploy.AutomateResult{}, hostdeploy.ErrNotDeployable
	}
	return h.automate(ctx, name, actor, hostdeploy.ActionDown, confirm, nil, true, nil)
}

// AutomateHostUp is AutomateHostDeploy for a deploy that puts the previous
// containers back if it fails, or deletes the expired snapshots its plan lists
// once it succeeds, or both. A host that cannot is refused.
func (h *Handler) AutomateHostUp(ctx context.Context, name, actor string, rollback, removeSnapshots bool) (hostdeploy.AutomateResult, error) {
	in, err := h.automateInput(ctx, name, actor, hostdeploy.ActionUp, "", nil)
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	in.Rollback, in.RemoveSnapshots = rollback, removeSnapshots
	return h.hostDeploy.Automate(ctx, in, nil)
}

// AutomateHostRecover plans and applies a recover with the caller's choice.
func (h *Handler) AutomateHostRecover(ctx context.Context, name, actor, choice string) (hostdeploy.AutomateResult, error) {
	stack, err := h.store.Get(name)
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	host, deploys := h.deployHost(stack)
	if !deploys {
		return hostdeploy.AutomateResult{}, hostdeploy.ErrNotDeployable
	}
	return h.hostDeploy.Automate(ctx, hostdeploy.PlanInput{Stack: name, Host: host, Actor: actor, Action: hostdeploy.ActionRecover, Recover: choice}, nil)
}

// automate is AutomateHostDeploy, limited to services when it names some.
func (h *Handler) automate(ctx context.Context, name, actor, action, confirm string, services []string, apply bool, before func() error) (hostdeploy.AutomateResult, error) {
	in, err := h.automateInput(ctx, name, actor, action, confirm, services)
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	if !apply {
		in.Transient = true
		rec, err := h.hostDeploy.Plan(ctx, in)
		return hostdeploy.AutomateResult{Record: rec}, err
	}
	return h.hostDeploy.Automate(ctx, in, before)
}

// automateInput is what a request made without the review page plans: the
// stack's host, variables and project, as the page would send them.
func (h *Handler) automateInput(ctx context.Context, name, actor, action, confirm string, services []string) (hostdeploy.PlanInput, error) {
	var none hostdeploy.PlanInput
	stack, err := h.store.Get(name)
	if err != nil {
		return none, err
	}
	host, deploys := h.deployHost(stack)
	if !deploys {
		return none, hostdeploy.ErrNotDeployable
	}
	if h.hostEngineAlignment(stack).Blocked && hostdeploy.NeedsProject(action) {
		return none, ErrHostEngine // stop and down are not gated, as locally
	}
	vars, err := h.hostVariables(name)
	if err != nil {
		return none, ErrHostVariables
	}
	src, err := h.hostSource(ctx, stack)
	if err != nil {
		if hostdeploy.NeedsProject(action) || len(services) > 0 {
			return none, fmt.Errorf("%w: %v", ErrHostSource, err)
		}
		// A stop or down goes on without the project, as on the page; Automate
		// then refuses to run it by labels unless a person typed the name.
		src = hostdeploy.Source{}
	}
	return hostdeploy.PlanInput{
		Stack: name, Host: host, Actor: actor, Entrypoint: stack.EffectiveEntrypoint(),
		Variables: vars, Source: src, Action: action, Confirm: confirm, Services: services,
	}, nil
}

// ErrHostEngine means the stack's config.engine names another engine than the
// one its host reported, so nothing was sent.
var ErrHostEngine = errors.New("config.engine does not match the host's engine")

// hostEngineAlignment checks the stack's entrypoint against its host's engine,
// as the stack page does. A host that has not reported its engine, or a file
// that cannot be read, does not block: the same as for a local stack.
// HostEngineBlocked reports whether the stack's config.engine names another
// engine than its host's, which refuses the actions that use the project.
func (h *Handler) HostEngineBlocked(stack *store.Stack) bool {
	return h.hostEngineAlignment(stack).Blocked
}

func (h *Handler) hostEngineAlignment(stack *store.Stack) engineAlignment {
	content, _ := h.store.ReadPkl(stack.Name)
	return h.engineAlignmentFor(stack, map[string]string{stack.EffectiveEntrypoint(): content})
}

// ErrHostVariables means the stack's variables could not be read, so nothing was sent.
var ErrHostVariables = errors.New("the stack's variables are unavailable")

// ErrHostSource means the stack's files could not be read for the deploy.
var ErrHostSource = errors.New("the stack's source cannot be read")

// ---------------------------------------------------------------- target

// hostTargetRefusal explains why a stack cannot move between targets, or "".
func (h *Handler) hostTargetRefusal(ctx context.Context, stack *store.Stack, to string) string {
	if blocking, err := h.hostDeploy.Store.UnresolvedSince(stack.Name, stack.CreatedAt); err != nil || blocking != nil {
		return "An earlier host deploy request is not resolved."
	}
	// Moving never removes anything, so a stack with containers on its current
	// target is not moved: they would be left behind unmanaged.
	if stack.Host == "" {
		if h.agent == nil || h.agent.Engine() == nil {
			return "The containers on " + h.hostName(hostdeploy.LocalHost) + " cannot be read, so Brine cannot tell the stack has none."
		}
		all, err := h.agent.Engine().ListContainers(ctx)
		if err != nil {
			return "The containers on " + h.hostName(hostdeploy.LocalHost) + " cannot be read, so Brine cannot tell the stack has none."
		}
		for _, c := range all {
			if c.Stack == stack.Name {
				return "The stack has containers on " + h.hostName(hostdeploy.LocalHost) + ". Take them down first: moving a stack never removes anything."
			}
		}
		return ""
	}
	c, err := h.hosts.dir.Client(stack.Host)
	if err != nil {
		return "The current host is not connected, so Brine cannot tell the stack has no containers there."
	}
	list, err := c.ListContainers(ctx, &agentapi.ListContainersRequest{})
	if err != nil {
		return "The current host's containers cannot be read, so Brine cannot tell the stack has none."
	}
	for _, ct := range list.GetContainers() {
		if ct.GetStack() == stack.Name {
			return "The stack has containers on its host. Take them down first: moving a stack never removes anything."
		}
	}
	return ""
}

func (h *Handler) hostSetTarget(w http.ResponseWriter, r *http.Request) {
	if !h.hostDeployOn() {
		w.Header().Set("Cache-Control", "no-store")
		http.NotFound(w, r)
		return
	}
	stack, ok := h.hostAccess(w, r, true)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxHostForm)
	if r.ParseForm() != nil {
		http.Error(w, "Invalid request", http.StatusBadRequest)
		return
	}
	to := r.PostFormValue("host")
	if to == stack.Host {
		h.hostNotice(w, r, hostNoticeData{Tone: "neutral", Title: "No change", Text: "The stack already has this target."})
		return
	}
	if to != "" {
		if _, ok := h.hosts.dir.Get(to); !ok {
			h.hostNotice(w, r, hostNoticeData{Tone: "warn", Title: "Unknown host", Text: "That host is not paired."})
			return
		}
	}
	ctx, cancel := httpx.Detached(r.Context(), 30*time.Second)
	defer cancel()
	made, ok := h.changing(w, r, stack.Name)
	if !ok {
		return
	}
	defer made()
	// The checks and the change happen while no request can start on the stack.
	why, paused := "", false
	var err error
	if r.PostFormValue("move") != "" {
		why, paused, err = h.moveFromLostHost(ctx, stack, to, r.PostFormValue("confirm"))
	} else {
		err = h.hostDeploy.SetTarget(ctx, stack.Name, func() error {
			if why = h.hostTargetRefusal(ctx, stack, to); why != "" {
				return nil
			}
			return h.store.SetHost(stack.Name, to)
		})
	}
	if why != "" {
		h.hostNotice(w, r, hostNoticeData{Tone: "warn", Title: "The target was not changed", Text: why})
		return
	}
	if err != nil {
		var blocked *hostdeploy.BlockedError
		if errors.As(err, &blocked) {
			h.hostNotice(w, r, hostNoticeData{Tone: "warn", Title: "The target was not changed", Text: "An earlier deploy request on this stack is not resolved."})
			return
		}
		h.hostNotice(w, r, hostNoticeData{Tone: "err", Title: "The target was not changed", Text: safeError(err)})
		return
	}
	w.Header().Set("HX-Refresh", "true")
	text := "Nothing was moved or removed."
	if paused {
		text += " Git auto-deploy is now off."
	}
	h.hostNotice(w, r, hostNoticeData{Tone: "ok", Title: "Target changed", Text: text})
}

// lostHost reports whether the host cannot be asked anything about its stacks,
// and whether it is still paired.
func (h *Handler) lostHost(id string) (lost, paired bool) {
	host, paired := h.hosts.dir.Get(id)
	return !paired || !host.Connected || host.Refused != "", paired
}

// moveFromLostHost binds a stack whose host cannot be reached to another
// target, keeping its recipe and files, once its name was typed. What runs on
// the old host stays unknown and nothing is sent anywhere. Git auto-deploy is
// turned off first, so that the next deploy is one a person reviews.
func (h *Handler) moveFromLostHost(ctx context.Context, stack *store.Stack, to, confirm string) (why string, paused bool, err error) {
	if stack.Host == "" {
		return "Only a stack on a paired host that cannot be reached is moved this way.", false, nil
	}
	lost, paired := h.lostHost(stack.Host)
	if !lost {
		return "The current host is connected. Take the stack down there, then set the target.", false, nil
	}
	if confirm != stack.Name {
		return "Type the stack's name exactly to move it.", false, nil
	}
	change := func() error {
		if stack.Git != nil && stack.Git.AutoDeploy {
			if err := h.pauseAutoDeploy(stack.Name); err != nil {
				return err
			}
			paused = true
		}
		return h.store.SetHost(stack.Name, to)
	}
	if paired {
		// It may come back and answer.
		return "", paused, h.hostDeploy.SetTarget(ctx, stack.Name, change)
	}
	err = h.hostDeploy.LeaveHost(ctx, stack.Name, stack.Host, change)
	return "", paused, err
}

// addHostTarget fills the stack page's host fields.
func (h *Handler) addHostTarget(ctx context.Context, d *stackDetailData, stack *store.Stack) {
	if h.hostDeployOn() {
		for _, host := range h.hosts.dir.List() {
			name := host.Name
			if name == "" {
				name = host.ID
			}
			d.HostChoices = append(d.HostChoices, targetChoice{ID: host.ID, Name: name, Selected: host.ID == stack.Host})
		}
	}
	id, deploys := h.deployHost(stack)
	if stack.Host != "" && deploys {
		// Delete needs the host. Without it only Brine's record can go.
		host, paired := h.hosts.dir.Get(stack.Host)
		d.HostGone = !paired
		d.ForgetOffered = !paired || !host.Connected || host.Refused != ""
	}
	if !deploys {
		if stack.Host == "" {
			d.LocalDeploy, d.LocalDeploysOff = true, h.localDeploysOffReason()
		}
		return
	}
	d.HostDeploy, d.LocalDeploy = true, id == hostdeploy.LocalHost
	d.Movable = h.moves != nil && len(d.HostChoices) > 0 && !d.ForgetOffered
	if d.LocalDeploy && h.localStackData != "" {
		d.LocalDataPath = filepath.Join(h.localStackData, stack.Name)
	}
	d.GitAutoDeploys = h.GitAutoDeploys(stack)
	d.DataUnknown = readOnly(h.unknownData(stack, nil, nil, nil), mayOfContext(ctx))
	d.Earlier = h.earlierVersionOf(ctx, stack, id)
	d.GitAutoStatus = h.gitAutoStatusFor(stack)
	d.HostName = h.hostName(id)
	// Only what the host lists is offered. If it cannot be asked, nothing beyond
	// Plan is offered and the page says why.
	askCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	actions, aerr := h.hostDeploy.Actions(askCtx, id)
	cancel()
	if aerr != nil {
		d.HostActionsUnknown = true
	}
	for _, a := range actions {
		switch a {
		case hostdeploy.ActionUpdate:
			d.HostCanUpdate = true
		case hostdeploy.ActionStart:
			d.HostCanStart = true
		case hostdeploy.ActionStop:
			d.HostCanStop = true
		case hostdeploy.ActionRestart:
			d.HostCanRestart = true
		case hostdeploy.ActionDown:
			d.HostCanDown = true
		case hostdeploy.ActionTeardown:
			d.HostCanTeardown = true
		case hostdeploy.ActionJob:
			d.HostCanRunJob = true
		}
	}
	d.HostCanRecover = slices.Contains(actions, hostdeploy.ActionRecover)
	if d.HostCanUpdate {
		// An update pulls what the host's plan lists, so it needs the list.
		askCtx, cancel = context.WithTimeout(ctx, 3*time.Second)
		support, err := h.hostDeploy.Supports(askCtx, id)
		cancel()
		if err != nil || !support.PlanImages {
			d.HostCanUpdate, d.HostNoUpdate = false, "Update is not offered: this host's agent does not report the stack's images. Update the agent. "
		}
	}
	if all, err := h.hostContainers(ctx, id); err == nil {
		d.SetAside = setAsideNames(all[stack.Name])
	}
	rec, err := h.hostDeploy.Store.UnresolvedSince(stack.Name, stack.CreatedAt)
	// While Brine is running a request, set-aside containers are that update
	// at work. After one that ended unknown, it is acknowledged first.
	if rec != nil && len(d.SetAside) > 0 {
		if h.HostRunActive(stack.Name, rec.RequestID) {
			d.SetAside = nil
		} else {
			d.RecoverBlocked = true
		}
	}
	// A paired host may still answer a request; a removed one never does. Records
	// that cannot be read are not known to hold none.
	d.ForgetUnresolved = rec != nil
	if err != nil || (rec != nil && !d.HostGone) {
		d.ForgetOffered = false
	}
	switch {
	case err != nil:
		d.HostNote = "Saved host deploy state cannot be read, so this stack cannot be deployed."
	case rec != nil:
		d.HostNote, d.HostPending = "A deploy request to "+d.HostName+" has no final answer.", true
	}
}

// setAsideNames are the containers an update set aside.
func setAsideNames(containers []engine.ContainerInfo) []string {
	var out []string
	for _, c := range containers {
		if engine.SetAside(c) {
			out = append(out, strings.TrimPrefix(c.Name, "/"))
		}
	}
	sort.Strings(out)
	return out
}

// hostContainers reads the containers a host's engine has, by stack. An error
// means they were not read, which is not the same as having none.
func (h *Handler) hostContainers(ctx context.Context, host string) (map[string][]engine.ContainerInfo, error) {
	c, err := h.deployClient(host)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	list, err := c.ListContainers(ctx, &agentapi.ListContainersRequest{})
	if err != nil {
		return nil, err
	}
	out := map[string][]engine.ContainerInfo{}
	for _, ct := range list.GetContainers() {
		if ct.GetStack() == "" {
			continue
		}
		info := engine.ContainerInfo{
			ID: ct.GetId(), Name: ct.GetName(), Image: ct.GetImage(), State: ct.GetState(), Status: ct.GetStatus(),
			Ports: ct.GetPorts(), Labels: ct.GetLabels(), Stack: ct.GetStack(),
			HealthStatus: ct.HealthStatus, HealthConfigured: ct.HealthConfigured, RestartCount: ct.RestartCount,
			HoldsStorage: ct.GetHoldsStorage(),
		}
		if ct.GetCreatedAt() != nil {
			info.Created = ct.GetCreatedAt().AsTime()
		}
		out[info.Stack] = append(out[info.Stack], info)
	}
	return out, nil
}

// EngineKind is "docker" of the engine ID "docker:…".
func (d *hostReviewData) EngineKind() string {
	kind, _, _ := strings.Cut(d.Engine, ":")
	return kind
}

// FailedOutput reads the last lines of what failed in rec, for the owner who is
// looking now.
func (h *Handler) FailedOutput(ctx context.Context, rec *hostdeploy.Record) []hostdeploy.Output {
	if h.hostDeploy == nil {
		return nil
	}
	return h.hostDeploy.Output(ctx, rec)
}
