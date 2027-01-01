package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/umayr/brine/internal/findings"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/registrylogin"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// deployPages plan, review and send what a stack's host is asked to do.
type deployPages struct{ *Handler }

func (h *deployPages) routes(r router) {
	// The output stream must not be cut by a request timeout.
	r.Post("/web/stacks/{host}/{name}/host/apply", h.hostApply)
	r.Get("/web/stacks/{host}/{name}/host/output", h.hostOutput)
	r.Post("/web/stacks/{host}/{name}/host/update-pull", h.hostUpdatePull)
	r.Post("/web/stacks/{host}/{name}/host/plan", h.hostPlan)
	r.Post("/web/stacks/{host}/{name}/host/discard", h.hostRecordAction("discard"))
	r.Get("/web/stacks/{host}/{name}/host/review", h.hostWaiting)
	r.Post("/web/stacks/{host}/{name}/host/cancel", h.hostRecordAction("cancel"))
	r.Post("/web/stacks/{host}/{name}/host/acknowledge", h.hostRecordAction("acknowledge"))
	r.Post("/web/stacks/{host}/{name}/host/fence", h.hostRecordAction("fence"))
	r.Post("/web/stacks/{host}/{name}/host", h.hostSetTarget)
	r.Get("/web/stacks/{host}/{name}/host/status", h.hostStatus)
	r.Get("/web/stacks/{host}/{name}/host/waits", h.hostWaits)
	r.Get("/web/stacks/{host}/{name}/host/history", h.hostHistory)
	r.Get("/web/stacks/{host}/{name}/host/snapshots", h.hostSnapshots)
	r.Get("/web/stacks/{host}/{name}/host/kept", h.hostKept)
	r.Post("/web/stacks/{host}/{name}/host/kept/remove", h.hostRemoveKept)
	r.Get("/web/stacks/{host}/{name}/drift", h.stackDrift)
	r.Get("/web/stacks/{host}/{name}/jobs", h.stackJobs)
	r.Get("/web/stacks/{host}/{name}/volumes", h.stackVolumeNote)
	r.short.Post("/web/stacks/{host}/{name}/approval/on", h.stackApproval(true))
	r.short.Post("/web/stacks/{host}/{name}/approval/off", h.stackApproval(false))
}

// Deploying a stack to a paired host. The stack's target is the host named in
// its own record; no request can name another one. Brine keeps what it asked
// for and Dill's answers; Dill owns the plan and the outcome.

// stackVolumeNote says which volumes deleting the stack leaves behind, for the
// question asked before it.
func (h *deployPages) stackVolumeNote(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.hostAccess(w, r, false)
	if !ok {
		return
	}
	if stack.Approval != nil && stack.Approval.Required {
		http.Error(w, "This stack needs a second person. Turn that off under Details before deleting it.", http.StatusConflict)
		return
	}
	host, _ := h.Deploys.Host(stack)
	on := h.hostName(host)
	names, unknown := []string(nil), true
	if host != "" {
		names, unknown = h.Deploys.Requests.StackVolumes(r.Context(), host, stack.ID)
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	// The dialog offers to remove the files Brine wrote, when there are any.
	if host != "" {
		if n, err := h.Deploys.Requests.SecretFilesWritten(stack.ID, host); err == nil && n > 0 {
			w.Header().Set("X-Brine-Secret-Files", strconv.Itoa(n))
		}
	}
	// Said before the delete it goes with, a line for each.
	defer h.triggerNote(r.Context(), w, stack)
	if host != "" {
		defer fmt.Fprintf(w, "\nSecret files and uploaded project files stay on %s."+
			"\nImages left there stay; Teardown removes them."+
			"\nSaved data stays where the stack file's save command put it.", on)
		defer h.keptNote(r.Context(), w, stack.Name, host)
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

// keptNote names the containers a take-over left stopped, which deleting the
// stack leaves on the host.
func (h *deployPages) keptNote(ctx context.Context, w io.Writer, stack, host string) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	kept, err := h.Deploys.Requests.KeptContainers(ctx, stack, host)
	if err != nil {
		fmt.Fprintf(w, "\nWhether old containers are kept on %s is unknown.", h.hostName(host))
		return
	}
	var names []string
	for _, c := range kept {
		names = append(names, c.GetKeptAs())
	}
	if len(names) > 0 {
		fmt.Fprintf(w, "\nOld containers kept by a take-over stay on %s: %s.", h.hostName(host), strings.Join(names, ", "))
	}
}

// triggerNote adds what deleting the stack does to its schedules and triggers,
// when it has any or they cannot be read.
func (h *deployPages) triggerNote(ctx context.Context, w io.Writer, stack *store.Stack) {
	if h.Webhooks == nil {
		return
	}
	triggers, err := h.Webhooks.Triggers(ctx)
	id := webhooks.StackID(stack.ID, stack.CreatedAt)
	if err != nil || slices.ContainsFunc(triggers, func(t webhooks.Trigger) bool { return t.StackID == id }) {
		fmt.Fprint(w, "\nIts schedules and triggers are deleted too.")
	}
}

type stackJobsData struct {
	Jobs []string
	// Problem says why the jobs are not known. Held says that nothing evaluated
	// the recipe, because an agent wrote it.
	Problem string
	Held    bool
}

// NoJob says that a stack's recipe does not have the job a backup names.
func NoJob(job string) string { return fmt.Sprintf("The stack has no job %q.", job) }

// recipeJobs are the jobs of the stack's saved recipe, evaluated from the files and variables a plan would send.
func (h *Handler) recipeJobs(ctx context.Context, stack *store.Stack) stackJobsData {
	var data stackJobsData
	jobs, err := h.Agent.Dill().Jobs(ctx, stack.PklPath)
	data.Jobs = jobs
	if err != nil {
		_, held := hostdeploy.HeldReason(err)
		data.Problem, data.Held = cmp.Or(held, err.Error()), held != ""
	}
	return data
}

// stackJobs lists the jobs of the stack's recipe for Run job.
func (h *deployPages) stackJobs(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.hostAccess(w, r, false)
	if !ok {
		return
	}
	h.render(w, "stack-jobs", h.recipeJobs(r.Context(), stack))
}

// ---------------------------------------------------------------- view models

// hostOtherVolume is a volume Dill did not make, and the Compose project that
// labelled it, if one did.
type hostOtherVolume struct{ Name, Project string }

// goneService is a service that left the recipe and still has a container on
// the host. Shares names the recipe's services that mount what it mounts.
type goneService struct {
	Name   string
	Shares []string
}

type hostReviewData struct {
	// EndsWaitOf is who has another review waiting, which sending this one ends.
	EndsWaitOf                         string
	Ref                                string
	Stack, HostName, RequestID, Engine string
	Source, Revision, Digest           string
	planDiff
	// SavedLogins names the registries pulled from with a saved login.
	SavedLogins []string
	// Destination is where the stack's variables send its copies.
	Destination *stackDestination
	// Imports are the files the recipe imports, and ImportsUnknown says that they
	// could not be listed.
	Imports        []string
	ImportsUnknown bool
	// Gone are the services a deploy's review names as no longer in the recipe,
	// and RemovesGone says it removes their containers.
	Gone        []goneService
	RemovesGone bool
	// Recreates says it recreates every container, changed or not.
	Recreates bool
	// Replaces offers to take over containers Dill did not make.
	Replaces *takeOverOffer
	TakeOver bool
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
	// DeletesData is a teardown that deletes the stack's volumes, and
	// DeletedVolumes names them.
	DeletesData    bool
	DeletedVolumes []string
	// Update is a deploy of fresh images. Pulled says they were pulled before
	// the plan. A review of any other is always offered to apply.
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
	// NeverPulled names the services an update did not pull for.
	NeverPulled []string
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
	// whether it puts the previous containers back if it fails.
	Deploys, Rollback bool
	ActionName        hostdeploy.Action
	// Recover is "previous" or "current" for a recover's review.
	Recover hostdeploy.RecoverChoice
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

// Diff is what the plan changes, for ui/plan-diff.
func (d *hostReviewData) Diff() *planDiff { return &d.planDiff }

// Choices are what was asked for with this plan, as the plan form's fields: a
// control of the review plans again with one of them changed.
func (d *hostReviewData) Choices() map[string]string {
	on := func(is bool) string {
		if is {
			return "on"
		}
		return ""
	}
	out := map[string]string{
		"action": string(d.ActionName), "recover": string(d.Recover), "goback": d.GoBack, "job": d.Job, "retry_job": on(d.Retry),
		"skip": d.Data.SkipList, "restore": d.Data.RestoreList, "accept": d.Data.AcceptList, "remove": d.Data.RemoveChoice,
		"prune": on(d.RemovesGone), "recreate": on(d.Recreates), "replace": "",
	}
	if d.Deploys {
		out["rollback"] = cmp.Or(on(d.Rollback), "off")
	}
	if d.Replaces != nil && d.Replaces.Chosen {
		out["replace"] = d.Replaces.IDs
	}
	if d.DeletesData {
		out["volumes"] = "delete"
	}
	if d.Pulled {
		out["request"] = d.RequestID
	}
	return out
}

type hostResourceRow struct {
	Kind, Name, Verb, State, Reason, Detail string
}

type hostNoticeData struct {
	Tone, Title, Text string
	// SecretsOf is the "host/name" of the stack whose Secrets panel settles the
	// refusal.
	SecretsOf string
	// RetryJob names the job whose retry the page may offer: set only when Dill
	// refused it for having no known exit.
	RetryJob    string
	Diagnostics []string
	// Code and Detail are the host's reason and words as it gave them.
	Code, Detail string
	// Job is the manual job the refusal asks for.
	Job string
	// GoBack keeps a review offered from a refusal on the same earlier version,
	// and Remove on the same choice about expired snapshots.
	GoBack, Remove string
	// WithoutRollback is the deploy or update to offer a review of without
	// rollback, after a refusal that rollback caused. Recover offers recovery.
	WithoutRollback hostdeploy.Action
	Recover         bool
	// Unknown are the services a data_unknown refusal is over, with the ways on.
	Unknown []unknownView
	// Replaces offers to take over containers Dill did not make.
	Replaces *takeOverOffer
	// Network is an external network the host does not have, which may be made
	// there before the same Plan is asked for again.
	Network *missingNetwork
}

func reviewView(ctx context.Context, h *Handler, rec *hostdeploy.Record) (*hostReviewData, error) {
	rec = hostdeploy.ShownRecord(ctx, rec)
	plan, err := hostdeploy.PlanOf(rec)
	if err != nil {
		return nil, err
	}
	d := &hostReviewData{Stack: rec.Stack, Ref: h.refOf(rec.StackID, rec.Host, rec.Stack), HostName: h.hostName(rec.Host), RequestID: rec.RequestID, Engine: rec.EngineID,
		Source: rec.Source, Revision: rec.Revision, Digest: rec.ArchiveDigest, TakeOver: rec.TakeOver,
		Action: actionLabel(rec.ActionName()), Fallback: fallbackText(rec.Fallback), Removal: !hostdeploy.IsDeploy(rec.ActionName()), Update: rec.ActionName() == hostdeploy.ActionUpdate,
		Pulled: rec.PulledFirst(), Teardown: rec.ActionName() == hostdeploy.ActionTeardown, Foreign: rec.NotDeployedByBrine}
	d.OwnerOnly = !mayOfContext(ctx).CanOwn()
	d.SavedLogins = rec.SavedLogins
	d.Approval = h.deploys.approvalOf(ctx, rec)
	d.Job, d.Retry = rec.Job()
	d.DeletesData, d.DeletedVolumes = rec.DeletesData(), rec.DeletedVolumes()
	d.Deploys, d.ActionName, d.Recover = hostdeploy.IsDeploy(rec.ActionName()), rec.ActionName(), rec.Recover()
	d.Rollback = rec.Rollback()
	d.RemovesGone, d.Recreates = rec.RemovesServices(), rec.Recreates()
	if rec.ActionName() == hostdeploy.ActionUp {
		d.Replaces = offerTakeOver(ctx, rec.Stack, plan.GetHeld(), len(rec.TakesOver()) > 0)
	}
	d.Volumes, d.VolumesUnknown = rec.TakeOverVolumes, rec.VolumesUnknown
	for _, name := range d.Volumes {
		if project, ok := rec.OtherVolumes[name]; ok {
			d.OtherVolumes = append(d.OtherVolumes, hostOtherVolume{name, project})
		} else {
			d.EarlierVolumes = append(d.EarlierVolumes, name)
		}
	}
	d.TakeOverResources = rec.TakeOverResources || (len(d.Volumes) == 0 && !d.VolumesUnknown)
	if d.GoBack, d.GoBackWhat = rec.GoBack, findings.EarlierWhat(rec); d.GoBack != "" {
		d.GoBackAt = earlierAt(rec)
		d.HasData = hasData(plan)
		d.Changed, d.ChangedKnown = h.Deploys.ChangedSince(rec)
	}
	if stack, err := h.Stacks.Get(rec.StackID); err == nil {
		// What waits is on the stack's page, which also says when it cannot be read.
		if now, err := h.Deploys.Waiting(stack); err == nil && now.Review != nil && now.Review.RequestID != rec.RequestID {
			d.EndsWaitOf = personName(now.Review.Waits.By)
		}
	}
	d.Imports, d.ImportsUnknown = plan.GetImports(), plan.GetImportsUnknown()
	// Records that cannot be read leave the IDs without their tags.
	records, _ := h.Deploys.SeenRecords(ctx, rec.StackID)
	d.planDiff = *h.deploys.planDiff(rec, plan, deploys.ImageRefs(records))
	h.addPlanFiles(ctx, d, rec)
	for _, c := range plan.GetChanges() {
		// A deploy keeps, or with "Also remove" removes, only the containers of
		// services that left the recipe.
		of, verb := c.GetResource(), c.GetVerb()
		if d.Deploys && of.GetKind() == "container" && (verb == "keep" || verb == "remove") {
			d.Gone = append(d.Gone, goneService{Name: cmp.Or(of.GetService(), of.GetName()), Shares: c.GetServices()})
		}
		if of.GetKind() == "folder" && verb == "create" && namedLikeAFile(of.GetName()) {
			d.FileFolders = append(d.FileFolders, of.GetName())
		}
	}
	// A job run's checks are those of what it binds.
	if checks := plan.GetChecks(); checks != nil && (d.Deploys || d.Job != "") {
		d.Checked = true
		d.Checks, d.Passed, d.Failed = hostChecks(checks.GetItems())
	}
	// A plan never pulls, so an empty one says an update has nothing to do only
	// when the images were pulled first.
	d.Data = h.deploys.dataReview(ctx, rec, plan)
	d.Unsettled = d.Deploys && len(d.Changes) == 0 && h.Deploys.Unsettled(rec.StackID)
	d.AgentSource = rec.AgentSource && d.Deploys && len(d.Changes) == 0 && rec.GoBack == "" && rec.Base == ""
	d.Nothing = len(d.Changes) == 0 && len(d.Hooks) == 0 && !d.TakeOver && d.Failed == 0 && (!d.Update || d.Pulled) && len(d.Data.Accepting) == 0 && !d.Data.Removing && !d.Unsettled && !d.AgentSource
	return d, nil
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

// doneWords is what a request that succeeded did.
func doneWords(rec *hostdeploy.Record) string {
	job, _ := rec.Job()
	switch {
	case len(rec.Restores()) > 0:
		return "Data restored"
	case len(rec.Accepts()) > 0:
		return "Deployed, " + strings.ToLower(rec.DataAction())
	case rec.DeletesData():
		return "Torn down, data deleted"
	case rec.GoBack != "":
		return "Went back to " + findings.EarlierWhat(rec)
	case job != "" && rec.ActionName() == hostdeploy.ActionJobStart:
		return "Started job " + job
	case job != "":
		return "Ran " + job
	}
	switch rec.ActionName() {
	case hostdeploy.ActionUpdate:
		return "Updated"
	case hostdeploy.ActionStart:
		return "Started"
	case hostdeploy.ActionStop:
		return "Stopped"
	case hostdeploy.ActionRestart:
		return "Restarted"
	case hostdeploy.ActionDown:
		return "Taken down"
	case hostdeploy.ActionTeardown:
		return "Torn down"
	case hostdeploy.ActionRecover:
		return "Recovered " + string(rec.Recover()) + " containers"
	case hostdeploy.ActionSave:
		return "Backed up"
	}
	return "Deployed"
}

func actionLabel(a hostdeploy.Action) string {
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
	case hostdeploy.ActionJob, hostdeploy.ActionJobStart:
		return "Run job"
	case hostdeploy.ActionRecover:
		return "Recover"
	case hostdeploy.ActionSave:
		return "Backup"
	}
	return "Deploy"
}

// RefusalWords is what the stack page says of a refusal, for the API to say
// too: the notice's text and its located lines. Like the page, it names secrets
// and files and never a value.
func (h *Handler) RefusalWords(ctx context.Context, stack store.StackID, err error) string {
	n := h.hostMessage(ctx, err)
	if st, getErr := h.Stacks.Get(stack); getErr == nil {
		n = h.deploys.stackMessage(ctx, st, err)
	}
	full := func(s string) string { return strings.TrimSuffix(sentence(s), ".") + "." }
	words := []string{full(n.Text)}
	if n.Code != "" {
		words = append(words, "Reason reported: "+n.Code+".")
	}
	// Where the text points at the names below it, they are part of it.
	if n.Detail != "" && hostdeploy.ReasonOf(err) == "bind_conflict" {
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
func (h *deployPages) stackMessage(ctx context.Context, stack *store.Stack, err error) hostNoticeData {
	err = hostdeploy.ShownError(ctx, err)
	n := h.hostMessage(ctx, err)
	var refused *hostdeploy.Refused
	if !errors.As(err, &refused) {
		return n
	}
	if refused.Reason() == "secret_file_unavailable" && !onlyConflicting(refused.Refusal) {
		n.SecretsOf = h.at(stack)
	}
	if refused.Reason() == hostdeploy.ReasonDataUnknown {
		n.Unknown = h.unknownData(ctx, stack, nil, nil, nil)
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
	n.Text = outside + "."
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

// hostMessage turns an error into words for the page. Dill's refusals are shown
// as the host gave them.
func (h *Handler) hostMessage(ctx context.Context, err error) hostNoticeData {
	err = hostdeploy.ShownError(ctx, err)
	n := hostNoticeData{Tone: "err", Title: "Not done"}
	var refused *hostdeploy.Refused
	var blocked *hostdeploy.BlockedError
	var jobs *hostdeploy.HeldError
	var secret *secretfiles.Error
	var refusedHost *hosts.RefusedError
	var source *hostdeploy.SourceError
	var timeout *hostdeploy.TimeoutError
	_, held := hostdeploy.HeldReason(err)
	switch {
	case errors.Is(err, hostdeploy.ErrNeedsApproval):
		n.Title = "Waiting for approval"
		n.Text = approvalWhy(err) + " Nothing was sent."
	case held != "":
		n.Text = sentence(held) + ". Nothing was sent."
	case errors.As(err, &blocked):
		n.Title = "Blocked by an earlier request"
		n.Text = fmt.Sprintf("Request %.8s has no final answer yet. Settle it on the stack's Overview first.", blocked.Record.RequestID)
	case errors.As(err, &jobs):
		n.Text = jobs.Error() + " Nothing was sent."
	case errors.As(err, &refused):
		n.Title, n.Code = "The host refused the request", refused.Refusal.GetReason()
		n.Text = "Reason: " + strings.ReplaceAll(n.Code, "_", " ")
		if sentence, ok := findings.RefusalSentences[n.Code]; ok {
			n.Text = strings.TrimSuffix(sentence+" Nothing was sent", ".")
		}
		if refused.Refusal.GetReason() == "bind_conflict" {
			// Dill's detail names the paths, relative to the stack's folder on the host.
			n.Title = "Files on the host would be overwritten"
			n.Text = "Nothing was changed. Move or delete the files the host names, then try again"
		}
		if refused.Refusal.GetReason() == "data_left_behind" {
			n.Title = "Data would be left behind"
			n.Text = "Nothing was changed. Move the data to the new path on the host, then try again"
		}
		conflicting := onlyConflicting(refused.Refusal)
		if files := refusedSecretFiles(refused.Refusal); files != "" && !conflicting {
			n.Text += ". Secret files the host cannot use: " + files
		}
		for _, d := range refused.Refusal.GetDiagnostics() {
			n.Diagnostics = append(n.Diagnostics, fmt.Sprintf("%s:%d: %s", d.GetFile(), d.GetLine(), d.GetMessage()))
		}
		n.Diagnostics = append(n.Diagnostics, findings.CheckLines(refused.Refusal.GetChecks())...)
		n.Detail, n.Job = refused.Refusal.GetDetail(), refused.Refusal.GetJob()
		// Dill's detail says who grants what and what to do.
		if conflicting && n.Detail != "" {
			n.Text, n.Detail = strings.TrimSuffix(n.Detail, ".")+". Nothing was sent", ""
		}
		// Which image is gone, what holds a container's name, what the engine could
		// not do, or what the request got wrong is in Dill's words alone, so they are
		// not folded away.
		if reason := refused.Refusal.GetReason(); slices.Contains([]string{"image_unavailable", "invalid_request", "ownership_conflict", "engine_error"}, reason) && n.Detail != "" {
			n.Text += ". " + sentence(n.Detail)
			n.Detail = ""
		}
		if refused.Refusal.GetBlockingRequestId() != "" {
			n.Text += fmt.Sprintf(". Blocked by request %.8s on the host.", refused.Refusal.GetBlockingRequestId())
		}
		n.Recover = refused.Reason() == hostdeploy.ReasonUpdateInterrupted
	case errors.Is(err, deploys.ErrPauseAutoDeploy):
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
	case errors.Is(err, deploys.ErrSource):
		n.Title, n.Tone = "The source cannot be read", "err"
		n.Text = sentence(safeError(err)) + ". Nothing was sent."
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
		n.Text = "It has read-only access or its engine is unreachable."
	case errors.Is(err, hostdeploy.ErrNotFound):
		n.Title = "The review changed"
		n.Text = "This review was replaced by a newer one or no longer exists, so nothing was sent. Plan again to review the current state."
	case errors.Is(err, hostdeploy.ErrUnreadable):
		n.Title, n.Tone = "Saved deploy state is unreadable", "err"
		n.Text = "Nothing was changed. Brine will not deploy this stack until the state under host-deploys can be read."
		if unreadable := (*hostdeploy.UnreadableError)(nil); errors.As(err, &unreadable) {
			n.Text = "Cannot read " + strings.Join(unreadable.Files, ", ") + ". It may be a request that is not resolved, so Brine will not deploy this stack until it can be read or is removed."
		}
	case errors.Is(err, hostdeploy.ErrNotReviewed):
		n.Text = sentence(err.Error()) + ". Nothing was sent now."
	case errors.Is(err, hostdeploy.ErrFileTooLarge):
		n.Text = sentence(err.Error()) + ", so it was not read."
	case errors.As(err, &timeout):
		n.Title, n.Text = planTimeoutTitles[timeout.Phase], "Nothing was planned; try again."
	case errors.As(err, new(*hostdeploy.NotSent)):
		// Brine's own errors, lowercase as errors are; the page shows a sentence.
		n.Text = sentence(err.Error()) + ". Nothing was sent."
	default:
		n.Title, n.Tone = "Unavailable", "err"
		n.Text = "The call to the host failed: " + safeError(err) + ". Nothing is known about it from here."
		if auth.Held(ctx) {
			n.Text = "The call to the host failed. Nothing is known about it from here."
		}
	}
	// What a host or a provider of secrets said in its own words.
	if auth.Held(ctx) {
		if errors.As(err, &refusedHost) {
			n.Text = "Nothing was sent."
		}
		if errors.As(err, &secret) {
			n.Text = "Nothing was sent. An owner can see why."
		}
	}
	return n
}

func safeError(err error) string {
	s := err.Error()
	if len(s) > 200 {
		s = s[:200]
	}
	return strings.ReplaceAll(s, "\n", " ")
}

// sentence starts s with a capital letter.
func sentence(s string) string { return findings.Sentence(s) }

// ---------------------------------------------------------------- plan

// planTimeoutTitles say which phase of a Plan ran out of time.
var planTimeoutTitles = map[hostdeploy.Phase]string{
	hostdeploy.PhaseStack:  "Another request on this stack didn't finish in time",
	hostdeploy.PhaseAnswer: "The host didn't answer in time",
	hostdeploy.PhaseUpload: "The upload to the host didn't finish in time",
}

func (h *deployPages) hostPlan(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.hostAccess(w, r, true)
	if !ok {
		return
	}
	host, deployable := h.Deploys.Host(stack)
	if !deployable {
		h.hostNotice(w, r, hostNoticeData{Tone: "err", Title: "This stack deploys locally", Text: "Choose a host as its target first."})
		return
	}
	action := hostdeploy.Action(r.PostFormValue("action"))
	// A save is only Brine's backup, never reviewed.
	if !hostdeploy.KnownAction(action) || action == hostdeploy.ActionSave {
		h.hostNotice(w, r, hostNoticeData{Tone: "err", Title: "Not done", Text: "That action is not available for host stacks."})
		return
	}
	goBack := r.PostFormValue("goback")
	if goBack != "" && action != "" && action != hostdeploy.ActionUp {
		h.hostNotice(w, r, hostNoticeData{Tone: "err", Title: "Not done", Text: "Only a deploy goes back to an earlier version. Nothing was sent."})
		return
	}
	if action == hostdeploy.ActionUpdate && !h.Deploys.EngineBlocked(stack) {
		h.hostUpdatePlan(w, r, stack)
		return
	}
	// Each phase of the Plan has its own bound (hostdeploy.PlanAnswerTimeout,
	// PlanUploadTimeout); the page's request is not bounded again here.
	in := hostdeploy.PlanInput{
		Actor: auth.Identity(r), Action: action,
		Job: strings.TrimSpace(r.PostFormValue("job")), RetryJob: r.PostFormValue("retry_job") == "on",
		Recover: hostdeploy.RecoverChoice(r.PostFormValue("recover")),
		// Only this review asks to delete data, and only a teardown can.
		DeleteData: r.PostFormValue("volumes") == "delete",
	}
	if err := dataChoices(r, &in); err != nil {
		h.hostNotice(w, r, hostNoticeData{Tone: "err", Title: "Not done", Text: sentence(err.Error()) + ". Nothing was sent."})
		return
	}
	in.GoBack = goBack
	// A deploy rolls back unless the review turned it off, or the host cannot. A
	// restore or an accept runs an earlier deploy, which has no rollback.
	if hostdeploy.IsDeploy(action) && len(in.Restore)+len(in.AcceptData) == 0 {
		in.Rollback = chosen(r.PostFormValue("rollback"))
	}
	in.RemoveSnapshots = chosen(r.PostFormValue("remove"))
	chooseServiceRemoval(&in, r.PostFormValue("prune"))
	in.Recreate = r.PostFormValue("recreate") == "on"
	// Dill always puts the old containers back when a take-over fails.
	if ids := r.PostFormValue("replace"); ids != "" {
		in.Replace, in.Rollback = strings.Split(ids, ","), hostdeploy.Must
	}
	var notes []string
	rec, err := h.Deploys.Review(r.Context(), stack, in, &notes)
	err = hostdeploy.ShownError(r.Context(), err)
	switch timeout := (*hostdeploy.TimeoutError)(nil); {
	case errors.Is(err, deploys.ErrEngine):
		h.hostNotice(w, r, hostNoticeData{Tone: "err", Title: "Engine mismatch", Text: h.hostEngineAlignment(stack).Warning + " Change the recipe's engine before planning. Nothing was sent."})
		return
	case errors.Is(err, deploys.ErrVariables):
		h.hostNotice(w, r, hostNoticeData{Tone: "err", Title: "Variables unavailable", Text: "Nothing was sent."})
		return
	case errors.Is(err, deploys.ErrSource):
		h.hostNotice(w, r, hostNoticeData{Tone: "err", Title: "The source cannot be read", Text: strings.TrimPrefix(safeError(err), deploys.ErrSource.Error()+": ")})
		return
	case errors.As(err, &timeout):
		// Whatever was under way, no review was stored.
		h.hostNotice(w, r, hostNoticeData{Tone: "err", Title: planTimeoutTitles[timeout.Phase], Text: "Nothing was planned; try again."})
		return
	}
	if err != nil {
		n := h.stackMessage(r.Context(), stack, err)
		if job := strings.TrimSpace(r.PostFormValue("job")); hostdeploy.NeedsRetry(err, job) {
			n.RetryJob = job
		}
		rollback := r.PostFormValue("rollback")
		if hostdeploy.IsDeploy(action) && rollback != "off" {
			offerWithoutRollback(&n, action, err)
		}
		n.GoBack, n.Remove = goBack, r.PostFormValue("remove")
		var refused *hostdeploy.Refused
		if (action == "" || action == hostdeploy.ActionUp) && errors.As(err, &refused) {
			if n.Replaces = offerTakeOver(r.Context(), stack.Name, refused.Refusal.GetHeld(), len(in.Replace) > 0); n.Replaces != nil && !n.Replaces.Chosen {
				// The offer below says what stands in the way.
				n.Title, n.Text = "Containers already run here", "Nothing was sent."
				n.WithoutRollback, n.Diagnostics = "", nil
			}
		}
		if name := missingExternalNetwork(err); name != "" && auth.Opens(r.Context(), "/resources/networks") {
			n.Network = &missingNetwork{Host: host, Name: name, Action: string(action), Rollback: rollback}
			n.Text = "The host has no network " + name + ", which the stack file names as external. Nothing was sent."
			n.Diagnostics = nil
		}
		h.hostNotice(w, r, n)
		return
	}
	d, err := reviewView(r.Context(), h.Handler, rec)
	if err != nil {
		h.hostNotice(w, r, hostNoticeData{Tone: "err", Title: "The plan cannot be shown", Text: "It was stored but could not be read back."})
		return
	}
	if auth.Held(r.Context()) {
		notes = nil
	}
	d.Notes, d.Destination = notes, h.backups.reviewDestination(stack)
	d.Redeploys = h.redeploys(r.Context(), stack, rec)
	d.NoEarlierDeploy = rec.Base == "" && rec.ActionName() == hostdeploy.ActionUp && len(rec.Restores())+len(rec.Accepts()) > 0
	if rec.GoBack != "" || rec.Base != "" {
		d.DeployTriggers = h.deployTriggers(r.Context(), stack)
	}
	d.PauseAutoDeploy = (d.GoBack != "" || d.Data.Restoring) && h.Deploys.AutoDeploys(stack)
	h.render(w, "host-review", d)
}

// offerWithoutRollback answers a refusal that rollback caused: Dill refuses some
// rollbacks. Its reason is shown, and a review without is offered, never made
// silently.
func offerWithoutRollback(n *hostNoticeData, action hostdeploy.Action, err error) {
	var refused *hostdeploy.Refused
	if !errors.As(err, &refused) || refused.Reason() != hostdeploy.ReasonUnsupported {
		return
	}
	if n.WithoutRollback = action; action == "" {
		n.WithoutRollback = hostdeploy.ActionUp
	}
	// The offer says that nothing was sent.
	n.Text = strings.TrimSuffix(n.Text, " Nothing was sent.")
	if refused.Refusal.GetDetail() != "" {
		n.Text += ". " + sentence(refused.Refusal.GetDetail())
		n.Detail = ""
	}
}

func (h *deployPages) hostNotice(w http.ResponseWriter, r *http.Request, n hostNoticeData) {
	if n.Tone == "err" || n.Tone == "warn" {
		audit.Failed(w)
	}
	// The panel is on the Variables tab, which only an owner has.
	if !mayOf(r).CanOwn() {
		n.SecretsOf = ""
	}
	h.render(w, "host-notice", n)
}

// ---------------------------------------------------------------- apply

func (h *deployPages) hostApply(w http.ResponseWriter, r *http.Request) {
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
	if _, deployable := h.Deploys.Host(stack); !deployable {
		http.Error(w, "This stack deploys locally. Nothing was sent.", http.StatusConflict)
		return
	}
	h.noteApplied(r.Context(), stack.ID, r.PostFormValue("request"))
	in := hostdeploy.ApplyInput{
		RequestID: r.PostFormValue("request"), Actor: auth.Identity(r), TakeOver: r.PostFormValue("take_over") == "on",
		SendOptions: hostdeploy.SendOptions{Confirm: r.PostFormValue("confirm"), RestoreUnrecorded: r.PostForm["unrecorded"], StopRuns: r.PostForm["stop_runs"],
			StopAnyway: strings.Fields(strings.Join(r.PostForm["stop_anyway"], " "))},
	}
	pause := r.PostFormValue("pause_auto_deploy") == "on"
	if len(in.StopRuns) > 0 {
		audit.NoteOption(r.Context(), "stop job runs")
	}
	var run *hostdeploy.Run
	var paused bool
	var err error
	// The person may have chosen to have the plan applied once the runs that
	// hold it up have ended.
	wait := r.PostFormValue("wait") == "on"
	// Going ahead after a "not now" or a failed beforeStop names the request
	// that ended so. Its ID is spent, so another review like it is sent.
	var again *hostdeploy.Record
	if len(in.StopAnyway) > 0 {
		if rec, loadErr := h.Deploys.SeenRecord(r.Context(), stack.ID, in.RequestID); loadErr == nil && rec.MayGoAnyway() {
			if again, err = h.Deploys.Again(r.Context(), stack, in.RequestID); err == nil {
				in.RequestID = again.RequestID
				w.Header().Set("X-Brine-Request", again.RequestID)
			}
		}
	}
	switch {
	case err != nil:
	case wait:
		audit.NoteOption(r.Context(), "wait for jobs")
		_, err = h.Deploys.WaitForJobs(r.Context(), stack, in, pause)
	default:
		run, paused, err = h.Deploys.Apply(r.Context(), stack, in, pause)
	}
	// One that was not sent is not left as a review.
	if err != nil && again != nil {
		_ = h.Deploys.Requests.Discard(stack.ID, again.RequestID)
	}
	err = hostdeploy.ShownError(r.Context(), err)
	if errors.Is(err, deploys.ErrVariables) {
		http.Error(w, "Variables unavailable. Nothing was sent.", http.StatusServiceUnavailable)
		return
	}
	// A run holds it up: the page asks what to do, and keeps its review.
	var jobs *hostdeploy.HeldError
	if errors.As(err, &jobs) && !jobs.Gone && len(jobs.Runs) > 0 {
		var action hostdeploy.Action
		if again != nil {
			action = again.ActionName()
		} else if rec, loadErr := h.Deploys.SeenRecord(r.Context(), stack.ID, in.RequestID); loadErr == nil {
			action = rec.ActionName()
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Brine-Host-Apply", "jobs")
		w.WriteHeader(http.StatusConflict)
		h.render(w, "job-dialog", newJobDialog(jobs.Runs, action))
		return
	}
	if err != nil {
		n := h.stackMessage(r.Context(), stack, err)
		if planOutOfDate(err) {
			w.Header().Set("X-Brine-Plan", "out-of-date")
		}
		w.Header().Set("X-Brine-Host-Apply", "not-sent")
		w.WriteHeader(http.StatusConflict)
		fmt.Fprintf(w, "%s. %s\n", n.Title, n.Text)
		for _, d := range n.Diagnostics {
			fmt.Fprintln(w, d)
		}
		return
	}
	if wait {
		w.Header().Set("X-Brine-Host-Apply", "waiting")
		return
	}
	w.Header().Set("X-Brine-Host-Apply", "sent")
	if paused {
		fmt.Fprintln(w, autoDeployPaused)
	}
	streamRun(w, r, run, 0)
}

// noteApplied tells the audit log which request an apply sends, when it is not a
// deploy: the address says only that one was applied.
func (h *deployPages) noteApplied(ctx context.Context, stack store.StackID, request string) {
	if rec, err := h.Deploys.SeenRecord(ctx, stack, request); err == nil && rec.ActionName() != hostdeploy.ActionUp {
		audit.NoteOption(ctx, string(rec.ActionName()))
	}
}

// planOutOfDate is whether err says that a plan is no longer of what would be
// deployed, so that only another plan helps.
func planOutOfDate(err error) bool {
	for _, stale := range []error{hostdeploy.ErrNotFound, hostdeploy.ErrPlanChanged, hostdeploy.ErrEngineChanged, hostdeploy.ErrVariables, hostdeploy.ErrFilesChanged, hostdeploy.ErrBindingsChanged, hostdeploy.ErrNotReviewed} {
		if errors.Is(err, stale) {
			return true
		}
	}
	return hostdeploy.ReasonOf(err) == "review_changed"
}

func (h *deployPages) hostOutput(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.hostAccess(w, r, false)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	run := h.Deploys.Requests.Follow(stack.ID, r.URL.Query().Get("request"))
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
	shown := progress{starts: run.Action == hostdeploy.ActionJobStart}
	// A reader that joins late is not shown what it has seen, but the errors
	// among it are still held.
	skip := from
	for from = 0; ; {
		p := run.Wait(r.Context(), from)
		for i, e := range p.Events {
			e = hostdeploy.Shown(r.Context(), e)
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
		for _, line := range shown.unsaid(hostdeploy.Shown(r.Context(), p.Result)) {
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

// ---------------------------------------------------------------- target

// EngineKind is "docker" of the engine ID "docker:…".
func (d *hostReviewData) EngineKind() string {
	kind, _, _ := strings.Cut(d.Engine, ":")
	return kind
}
