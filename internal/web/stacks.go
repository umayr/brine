package web

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/drafts"
	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/pkl"
	"github.com/umayr/brine/internal/recipes"
	"github.com/umayr/brine/internal/store"
)

// stackPages are the list of stacks, a new stack, and the page of one.
type stackPages struct {
	*Handler
	// usage shares one read of a stack's CPU and memory between pages.
	usage usageCache
}

func (h *stackPages) routes(r router) {
	r.short.Get("/stacks", h.stackList)
	r.short.Get("/web/stacks", h.stackInventory)
	r.short.Get("/stacks/new", h.stackNew)
	r.short.Post("/web/stacks", h.stackCreate)
	// Creating from Git has its own deadline.
	r.Post("/web/stacks/git", h.stackGitCreate)
	r.short.Get("/stacks/{name}", h.stackDetail)
	r.short.Get("/web/stacks/{name}/containers", h.stackContainers)
	r.short.Get("/web/stacks/{name}/usage", h.stackUsage)
	r.short.Post("/web/stacks/{name}/auto-rollback", h.stackAutoRollback)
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
	stacks, err := h.Stacks.List()
	if err != nil {
		h.render(w, "stack-inventory-error", err.Error())
		return
	}
	unreadable, err := h.Stacks.Unreadable()
	if err != nil {
		h.render(w, "stack-inventory-error", err.Error())
		return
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
	rows, _ := h.stackRows(r, stacks, live.hosts)
	view := buildStacks(rows, unreadable, h.groups.groupsInView(r, scope), viewOf(r, "stacks"), mayOf(r))
	chosen := h.groups.listGroupsOf(r)
	chosen.apply(&view)
	groupName := ""
	if g := chosen.Group(); g != nil {
		groupName = g.Name
	}
	h.render(w, "stack-inventory", struct {
		Stacks stacksView
		// HostName and GroupName name what the list is filtered to.
		HostName, GroupName string
	}{view, scope.Name, groupName})
}

// unreadableStackPage is the page of a stack whose data cannot be read: what is
// wrong, and Delete where the store can remove its folder.
func (h *stackPages) unreadableStackPage(w http.ResponseWriter, r *http.Request, name string) {
	broken, err := h.Stacks.Unreadable()
	removable := err == nil && slices.ContainsFunc(broken, func(s store.UnreadableStack) bool {
		return s.Name == name && s.Removable
	})
	h.render(w, "stacks/unreadable.html", &unreadableStackData{
		pageData: h.head(r, "stacks").under("/stacks"), Name: name, Removable: removable,
	})
}

func (h *stackPages) stackNew(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Has("project") {
		h.bring.bringPage(w, r)
		return
	}
	byCategory, _ := h.Recipes.ListByCategory()
	h.render(w, "stacks/new.html", &stackNewData{
		pageData:           h.head(r, "stacks").under("/stacks"),
		DefaultPkl:         defaultStackPkl(h.Engine),
		Source:             r.URL.Query().Get("source"), // "local" | "git" | "gitops"
		Snippets:           byCategory,
		SnippetCompletions: h.editor.snippetCompletions(),
		Recipes:            recipes.All(),
		LocalDeploys:       h.Deploys.LocalOn(),
		Defaults:           h.gitDefaults(),
	})
}

func defaultStackPkl(engine string) string {
	if engine == "" {
		engine = "docker"
	}
	return fmt.Sprintf(`amends "%s"

config {
  name = "my-app"
  engine = "%s"
  services {
    ["web"] {
      image = "docker.io/library/nginx:alpine"
      ports {
        new Port { target = 80; published = 8081 }
      }
    }
  }
}`, pkl.SchemaURI, engine)
}

func (h *stackPages) stackDetail(w http.ResponseWriter, r *http.Request) {
	h.stackDetailWithVariableError(w, r, "")
}

func (h *stackPages) stackDetailWithVariableError(w http.ResponseWriter, r *http.Request, variableError string) {
	name := chi.URLParam(r, "name")
	unlock, admitted := h.readStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.Stacks.Get(name)
	if err != nil {
		if errors.Is(err, store.ErrStackNotFound) {
			http.Error(w, "Stack not found", http.StatusNotFound)
		} else if errors.Is(err, store.ErrStackUnreadable) {
			h.unreadableStackPage(w, r, name)
		} else {
			http.Error(w, "Stack metadata unavailable", http.StatusInternalServerError)
		}
		return
	}

	files, err := h.Stacks.Files(name)
	if err != nil {
		http.Error(w, "Unable to list stack files", http.StatusInternalServerError)
		return
	}
	activeFile := stack.Entrypoint
	if activeFile == "" {
		activeFile = "compose.pkl"
	}

	// A viewer is given no source, and only an owner variables or Git changes.
	role := mayOf(r)
	if !role.CanRun() {
		files, activeFile = nil, ""
	}
	fileContents := make(map[string]string, len(files))
	for _, f := range files {
		content, err := h.Stacks.ReadFile(name, f)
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
		repoDir, err := h.Stacks.RepoDir(name)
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
		ActiveFile:      activeFile,
		FileContents:    fileContents,
		EngineAlignment: h.engineAlignmentFor(stack, fileContents),
	}
	if role.CanOwn() {
		detail.Variables = h.secrets.stackVariables(name, variableError)
		detail.ManagedSecrets = true
		// A stack from Git can only be refused it, so it is not told.
		detail.NewerRecipe = stack.Git == nil && h.catalog.recipeOf(stack).State == recipeNewer
	}
	detail.NeededSecrets = neededSecrets(r)
	detail.ComposeProject, detail.ComposeVariables = composeProject(r), composeVariables(r)
	detail.BroughtProject, detail.BroughtServices = broughtFrom(r)
	h.deploys.addHostTarget(r.Context(), detail, stack)
	detail.LocalName = h.machineName(r.Context())
	if auth.IsOwner(r) && auth.CookieAuthenticated(r) {
		detail.Updates = h.updates.shownUpdates(stack)
		if detail.Updates != nil {
			detail.Updates.MayCheck, detail.Updates.MayChange = mayOf(r).CanRun(), mayOf(r).CanOwn()
		}
	}
	if auth.IsAccount(r) {
		detail.UpdateRule = h.updates.updateRuleView(r.Context(), stack)
		reliability := h.updates.stackReliabilityOf(r.Context(), stack)
		detail.Reliability = &reliability
	}
	detail.AutoRollbackSetting = auth.IsOwner(r) && auth.CookieAuthenticated(r)
	detail.DataFiles = h.files.dataFilesOpen(r, stack)
	detail.Waiting = h.deploys.waitingOf(name)
	detail.Drafts = h.accounts.waitingDrafts(r, name)
	detail.ApprovalPassword = detail.AutoRollbackSetting && (h.Auth.Person(r) == "" || !h.Auth.FreshSignIn(r))
	detail.OnePerson = !h.Auth.OIDCEnabled()
	// Drift is a plan on the stack's host, which needs a signed-in account.
	detail.Drift = detail.HostDeploy && auth.IsAccount(r) && auth.CookieAuthenticated(r)
	if !role.CanRun() {
		detail.HostCanUpdate, detail.HostCanStart, detail.HostCanStop, detail.HostCanRestart, detail.HostCanDown = false, false, false, false, false
		detail.HostCanRunJob, detail.HostCanRecover, detail.HostNoUpdate = false, false, ""
	}
	if !role.CanOwn() {
		detail.HostCanTeardown, detail.HostChoices, detail.LocalDataPath, detail.ForgetOffered = false, nil, "", false
	}
	h.fillStackPage(r, detail)
	h.render(w, "stacks/detail.html", detail)
}

// unpushed says what a Git stack's checkout holds that its remote does not.
func unpushed(files, commits int, err error) string {
	if err != nil {
		return "Whether there are changes that are not pushed is unknown."
	}
	count := func(n int, what string) string {
		if n == 1 {
			return "1 " + what
		}
		return fmt.Sprintf("%d %ss", n, what)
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

	// Multi-file form sends filename[] + filecontent[]; fall back to legacy pkl_content.
	filenames := r.Form["filename"]
	filecontents := r.Form["filecontent"]

	var entrypointContent string
	if len(filenames) > 0 && len(filecontents) > 0 {
		entrypointContent = filecontents[0]
	} else {
		entrypointContent = r.FormValue("pkl_content")
	}

	if name == "" || entrypointContent == "" {
		h.renderAlert(w, "error", "Name and config are required")
		return
	}

	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	entrypointContent = pkl.WithStackName(entrypointContent, name)

	if _, err := h.Stacks.Create(name, entrypointContent); err != nil {
		h.renderAlert(w, "error", err.Error())
		return
	}

	if err := h.Stacks.RecordMaker(name, auth.By(r.Context())); err != nil {
		h.renderAlert(w, "error", sentence(err.Error()))
		return
	}

	// Write any additional files (index 0 is compose.pkl, already written by Create).
	for i := 1; i < len(filenames) && i < len(filecontents); i++ {
		if filenames[i] == "" {
			continue
		}
		if err := h.Stacks.WriteFile(name, filenames[i], filecontents[i]); err != nil {
			// The stack was made just now, under the lock: take all of it back.
			state := "Stack not created"
			if h.Stacks.Delete(name) != nil {
				state = "Stack created"
			}
			h.renderAlert(w, "error", fmt.Sprintf("%s: failed to write %s: %s", state, filenames[i], err.Error()))
			return
		}
	}

	location := "/stacks/" + name
	query := composeNotice(r.PostForm)
	if lacked := h.catalog.lackedSecrets(r.Context(), name).Encode(); lacked != "" {
		query = strings.TrimPrefix(query+"&"+lacked, "&")
	}
	if query != "" {
		location += "?" + query
	}
	w.Header().Set("HX-Redirect", location)
	w.WriteHeader(http.StatusOK)
}

// stackContainers is the Overview's read of a stack's containers.
func (h *stackPages) stackContainers(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	unlock, admitted := h.readStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	// Return a swappable partial even on failure so polling and manual refresh
	// remain recoverable. Never expose subprocess output or workspace paths.
	unavailable := func(message string) {
		h.render(w, "stack-containers-error", struct {
			Name    string
			Message string
		}{name, message})
	}
	stack, err := h.Stacks.Get(name)
	if err != nil || stack == nil {
		unavailable("Stack metadata could not be loaded. The stack may have been removed or its workspace may be unavailable.")
		return
	}
	unlock()
	on, failure := h.stackReading(r.Context(), stack)
	if failure != "" {
		unavailable(failure)
		return
	}
	view := h.stackOverviewOf(r, stack, on, h.pageRow(r, stack, on))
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

	if name == "" || gitURL == "" {
		h.renderAlert(w, "error", "Name and Git URL are required")
		return
	}
	if err := store.ValidateNewStackName(name); err != nil {
		h.renderAlert(w, "error", err.Error())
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

	ctx, cancel := gitpkg.CreateContext(r.Context(), h.DeployTimeout)
	defer cancel()
	unlock, err := h.Agent.Dill().LockStackContext(ctx, name)
	if err != nil {
		h.renderAlert(w, "error", "Git stack creation failed; check the stack name before retrying")
		return
	}
	defer unlock()
	if _, err := gitpkg.CreateStack(ctx, h.Stacks, h.Git, name, src, entrypoint); err != nil {
		h.renderAlert(w, "error", gitpkg.CreateFailure(err))
		return
	}
	if err := h.Stacks.RecordMaker(name, auth.By(r.Context())); err != nil {
		h.renderAlert(w, "error", sentence(err.Error()))
		return
	}
	location := "/stacks/" + name
	if lacked := h.catalog.lackedSecrets(r.Context(), name).Encode(); lacked != "" {
		location += "?" + lacked
	}
	w.Header().Set("HX-Redirect", location)
	w.WriteHeader(http.StatusOK)
}

// stackAutoRollback saves whether the stack's automatic deploys roll back. Only
// the owner, signed in with a browser session, may.
func (h *stackPages) stackAutoRollback(w http.ResponseWriter, r *http.Request) {
	if !auth.IsOwner(r) || !auth.CookieAuthenticated(r) {
		http.Error(w, "Only the owner, signed in with a browser session, can change this", http.StatusForbidden)
		return
	}
	name := chi.URLParam(r, "name")
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	r.Body = http.MaxBytesReader(w, r.Body, maxHostForm)
	if r.ParseForm() != nil {
		h.renderAlert(w, "error", "Invalid form data. Nothing was saved.")
		return
	}
	if err := h.Stacks.SetAutoRollback(name, r.PostFormValue("auto_rollback") == "on"); err != nil {
		h.renderAlert(w, "error", "The setting could not be saved")
		return
	}
	h.renderAlert(w, "success", "Automatic deploy setting saved")
}

type unreadableStackData struct {
	pageData
	Name      string
	Removable bool
}

type stackListData struct {
	pageData
	// View is "list" or "table", as the browser chose.
	View   string
	Groups listGroups
}

type stackNewData struct {
	pageData
	DefaultPkl         string
	Source             string
	Snippets           map[string][]*store.Recipe
	SnippetCompletions []map[string]string
	Recipes            []recipes.Recipe
	// LocalDeploys is set when local stacks deploy through Brine's own agent, so
	// Git auto-deploy runs for them.
	LocalDeploys bool
	Defaults     gitDefaults
}

// submodulesView is the submodules at a checkout's commit. With Err they are not
// known.
type submodulesView struct {
	List []gitpkg.Submodule
	Err  error
}

type stackDetailData struct {
	// Owner is set for the signed-in owner, who alone is given deploy history.
	Owner bool
	// NewerRecipe is set for an owner when the catalog's app has a newer recipe
	// than the stack took.
	NewerRecipe bool
	// DataFiles is whether the stack has a Files tab, for its containers' data.
	DataFiles bool
	pageData
	Variables      stackVariablesData
	ManagedSecrets bool
	// NeededSecrets names the secrets a stack just made still lacks.
	NeededSecrets []string
	// ComposeProject and ComposeVariables are set for a stack just made from
	// a Compose file: the project it still runs under, and what it reads.
	ComposeProject   string
	ComposeVariables []string
	// BroughtProject is set for a stack just made from a running project, and
	// BroughtServices names the services when it was a part of it.
	BroughtProject, BroughtServices string
	// Updates is nil for a stack never deployed.
	Updates         *updateView
	UpdateRule      updateRuleView
	Reliability     *stackReliability
	GitRevision     string
	GitModules      submodulesView
	GitState        string
	GitStateDetail  string
	GitUnpushed     string
	GitCanCommit    bool
	ReadOnly        bool // nothing of the stack's files is edited here
	Stack           *store.Stack
	Files           []string
	ActiveFile      string
	FileContents    map[string]string
	EngineAlignment engineAlignment
	// Overview is the head and the services as read when the page was built;
	// the Overview tab reads them again.
	Overview stackOverview
	// News is what the stack's records and host have to say.
	News []stackAlert
	// Undeployed and NotDeployed are those of stackFacts.
	Undeployed, NotDeployed bool
	// LastAttempt is the newest request that did not end cleanly, or nil.
	LastAttempt *lastAttempt
	// LastDeploy is who deployed last, and Sent is set once any request has
	// been sent.
	Sent       bool
	LastDeploy *lastDeploy
	Address    stackAddress
	Version    string
	// Silent says why the stack's host cannot be asked to do anything now.
	Silent string
	// ShowTarget is set when there are several hosts, and the head names which.
	ShowTarget bool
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
	// HostActions are the actions the host offers beyond deploying, in the words
	// it uses. HostActionsUnknown is set when the host could not be asked.
	HostCanUpdate, HostCanStart, HostCanStop, HostCanRestart, HostCanDown, HostCanTeardown bool
	// HostCanRunJob is set when the host runs jobs.
	HostCanRunJob      bool
	HostActionsUnknown bool
	// HostNoUpdate says why Update is not offered by a host that lists it.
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
	// AutoRollbackSetting offers the owner the stack's rollback setting for
	// automatic deploys.
	AutoRollbackSetting bool
	// Waiting is set while a plan waits for a second person. ApprovalPassword
	// asks for one before that setting is turned off, and OnePerson says that
	// only the local owner can sign in.
	Waiting          *waitingView
	Drafts           []drafts.Ref // what agents proposed for it, for the owner
	ApprovalPassword bool
	OnePerson        bool
}

type targetChoice struct {
	ID, Name string
	Selected bool
}
