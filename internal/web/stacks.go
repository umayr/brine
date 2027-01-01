package web

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/drafts"
	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/pkl"
	"github.com/umayr/brine/internal/store"
)

// stackPages are the list of stacks, a new stack, and the page of one.
type stackPages struct {
	*Handler
	// usage shares one read of a stack's CPU and memory between pages, and
	// hostUsage one read of many containers on a host.
	usage     usageCache[stackUsageView]
	hostUsage usageCache[hostSamples]
}

func (h *stackPages) routes(r router) {
	r.short.Get("/stacks", h.stackList)
	r.short.Get("/web/stacks", h.stackInventory)
	r.short.Get("/stacks/new", h.stackNew)
	r.short.Post("/web/stacks", h.stackCreate)
	// Creating from Git has its own deadline.
	r.Post("/web/stacks/git", h.stackGitCreate)
	r.short.Get("/stacks/{host}/{name}", h.stackDetail)
	r.short.Get("/web/stacks/{host}/{name}/containers", h.stackContainers)
	r.short.Get("/web/stacks/{host}/{name}/line-counts", h.stackLineCounts)
	r.short.Get("/web/stacks/{host}/{name}/usage", h.stackUsage)
	r.short.Get("/web/stacks/{host}/{name}/used-by", h.stackUsedBy)
	r.short.Post("/web/stacks/{host}/{name}/auto-rollback", h.stackAutoRollback)
}

func (h *stackPages) stackList(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.scoped(w, r); !ok {
		return
	}
	h.render(w, "stacks/index.html", &stackListData{pageData: h.head(r, "stacks"), View: viewOf(r, "stacks"), Groups: h.groups.listGroupsOf(r)})
}

func (h *stackPages) stackInventory(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	scope, ok := h.scoped(w, r)
	if !ok {
		return
	}
	stacks, unreadable, err := h.Stacks.ListAll()
	held := auth.Held(r.Context())
	if err != nil {
		words := err.Error()
		if held {
			words = heldWords
		}
		h.render(w, "stack-inventory-error", words)
		return
	}
	if held {
		stacks, unreadable = theirStacks(r.Context(), stacks), nil
	}
	stacks = slices.DeleteFunc(stacks, func(s *store.Stack) bool { return !scope.Covers(cmp.Or(s.Host, hostdeploy.LocalHost)) })
	ages := map[string]time.Duration{}
	for _, s := range stacks {
		if s.Host != "" && h.fleet != nil {
			ages[s.Host] = 0
		}
	}
	wait, stop := liveContext(r)
	defer stop()
	live := h.readLive(wait, ages)
	r = withLive(r, live)
	rows := h.stackRows(r, stacks, live.hosts)
	view := buildStacks(rows, unreadable, h.atOf, h.groups.groupsInView(r, scope), viewOf(r, "stacks"), mayOf(r))
	chosen := h.groups.listGroupsOf(r)
	chosen.apply(&view)
	groupName := ""
	if g := chosen.Group(); g != nil {
		groupName = g.Name
	}
	h.renderPacked(w, r, "stack-inventory", struct {
		Stacks stacksView
		// HostName and GroupName name what the list is filtered to.
		HostName, GroupName string
	}{view, scope.Name, groupName})
}

// unreadableStackPage is the page of a stack whose data cannot be read: what is
// wrong, and Delete where the store can remove its folder.
func (h *stackPages) unreadableStackPage(w http.ResponseWriter, r *http.Request, name string) {
	// By host and name: another host may have a damaged stack of this name too.
	var id store.StackID
	if host, ok := hosts.ByAddressName(h, chi.URLParam(r, "host")); ok {
		id = h.Stacks.FolderOf(host, name)
	}
	broken, err := h.Stacks.Unreadable()
	removable := err == nil && slices.ContainsFunc(broken, func(s store.UnreadableStack) bool {
		return s.ID == id && s.Removable
	})
	h.render(w, "stacks/unreadable.html", &unreadableStackData{
		pageData: h.head(r, "stacks").under("/stacks"), Name: name, Ref: addressed(r), Removable: removable,
	})
}

// noStackPage answers for a stack that could not be looked up.
func (h *stackPages) noStackPage(w http.ResponseWriter, r *http.Request, name string, err error) {
	switch {
	case errors.Is(err, store.ErrStackNotFound) || store.ValidateStackName(name) != nil:
		http.Error(w, "Stack not found", http.StatusNotFound)
	case errors.Is(err, store.ErrStackUnreadable):
		h.unreadableStackPage(w, r, name)
	default:
		http.Error(w, "Stack metadata unavailable", http.StatusInternalServerError)
	}
}

func (h *stackPages) stackDetail(w http.ResponseWriter, r *http.Request) {
	h.stackDetailWithVariableError(w, r, "")
}

func (h *stackPages) stackDetailWithVariableError(w http.ResponseWriter, r *http.Request, variableError string) {
	name := chi.URLParam(r, "name")
	found, err := h.stackNamed(r)
	if err != nil {
		h.noStackPage(w, r, name, err)
		return
	}
	id := found.ID
	unlock, admitted := h.readStack(w, r, id)
	if !admitted {
		return
	}
	defer unlock()
	// Read again now that it is held.
	stack, err := h.Stacks.Get(id)
	if err != nil {
		h.noStackPage(w, r, name, err)
		return
	}

	listed, added, err := h.pageFiles(r, stack)
	if err != nil {
		http.Error(w, "Unable to list stack files", http.StatusInternalServerError)
		return
	}
	activeFile := stack.EffectiveEntrypoint()
	// A viewer is given no source, and only an owner variables or Git changes.
	role := mayOf(r)
	files := listed.Names
	if !role.CanRun() {
		files, activeFile = nil, ""
	}
	fileContents := make(map[string]string, len(files))
	for _, f := range files {
		content, typed := added[f]
		if !typed {
			content, err = h.Stacks.ReadFile(id, f)
		}
		if stack.Git != nil && !store.IsPklFile(path.Base(f)) && store.IsBinary([]byte(content)) {
			content = fmt.Sprintf("%d bytes, not text", len(content))
		}
		if err != nil {
			http.Error(w, "Unable to read stack file", http.StatusInternalServerError)
			return
		}
		fileContents[f] = content
	}

	var revision, gitState, gitStateDetail, gitUnpushed string
	var gitCanCommit bool
	var gitModules submodulesView
	if stack.Git != nil {
		repoDir, err := h.Stacks.RepoDir(id)
		if err == nil {
			revision, err = h.Git.ShortRef(r.Context(), repoDir)
			gitModules.List, gitModules.Err = h.Git.Submodules(repoDir, stack.Git.Folder)
		}
		if err == nil {
			var dirty bool
			dirty, err = h.Git.HasChanges(r.Context(), repoDir)
			if dirty {
				gitState = "Uncommitted changes"
			} else {
				gitState = "Clean"
			}
		}
		if err != nil {
			gitState = "Unavailable"
			if role.CanOwn() {
				gitStateDetail = err.Error()
			}
		} else if role.CanOwn() && stack.Git.Repository == "" {
			files, commits, err := h.Git.Outgoing(r.Context(), repoDir, stack.Git.Branch, stack.EditorFiles())
			gitCanCommit = err == nil && len(files)+commits > 0 && !stack.Git.ReadOnly
			gitUnpushed = unpushed(len(files), commits, err)
		}
	}
	// The source is read. The rest waits for hosts.
	unlock()
	detail := &stackDetailData{
		Ref:             h.at(stack),
		Owner:           auth.IsAccount(r),
		GitRevision:     revision,
		GitModules:      gitModules,
		GitState:        gitState,
		GitStateDetail:  gitStateDetail,
		GitUnpushed:     gitUnpushed,
		GitCanCommit:    gitCanCommit,
		ReadOnly:        h.readOnly(stack),
		pageData:        h.head(r, "stacks").under("/stacks"),
		Stack:           stack,
		Files:           files,
		MoreFiles:       role.CanRun() && listed.More,
		FilesUnlisted:   role.CanRun() && listed.Unlisted,
		ActiveFile:      activeFile,
		FileContents:    fileContents,
		EngineAlignment: h.engineAlignmentFor(stack, fileContents),
	}
	if role.CanEdit() {
		if variableError != "" {
			detail.Variables = h.secrets.stackVariables(r.Context(), id, variableError)
		}
		detail.ManagedSecrets = true
	}
	if role.CanOwn() {
		detail.NewerRecipe = h.newerRecipe(r, stack)
	}
	detail.ComposeProject, detail.ComposeVariables = composeProject(r), composeVariables(r)
	detail.QuadletStop = quadletStop(r)
	detail.BroughtProject, detail.BroughtServices = broughtFrom(r)
	// One read of the containers answers the whole page.
	on, failure := h.stackReading(r.Context(), stack)
	h.deploys.addHostTarget(r.Context(), detail, stack, on)
	detail.LocalName = h.machineName(r.Context())
	detail.Updates = h.updates.updatesFor(r, stack)
	if auth.IsAccount(r) {
		// A rule may be a group's, which names stacks that need not be theirs.
		if !auth.Held(r.Context()) {
			detail.UpdateRule = h.updates.updateRuleView(r.Context(), stack)
		}
		reliability := h.updates.stackReliabilityOf(r.Context(), stack)
		detail.Reliability = &reliability
		detail.Backup = h.backups.recipeRuns(r.Context(), stack).Success
	}
	detail.AutoRollbackSetting = auth.IsOwner(r) && auth.CookieAuthenticated(r)
	detail.DataFiles = h.files.dataFilesOpen(r, stack)
	detail.JobTab = auth.IsAccount(r) && h.jobs.hasTab(stack)
	detail.Waiting = h.deploys.waitingOf(id)
	detail.Drafts = h.accounts.waitingDrafts(r, id)
	detail.Propose = h.accounts.proposeView(r, stack)
	detail.ApprovalPassword = detail.AutoRollbackSetting && (h.Auth.Person(r) == "" || !h.Auth.FreshSignIn(r))
	detail.OnePerson = !h.Auth.OIDCEnabled()
	detail.Reach = h.reachOf(r, stack)
	// Drift is a plan on the stack's host, which needs a signed-in account.
	detail.Drift = detail.HostDeploy && auth.IsAccount(r) && auth.CookieAuthenticated(r)
	if !role.CanRun() {
		detail.HostCanUpdate, detail.HostCanStart, detail.HostCanStop, detail.HostCanRestart, detail.HostCanDown = false, false, false, false, false
		detail.HostCanRunJob, detail.HostCanRecover, detail.HostNoUpdate = false, false, ""
	}
	if !role.CanOwn() {
		detail.HostCanTeardown, detail.HostChoices, detail.LocalDataPath, detail.ForgetOffered = false, nil, "", false
	}
	h.fillStackPage(r, detail, on, failure)
	detail.pageData = detail.pageData.showing(detail.Ref, id)
	h.render(w, "stacks/detail.html", detail)
}

// pageFiles are the files of the stack's Compose tab: those of the stack, and
// for an owner the new ones of its pending change, with what was typed of them
// in added. Of the others the repository's text is shown, which is what deploys
// use. Unlisted is also set when the change cannot be read.
func (h *stackPages) pageFiles(r *http.Request, stack *store.Stack) (listed gitpkg.Files, added map[string]string, err error) {
	if listed, err = h.Git.StackFiles(r.Context(), h.Stacks, stack); err != nil {
		return listed, nil, err
	}
	change, _, changeErr := h.repositories.pending(stack)
	listed.Unlisted = listed.Unlisted || changeErr != nil
	if !mayOf(r).CanOwn() {
		return listed, nil, nil
	}
	added = map[string]string{}
	for name, f := range change.Files {
		if !f.Deleted && !slices.Contains(listed.Names, name) {
			added[name], listed.Names = f.Text, append(listed.Names, name)
		}
	}
	return listed, added, nil
}

// unpushed says what a Git stack's checkout holds that its remote does not.
func unpushed(files, commits int, err error) string {
	if err != nil {
		return "Whether there are changes that are not pushed is unknown."
	}
	var parts []string
	if files > 0 {
		parts = append(parts, count(files, "file"))
	}
	if commits > 0 {
		parts = append(parts, count(commits, "commit"))
	}
	if len(parts) == 0 {
		return ""
	}
	return "Not pushed: " + strings.Join(parts, " and ") + ". Changes that are not pushed can block pulls."
}

// --- HTMX partials ---

func (h *stackPages) stackCreate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.renderAlert(w, "error", "Invalid form data")
		return
	}
	name := r.FormValue("name")
	if err := store.ValidateNewStackName(name); err != nil {
		h.refuseEntries(w, "Stack not created", nameProblem("name", name, err))
		return
	}

	// The form sends a filename and a filecontent per file, compose.pkl first.
	filenames := r.Form["filename"]
	filecontents := r.Form["filecontent"]
	if len(filenames) == 0 || len(filecontents) == 0 || filecontents[0] == "" {
		h.renderAlert(w, "error", "The stack file is empty")
		return
	}
	entrypointContent := pkl.WithStackName(filecontents[0], name)

	host, err := h.formHost(r.FormValue("host"))
	if err != nil {
		h.refuseEntries(w, "Stack not created", entryProblem{Entry: "host", Why: err.Error()})
		return
	}
	made, err := h.Stacks.CreateFiles(host, name, "compose.pkl", map[string]string{"compose.pkl": entrypointContent})
	if err != nil {
		h.refuseEntries(w, "Stack not created", nameProblem("name", name, err))
		return
	}
	audit.NoteMade(r.Context(), made.Host, name, made.ID)
	// Held until it has all its files.
	defer h.Agent.Dill().LockStack(made.ID)()

	if err := h.Stacks.RecordMaker(made.ID, auth.By(r.Context())); err != nil {
		h.renderAlert(w, "error", sentence(err.Error()))
		return
	}

	// Write any additional files (index 0 is compose.pkl, already written by Create).
	for i := 1; i < len(filenames) && i < len(filecontents); i++ {
		if filenames[i] == "" {
			continue
		}
		if err := h.Stacks.WriteFile(made.ID, filenames[i], filecontents[i]); err != nil {
			// The stack was made just now, under the lock: take all of it back.
			state := "Stack not created"
			if h.Stacks.Delete(made.ID) != nil {
				state = "Stack created"
			}
			h.renderAlert(w, "error", fmt.Sprintf("%s: failed to write %s: %s", state, filenames[i], err.Error()))
			return
		}
	}

	h.created(r, made.ID)
	left := composeNotice(r.PostForm)
	maps.Copy(left, h.catalog.lackedSecrets(r.Context(), made.ID))
	w.Header().Set("HX-Redirect", madeLocation(r, h.at(made), left))
	w.WriteHeader(http.StatusOK)
}

// stackContainers is the Overview's read of a stack's containers.
func (h *stackPages) stackContainers(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	// Answer a part even on failure, so that a later read can recover. Never
	// expose subprocess output or workspace paths.
	unreadable := func() {
		h.render(w, "stack-containers", stackOverview{Name: name, Ref: addressed(r), Failure: &stackAlert{Level: levelUnknown, Text: "Containers not readable",
			Why: "Stack metadata could not be loaded. The stack may have been removed or its workspace may be unavailable."}})
	}
	found, err := h.stackNamed(r)
	if err != nil {
		unreadable()
		return
	}
	unlock, admitted := h.readStack(w, r, found.ID)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.Stacks.Get(found.ID)
	if err != nil {
		unreadable()
		return
	}
	unlock()
	on, failure := h.stackReading(r.Context(), stack)
	view := h.stackOverviewOf(r, stack, on, failure, h.pageRow(r, stack, on))
	view.head(h.newsOfRecords(r, stack))
	h.render(w, "stack-containers", view)
}

// --- Stack file HTMX partials ---

// --- Git HTMX partials ---

// stackGitCreate clones a remote repo and registers the stack.
// Accepts a form with: name, engine, git_url, git_branch, git_folder,
// git_auto_deploy (checkbox), git_poll_interval, git_entrypoint.
func (h *stackPages) stackGitCreate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.renderAlert(w, "error", "Invalid form data")
		return
	}
	name := r.FormValue("name")
	gitURL := r.FormValue("git_url")
	branch := r.FormValue("git_branch")
	folder := r.FormValue("git_folder")
	entrypoint := r.FormValue("git_entrypoint")
	autoDeploy := r.FormValue("git_auto_deploy") == "on"
	readOnly := r.FormValue("git_read_only") == "on"
	pollInterval := r.FormValue("git_poll_interval")

	if err := store.ValidateNewStackName(name); err != nil {
		h.refuseEntries(w, "Stack not created", nameProblem("name", name, err))
		return
	}
	if gitURL == "" {
		h.refuseEntries(w, "Stack not created", entryProblem{Entry: "git_url", Why: "is needed"})
		return
	}
	if branch == "" {
		branch = "main"
	}

	src := &store.GitSource{
		URL:          gitURL,
		Branch:       branch,
		Folder:       folder,
		ReadOnly:     readOnly,
		AutoDeploy:   autoDeploy,
		PollInterval: pollInterval,
		Submodules:   r.FormValue("git_submodules") == "on",
	}

	host, err := h.formHost(r.FormValue("host"))
	if err != nil {
		h.refuseEntries(w, "Stack not created", entryProblem{Entry: "host", Why: err.Error()})
		return
	}
	ctx, cancel := gitpkg.CreateContext(r.Context(), h.DeployTimeout)
	defer cancel()
	made, err := gitpkg.CreateStack(ctx, h.Stacks, h.Git, host, name, src, entrypoint)
	if err != nil {
		h.refuseEntries(w, "Stack not created", gitProblem(name, err))
		return
	}
	audit.NoteMade(r.Context(), made.Host, name, made.ID)
	if err := h.Stacks.RecordMaker(made.ID, auth.By(r.Context())); err != nil {
		h.renderAlert(w, "error", sentence(err.Error()))
		return
	}
	w.Header().Set("HX-Redirect", madeLocation(r, h.at(made), h.catalog.lackedSecrets(r.Context(), made.ID)))
	w.WriteHeader(http.StatusOK)
}

// stackAutoRollback saves whether the stack's automatic deploys roll back. Only
// the owner, signed in with a browser session, may.
func (h *stackPages) stackAutoRollback(w http.ResponseWriter, r *http.Request) {
	if !auth.IsOwner(r) || !auth.CookieAuthenticated(r) {
		http.Error(w, "Only the owner, signed in with a browser session, can change this", http.StatusForbidden)
		return
	}
	id, ok := h.alertStackAt(w, r)
	if !ok {
		return
	}
	unlock, admitted := h.admitStack(w, r, id)
	if !admitted {
		return
	}
	defer unlock()
	r.Body = http.MaxBytesReader(w, r.Body, maxHostForm)
	if r.ParseForm() != nil {
		h.renderAlert(w, "error", "Invalid form data. Nothing was saved.")
		return
	}
	if err := h.Stacks.SetAutoRollback(id, r.PostFormValue("auto_rollback") == "on"); err != nil {
		h.renderAlert(w, "error", "The setting could not be saved")
		return
	}
	w.Header().Set("HX-Trigger", "brine:stack-changed")
	h.renderAlert(w, "success", "Automatic deploy setting saved")
}

type unreadableStackData struct {
	pageData
	Name, Ref string
	Removable bool
}

type stackListData struct {
	pageData
	// View is "list" or "table", as the browser chose.
	View   string
	Groups listGroups
}

// submodulesView is the submodules at a checkout's commit. With Err they are not
// known.
type submodulesView struct {
	List []gitpkg.Submodule
	Err  error
}

type stackDetailData struct {
	Ref string // the stack's "host/name"
	// Owner is set for the signed-in owner, who alone is given deploy history.
	Owner bool
	// NewerRecipe is set for an owner when the catalog's app has a newer recipe
	// than the stack took.
	NewerRecipe bool
	// DataFiles is whether the stack has a Files tab, for its containers' data.
	DataFiles bool
	// JobTab is whether the stack has a Jobs tab.
	JobTab bool
	pageData
	Variables      stackVariablesData
	ManagedSecrets bool
	// ComposeProject and ComposeVariables are set for a stack just made from
	// a Compose file: the project it still runs under, and what it reads.
	ComposeProject   string
	ComposeVariables []string
	// QuadletStop is set for a stack just made from Quadlet files whose units
	// still run: the command for the host that stops them.
	QuadletStop string
	// BroughtProject is set for a stack just made from a running project, and
	// BroughtServices names the services when it was a part of it.
	BroughtProject, BroughtServices string
	// Updates is nil for a stack never deployed.
	Updates        *updateView
	UpdateRule     updateRuleView
	Reliability    *stackReliability
	GitRevision    string
	GitModules     submodulesView
	GitState       string
	GitStateDetail string
	GitUnpushed    string
	GitCanCommit   bool
	ReadOnly       bool // nothing of the stack's files is edited here
	Stack          *store.Stack
	Files          []string
	// MoreFiles says that the stack has more files than are listed, and
	// FilesUnlisted that some could not be listed.
	MoreFiles, FilesUnlisted bool
	ActiveFile               string
	FileContents             map[string]string
	EngineAlignment          engineAlignment
	// Overview is the head and the services as read when the page was built;
	// the Overview tab reads them again.
	Overview stackOverview
	// News is what the stack's records and host have to say.
	News []stackAlert
	// HasHidden is set where a message of the stack may be hidden, which the
	// page then reads.
	HasHidden bool
	// Undeployed, SourceUnknown and NotDeployed are those of stackFacts.
	Undeployed, SourceUnknown, NotDeployed bool
	// LastAttempt is the newest request that did not end cleanly, or nil, and
	// Deploy what the page says of it.
	LastAttempt *hostdeploy.Record
	Deploy      *hostRecordView
	// Waits is what waits for runs of the stack's jobs.
	Waits *waitsView
	// LastDeploy is who deployed last, and Sent is set once any request has
	// been sent.
	Sent       bool
	LastDeploy *lastDeploy
	// AsksFirst are the services of what was deployed that are asked before
	// they are stopped, separated by commas, or "unknown".
	AsksFirst string
	Address   stackAddress
	// Backup is when what the recipe schedules last backed the stack up, zero
	// without such a success.
	Backup time.Time
	// Silent says why the stack's host cannot be asked to do anything now.
	Silent string
	// DefaultTab is the tab a page opens on without one in its address.
	DefaultTab string
	// LocalName is the name of Brine's own machine.
	LocalName string
	// HostName is the target host's name for a stack that deploys to one.
	// HostChoices are the paired hosts it can be given, empty without hosts.
	HostName    string
	HostChoices []targetChoice
	// Movable says that it can move to another host with its data.
	Movable  bool
	HostNote string
	// HostPending is that HostNote speaks of a request with no final answer.
	HostPending bool
	// ForgetOffered replaces Delete when the stack's host cannot answer it:
	// HostGone means it is no longer paired, and ForgetUnresolved that a request
	// sent to it has no final answer.
	ForgetOffered, HostGone, ForgetUnresolved bool
	// HostCan are the actions the page offers beyond deploying.
	// HostActionsUnknown is set when the host could not be asked.
	HostCanUpdate, HostCanStart, HostCanStop, HostCanRestart, HostCanDown, HostCanTeardown bool
	HostCanRunJob, HostActionsUnknown                                                      bool
	// HostNoUpdate says why Update is not offered.
	HostNoUpdate string
	// Earlier is set while the host runs a version the operator went back to.
	Earlier *earlierVersion
	// SetAside names the containers an interrupted update left set aside, which
	// HostCanRecover says the host can settle. RecoverBlocked is set while an
	// unresolved request has to be acknowledged first.
	SetAside []string
	// DataUnknown are the services a restore left with unknown data.
	DataUnknown                    []unknownView
	HostCanRecover, RecoverBlocked bool
	// HostDeploy is set when the stack deploys through hostdeploy, and
	// LocalDeploy when that is Brine's own agent on this machine. A stack on
	// this machine always has LocalDeploy; LocalDeploysOff then says why it
	// cannot deploy, when it cannot.
	HostDeploy, LocalDeploy bool
	// Drift shows whether the stack still runs what Brine last deployed.
	Drift bool
	// LocalDataPath is the folder of a stack on this machine that Delete leaves in
	// place: its bind-mounted files and what its containers wrote there.
	LocalDataPath   string
	LocalDeploysOff string
	// GitAutoDeploys is set when Git auto-deploy runs for the stack: it is on and
	// the stack deploys through an agent. GitAutoStatus is its last pass, nil
	// before the first one since Brine started.
	GitAutoDeploys bool
	GitAutoStatus  *autoStatus
	// GitAutoNext is the commit that turning Git auto-deploy on would deploy, or
	// empty.
	GitAutoNext string
	// AutoRollbackSetting offers the owner the stack's rollback setting for
	// automatic deploys.
	AutoRollbackSetting bool
	// Waiting is set while a plan waits for a second person. ApprovalPassword
	// asks for one before that setting is turned off, and OnePerson says that
	// only the local owner can sign in.
	Waiting *waitingView
	Drafts  []drafts.Ref // what agents and people proposed for it, for the owner
	// Propose is the Compose tab's editor, for a person who may propose.
	Propose          *proposeView
	ApprovalPassword bool
	OnePerson        bool
	// Reach is who has access, for an owner where others can sign in.
	Reach []stackReach
}

type targetChoice struct {
	ID, Name string
	Selected bool
}
