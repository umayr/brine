package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/dill"
	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/pkl"
	"github.com/umayr/brine/internal/recipes"
	"github.com/umayr/brine/internal/store"
)

func (h *Handler) stackList(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.scoped(w, r); !ok {
		return
	}
	h.render(w, r, "stacks/index.html", &stackListData{pageData: pageData{Page: "stacks"}, View: viewOf(r, "stacks"), Groups: h.listGroupsOf(r)})
}

func (h *Handler) stackInventory(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	scope, ok := h.scoped(w, r)
	if !ok {
		return
	}
	stacks, err := h.store.List()
	if err != nil {
		h.renderPartial(w, r, "stack-inventory-error", err.Error())
		return
	}
	unreadable, err := h.unreadableStacks()
	if err != nil {
		h.renderPartial(w, r, "stack-inventory-error", err.Error())
		return
	}
	stacks = slices.DeleteFunc(stacks, func(s *store.Stack) bool { return !scope.Covers(cmp.Or(s.Host, hostdeploy.LocalHost)) })
	ages := map[string]time.Duration{}
	for _, s := range stacks {
		if s.Host != "" && h.hosts != nil {
			ages[s.Host] = 0
		}
	}
	wait, stop := liveContext(r)
	defer stop()
	live := h.readLive(wait, ages)
	r = withLive(r, live)
	rows, _ := h.stackRows(r, stacks, live.hosts)
	view := buildStacks(rows, unreadable, h.groupsInView(r, scope), viewOf(r, "stacks"), mayOf(r))
	chosen := h.listGroupsOf(r)
	chosen.apply(&view)
	groupName := ""
	if g := chosen.Group(); g != nil {
		groupName = g.Name
	}
	h.renderPartial(w, r, "stack-inventory", struct {
		Stacks stacksView
		// HostName and GroupName name what the list is filtered to.
		HostName, GroupName string
	}{view, scope.Name, groupName})
}

// unreadableStackPage is the page of a stack whose data cannot be read: what is
// wrong, and Delete where the store can remove its folder.
func (h *Handler) unreadableStackPage(w http.ResponseWriter, r *http.Request, name string) {
	broken, err := h.unreadableStacks()
	removable := err == nil && slices.ContainsFunc(broken, func(s store.UnreadableStack) bool {
		return s.Name == name && s.Removable
	})
	h.render(w, r, "stacks/unreadable.html", &unreadableStackData{
		pageData: pageData{Page: "stacks", ParentHref: "/stacks"}, Name: name, Removable: removable,
	})
}

// unreadableStacks names the stacks List leaves out.
func (h *Handler) unreadableStacks() ([]store.UnreadableStack, error) {
	if s, ok := h.store.(store.UnreadableStacks); ok {
		return s.Unreadable()
	}
	return nil, nil
}

func (h *Handler) stackNew(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Has("project") {
		h.bringPage(w, r)
		return
	}
	byCategory, _ := h.recipes.ListByCategory()
	h.render(w, r, "stacks/new.html", &stackNewData{
		pageData:           pageData{Page: "stacks", ParentHref: "/stacks"},
		DefaultPkl:         defaultStackPkl(h.engine),
		Source:             r.URL.Query().Get("source"), // "local" | "git" | "gitops"
		Snippets:           byCategory,
		SnippetCompletions: h.snippetCompletions(),
		Recipes:            recipes.All(),
		LocalDeploys:       h.localDeployOn(),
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

func (h *Handler) stackDetail(w http.ResponseWriter, r *http.Request) {
	h.stackDetailWithVariableError(w, r, "")
}

func (h *Handler) stackDetailWithVariableError(w http.ResponseWriter, r *http.Request, variableError string) {
	name := chi.URLParam(r, "name")
	unlock, admitted := h.readStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.store.Get(name)
	if err != nil {
		if errors.Is(err, store.ErrStackNotFound) {
			http.Error(w, "Stack not found", http.StatusNotFound)
		} else if errors.Is(err, store.ErrSourceInterrupted) {
			http.Error(w, store.ErrSourceInterrupted.Error(), http.StatusConflict)
		} else if errors.Is(err, store.ErrStackUnreadable) {
			h.unreadableStackPage(w, r, name)
		} else {
			http.Error(w, "Stack metadata unavailable", http.StatusInternalServerError)
		}
		return
	}

	files, err := h.store.Files(name)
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
		content, err := h.store.ReadFile(name, f)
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
		repoDir, err := h.store.RepoDir(name)
		if err == nil {
			revision, err = h.git.ShortRef(r.Context(), repoDir)
			gitModules.List, gitModules.Err = h.git.Submodules(repoDir, stack.Git.Folder)
		}
		if err == nil {
			var dirty bool
			dirty, err = h.git.HasChanges(r.Context(), repoDir)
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
			files, commits, err := h.git.Outgoing(r.Context(), repoDir, stack.Git.Branch, stack.EditorFiles())
			gitCanCommit = err == nil && len(files)+commits > 0 && !stack.Git.ReadOnly
			gitUnpushed = unpushed(len(files), commits, err)
		}
	}
	// The source is read. The rest waits for hosts.
	unlock()
	var deployed deployedRevision
	// The deployed revision comes from the deploy records of the host that
	// deploys the stack; the engine is never asked.
	if auth.CookieAuthenticated(r) {
		deployed = h.deployedRevision(r.Context(), stack)
	}
	detail := &stackDetailData{
		Owner:            auth.IsAccount(r),
		SourceHistory:    h.sourceHistory != nil,
		Deployed:         deployed,
		CheckpointNotice: checkpointWarning(store.SourceCheckpointStatus(r.URL.Query().Get("checkpoint"))),
		GitRevision:      revision,
		GitModules:       gitModules,
		GitState:         gitState,
		GitStateDetail:   gitStateDetail,
		GitUnpushed:      gitUnpushed,
		GitCanCommit:     gitCanCommit,
		ReadOnly:         h.readOnly(stack),
		pageData:         pageData{Page: "stacks", ParentHref: "/stacks"},
		Stack:            stack,
		Files:            files,
		ActiveFile:       activeFile,
		FileContents:     fileContents,
		EngineAlignment:  h.engineAlignmentFor(stack, fileContents),
	}
	if role.CanOwn() {
		detail.Variables = h.stackVariables(name, variableError)
		detail.ManagedSecrets = h.usesManagedSecrets(name)
		// A stack from Git can only be refused it, so it is not told.
		detail.NewerRecipe = stack.Git == nil && h.recipeOf(stack).State == recipeNewer
	}
	detail.NeededSecrets = neededSecrets(r)
	detail.ComposeProject, detail.ComposeVariables = composeProject(r), composeVariables(r)
	detail.BroughtProject, detail.BroughtServices = broughtFrom(r)
	h.addHostTarget(r.Context(), detail, stack)
	detail.LocalName = h.machineName(r.Context())
	if auth.IsOwner(r) && auth.CookieAuthenticated(r) {
		detail.Updates = h.shownUpdates(stack)
		if detail.Updates != nil {
			detail.Updates.MayCheck, detail.Updates.MayChange = mayOf(r).CanRun(), mayOf(r).CanOwn()
		}
	}
	if auth.IsAccount(r) {
		detail.UpdateRule = h.updateRuleView(r.Context(), stack)
		reliability := h.stackReliabilityOf(r.Context(), stack)
		detail.Reliability = &reliability
	}
	detail.AutoRollbackSetting = auth.IsOwner(r) && auth.CookieAuthenticated(r)
	detail.DataFiles = h.dataFilesOpen(r, stack)
	detail.Waiting = h.waitingOf(name)
	detail.Drafts = h.waitingDrafts(r, name)
	detail.ApprovalPassword = detail.AutoRollbackSetting && (h.auth.Person(r) == "" || !h.auth.FreshSignIn(r))
	detail.OnePerson = !h.auth.OIDCEnabled()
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
	h.render(w, r, "stacks/detail.html", detail)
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

func (h *Handler) stackEditor(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	unlock, admitted := h.readStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.store.Get(name)
	if err != nil {
		http.Error(w, "Stack not found", http.StatusNotFound)
		return
	}

	// Active file: from query param or entrypoint.
	activeFile := r.URL.Query().Get("file")
	if activeFile == "" {
		if stack.Entrypoint != "" {
			activeFile = stack.Entrypoint
		} else {
			activeFile = "compose.pkl"
		}
	}

	change, pending, err := h.pending(stack)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	typed, changed := change.Files[activeFile]
	if typed.Deleted {
		http.Error(w, "The pending change of "+name+" deletes "+activeFile, http.StatusNotFound)
		return
	}
	if stack.Git != nil && !changed && !h.shippedFile(r.Context(), name, activeFile) {
		http.Error(w, activeFile+" is "+store.ErrNotKept.Error(), http.StatusNotFound)
		return
	}
	// A Git stack's tracked file that is not Pkl, such as a certificate, is read
	// from the checkout and only shown, never saved.
	gitFile := false
	var content string
	if gf, ok := h.store.(store.GitFiles); ok && stack.Git != nil && !store.IsPklFile(path.Base(activeFile)) {
		var raw []byte
		raw, err = gf.ReadGitFile(name, activeFile)
		content, gitFile = string(raw), true
	} else {
		content, err = h.editorReadFile(name, activeFile)
	}
	if errors.Is(err, store.ErrNotKept) {
		http.Error(w, activeFile+" is "+store.ErrNotKept.Error(), http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "Unable to read stack file", http.StatusInternalServerError)
		return
	}
	files, err := h.store.Files(name)
	if err != nil {
		http.Error(w, "Unable to list stack files", http.StatusInternalServerError)
		return
	}
	files = pendingList(files, change)
	nestedListWarning := false
	if local, ok := h.store.(store.LocalEditorWorkspace); ok {
		nested, err := local.LocalEditorFiles(name)
		if err != nil {
			nestedListWarning = true
		} else {
			files = append(files, nested...)
		}
	}
	entrypoint := stack.Entrypoint
	if entrypoint == "" {
		entrypoint = "compose.pkl"
	}
	// A read-only repository is only shown, as on the stack page.
	readOnly := h.readOnly(stack)
	size := len(content)
	binary := !store.IsPklFile(path.Base(activeFile)) && store.IsBinary([]byte(content))
	fileContents := map[string]string{activeFile: content}
	opened := store.ContentHash([]byte(content))
	if binary {
		content, fileContents = "", map[string]string{}
	}
	if activeFile != entrypoint || changed { // what is deployed, not what is typed
		entrypointContent, err := h.store.ReadFile(name, entrypoint)
		if err != nil {
			http.Error(w, "Unable to read stack entrypoint", http.StatusInternalServerError)
			return
		}
		fileContents[entrypoint] = entrypointContent
	}
	byCategory, _ := h.recipes.ListByCategory()

	h.render(w, r, "stacks/editor.html", &stackEditorData{
		pageData:           pageData{Page: "stacks", ParentHref: "/stacks/" + url.PathEscape(name)},
		Stack:              stack,
		ActiveFile:         activeFile,
		NestedFile:         isNestedModule(activeFile),
		PlainFile:          !store.IsPklFile(path.Base(activeFile)),
		BinaryFile:         binary,
		ReadOnlyFile:       gitFile || readOnly,
		ReadOnlyStack:      readOnly,
		Pending:            pending,
		Changed:            len(change.Files) > 0,
		FileSize:           size,
		DownloadURL:        "/web/stacks/" + url.PathEscape(name) + "/download?file=" + url.QueryEscape(activeFile),
		ActiveFileURL:      url.PathEscape(activeFile),
		NestedListWarning:  nestedListWarning,
		CheckpointNotice:   checkpointWarning(store.SourceCheckpointStatus(r.URL.Query().Get("checkpoint"))),
		PklContent:         content,
		OpenedHash:         opened,
		Files:              files,
		Snippets:           byCategory,
		SnippetCompletions: h.snippetCompletions(),
		EngineAlignment:    h.engineAlignmentFor(stack, fileContents),
		VariableNames:      h.variableNames(name),
	})
}

// variableNames are a stack's variable names, or none when they cannot be read.
// Values stay on the Variables tab.
func (h *Handler) variableNames(stack string) []string {
	if h.agent == nil || h.agent.Dill() == nil || h.agent.Dill().Variables == nil {
		return nil
	}
	variables, err := h.agent.Dill().Variables.Effective(stack)
	if err != nil {
		return nil
	}
	return slices.Sorted(maps.Keys(variables))
}

func (h *Handler) snippetCompletions() []map[string]string {
	items, err := h.recipes.List()
	if err != nil {
		return nil
	}
	completions := make([]map[string]string, 0, len(items))
	for _, item := range items {
		full, err := h.recipes.Get(item.Slug)
		if err != nil {
			continue
		}
		completions = append(completions, map[string]string{
			"name":        full.Name,
			"category":    full.Category,
			"description": full.Description,
			"body":        full.Body,
		})
	}
	return completions
}

// A Pkl module below the top level is read and written by the local editor
// methods, which only open one that exists; the general file, create, delete and
// entrypoint APIs keep their existing rules. A plain file below the top level,
// such as conf/nginx.conf, is one of the stack's files like any other.
func isNestedModule(filename string) bool {
	return strings.Contains(filename, "/") && store.IsPklFile(path.Base(filename))
}

func (h *Handler) editorReadFile(name, filename string) (string, error) {
	if stack, err := h.store.Get(name); err == nil {
		change, _, err := h.pending(stack)
		if err != nil {
			return "", err
		}
		if f, ok := change.Files[filename]; f.Deleted {
			return "", fs.ErrNotExist
		} else if ok {
			return f.Text, nil
		}
	}
	if isNestedModule(filename) {
		if local, ok := h.store.(store.LocalEditorWorkspace); ok {
			return local.ReadLocalEditorFile(name, filename)
		}
		return "", fmt.Errorf("nested editor unavailable")
	}
	return h.store.ReadFile(name, filename)
}

func (h *Handler) editorWriteFile(name, filename, content string) error {
	if isNestedModule(filename) {
		if local, ok := h.store.(store.LocalEditorWorkspace); ok {
			return local.WriteLocalEditorFile(name, filename, content)
		}
		return fmt.Errorf("nested editor unavailable")
	}
	return h.store.WriteFile(name, filename, content)
}

// fileHashHeader tells the editor what a save left in the file.
const fileHashHeader = "Brine-File-Hash"

// refuseStaleSave answers a save made from content the file no longer holds.
// base, when the form has it, is the hash of what the editor opened. The caller
// holds the stack, so nothing else writes between this and the save.
func (h *Handler) refuseStaleSave(w http.ResponseWriter, r *http.Request, name, filename, content string) bool {
	if !r.PostForm.Has("base") {
		return false
	}
	current, err := h.editorReadFile(name, filename)
	gone := errors.Is(err, fs.ErrNotExist)
	if err != nil && !gone {
		h.renderAlert(w, "error", "The file could not be read, so nothing was saved: "+err.Error())
		return true
	}
	now := ""
	if !gone {
		now = store.ContentHash([]byte(current))
	}
	// A repeat of a save whose answer was lost finds its own content there.
	if now == r.PostForm.Get("base") || (!gone && current == content) {
		return false
	}
	h.renderPartial(w, r, "file-conflict", struct{ Hash, ReloadURL string }{
		now, "/stacks/" + url.PathEscape(name) + "/edit?file=" + url.QueryEscape(filename),
	})
	return true
}

// --- HTMX partials ---

func (h *Handler) stackCreate(w http.ResponseWriter, r *http.Request) {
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

	if _, err := h.store.Create(name, entrypointContent); err != nil {
		h.renderAlert(w, "error", err.Error())
		return
	}

	if !h.recordMaker(w, r, name) {
		return
	}

	// Write any additional files (index 0 is compose.pkl, already written by Create).
	for i := 1; i < len(filenames) && i < len(filecontents); i++ {
		if filenames[i] == "" {
			continue
		}
		if err := h.store.WriteFile(name, filenames[i], filecontents[i]); err != nil {
			// The stack was made just now, under the lock: take all of it back.
			state := "Stack not created"
			if h.store.Delete(name) != nil {
				state = "Stack created"
			}
			h.renderAlert(w, "error", fmt.Sprintf("%s: failed to write %s: %s", state, filenames[i], err.Error()))
			return
		}
	}

	location := "/stacks/" + name
	query := composeNotice(r.PostForm)
	if lacked := h.lackedSecrets(r.Context(), name).Encode(); lacked != "" {
		query = strings.TrimPrefix(query+"&"+lacked, "&")
	}
	if query != "" {
		location += "?" + query
	}
	w.Header().Set("HX-Redirect", location)
	w.WriteHeader(http.StatusOK)
}

func (h *Handler) stackUpdate(w http.ResponseWriter, r *http.Request) {
	checkpoint, release := h.BeginSourceSave(r)
	defer release()
	name := chi.URLParam(r, "name")
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	if err := r.ParseForm(); err != nil {
		h.renderAlert(w, "error", "Invalid form data")
		return
	}
	pkl := r.FormValue("pkl_content")
	filename := r.FormValue("active_file")
	opened := filename
	if opened == "" {
		stack, err := h.store.Get(name)
		if err != nil {
			h.renderAlert(w, "error", err.Error())
			return
		}
		opened = stack.EffectiveEntrypoint()
	}
	if h.refuseStaleSave(w, r, name, opened, pkl) {
		return
	}
	if h.pendingEdit(w, r, name, "/stacks/"+name, func(st *store.Stack, by string) error {
		w.Header().Set(fileHashHeader, store.ContentHash([]byte(pkl)))
		return h.repos.WriteFile(r.Context(), st, opened, pkl, by)
	}) {
		return
	}
	made, ok := h.changing(w, r, name)
	if !ok {
		return
	}
	defer made()
	if filename != "" {
		if err := h.editorWriteFile(name, filename, pkl); err != nil {
			h.renderAlert(w, "error", err.Error())
			return
		}
	} else {
		if _, err := h.store.Update(name, pkl); err != nil {
			h.renderAlert(w, "error", err.Error())
			return
		}
	}
	w.Header().Set(fileHashHeader, store.ContentHash([]byte(pkl)))
	w.Header().Set("HX-Redirect", checkpointNotice(w, checkpoint(name), "/stacks/"+name))
	w.WriteHeader(http.StatusOK)
}

func (h *Handler) stackValidate(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	release, admitted := h.readStack(w, r, name)
	if !admitted {
		return
	}
	defer release()
	stack, err := h.store.Get(name)
	if err != nil {
		h.renderAlert(w, "error", "Stack not found")
		return
	}
	if err := r.ParseForm(); err != nil {
		h.renderAlert(w, "error", "Invalid form data")
		return
	}
	if r.PostFormValue("live") == "1" {
		h.stackLiveCheck(w, r, stack, release)
		return
	}
	content, submitted := r.Form["pkl_content"]
	if !submitted {
		h.validateSaved(w, r, stack, release)
		return
	}
	if isNestedModule(r.FormValue("active_file")) {
		h.renderAlert(w, "warning", "Nested module drafts cannot be validated directly. Save the module, then validate the saved entrypoint.")
		return
	}
	if f := r.FormValue("active_file"); f != "" && !store.IsPklFile(path.Base(f)) {
		h.renderAlert(w, "warning", "Only Pkl files are validated. This file is kept as it is.")
		return
	}
	file := filepath.Base(stack.PklPath)
	if filename := r.FormValue("active_file"); filename != "" {
		if _, err := h.editorReadFile(name, filename); err != nil {
			h.renderAlert(w, "error", err.Error())
			return
		}
		file = filename
	}
	if err := h.validateCopy(r.Context(), stack, file, &content[0], release); err != nil {
		h.renderValidationFailure(w, "Draft validation failed:\n", err, filepath.Base(file), true)
		return
	}
	h.renderAlert(w, "success", "Draft validated. Changes are not saved by validation.")
}

// stackValidateSaved checks what is saved, and reads nothing the request
// carries: it is the check of those who may not send text to be evaluated.
func (h *Handler) stackValidateSaved(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	release, admitted := h.readStack(w, r, name)
	if !admitted {
		return
	}
	defer release()
	stack, err := h.store.Get(name)
	if err != nil {
		h.renderAlert(w, "error", "Stack not found")
		return
	}
	h.validateSaved(w, r, stack, release)
}

func (h *Handler) validateSaved(w http.ResponseWriter, r *http.Request, stack *store.Stack, release func()) {
	if err := h.validateCopy(r.Context(), stack, "", nil, release); err != nil {
		h.renderValidationFailure(w, "Saved entrypoint validation failed:\n", err, "", false)
		return
	}
	h.renderAlert(w, "success", "Saved entrypoint validated.")
}

// validateCopy checks a private copy of the stack's folder, releasing the
// stack's lock once it is made: what is saved, or text typed for file.
func (h *Handler) validateCopy(ctx context.Context, stack *store.Stack, file string, text *string, release func()) error {
	var copied *dill.Copy
	var err error
	if text == nil {
		copied, err = h.agent.Dill().Copy(stack.PklPath)
	} else {
		copied, err = h.draftCopy(stack, file)
	}
	release()
	if err != nil {
		return err
	}
	defer copied.Close()
	return copied.Validate(ctx, text)
}

func (h *Handler) stackFmt(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	unlock, admitted := h.readStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.store.Get(name)
	if err != nil {
		http.Error(w, "Stack not found", http.StatusNotFound)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form data", http.StatusBadRequest)
		return
	}
	activeFile := r.FormValue("active_file")
	if isNestedModule(activeFile) {
		http.Error(w, "Nested module formatting is unsupported; save the module, then validate the saved entrypoint", http.StatusUnprocessableEntity)
		return
	}
	if activeFile != "" && !store.IsPklFile(path.Base(activeFile)) {
		http.Error(w, "Only Pkl files are formatted", http.StatusUnprocessableEntity)
		return
	}
	content := r.FormValue("pkl_content")

	if activeFile != "" {
		if _, err := h.editorReadFile(name, activeFile); err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
	}

	formatted, err := h.agent.Dill().Fmt(r.Context(), stack.PklPath, content)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprint(w, formatted)
}

// stackContainers is the Overview's read of a stack's containers.
func (h *Handler) stackContainers(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	unlock, admitted := h.readStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	// Return a swappable partial even on failure so polling and manual refresh
	// remain recoverable. Never expose subprocess output or workspace paths.
	unavailable := func(message string) {
		h.renderPartial(w, r, "stack-containers-error", struct {
			Name    string
			Message string
		}{name, message})
	}
	stack, err := h.store.Get(name)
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
	h.renderPartial(w, r, "stack-containers", view)
}

// --- Stack file HTMX partials ---

func (h *Handler) stackFileCreate(w http.ResponseWriter, r *http.Request) {
	checkpoint, release := h.BeginSourceSave(r)
	defer release()
	name := chi.URLParam(r, "name")
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	if err := r.ParseForm(); err != nil {
		h.renderAlert(w, "error", "Invalid form data")
		return
	}
	filename := r.FormValue("filename")
	if filename == "" {
		h.renderAlert(w, "error", "Filename is required")
		return
	}
	if h.pendingEdit(w, r, name, "/stacks/"+name+"/edit?file="+url.QueryEscape(filename), func(st *store.Stack, by string) error {
		if _, err := h.editorReadFile(name, filename); err == nil {
			return fmt.Errorf("%s is already a file of the stack", filename)
		}
		return h.repos.WriteFile(r.Context(), st, filename, "", by)
	}) {
		return
	}
	made, ok := h.changing(w, r, name)
	if !ok {
		return
	}
	defer made()
	if err := h.store.WriteFile(name, filename, ""); err != nil {
		h.renderAlert(w, "error", err.Error())
		return
	}
	// Redirect to editor with the new file active.
	w.Header().Set("HX-Redirect", checkpointNotice(w, checkpoint(name), "/stacks/"+name+"/edit?file="+url.QueryEscape(filename)))
	w.WriteHeader(http.StatusOK)
}

func (h *Handler) stackFileUpdate(w http.ResponseWriter, r *http.Request) {
	checkpoint, release := h.BeginSourceSave(r)
	defer release()
	name := chi.URLParam(r, "name")
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	filename := routeFilename(r)
	if err := r.ParseForm(); err != nil {
		h.renderAlert(w, "error", "Invalid form data")
		return
	}
	content := r.FormValue("pkl_content")
	if h.refuseStaleSave(w, r, name, filename, content) {
		return
	}
	made, ok := h.changing(w, r, name)
	if !ok {
		return
	}
	defer made()
	if err := h.store.WriteFile(name, filename, content); err != nil {
		h.renderAlert(w, "error", err.Error())
		return
	}
	if status := checkpoint(name); status != "" {
		checkpointNotice(w, status, "")
		h.renderAlert(w, "warning", checkpointWarning(status))
		return
	}
	h.renderAlert(w, "success", "Saved")
}

func (h *Handler) stackFileDelete(w http.ResponseWriter, r *http.Request) {
	checkpoint, release := h.BeginSourceSave(r)
	defer release()
	name := chi.URLParam(r, "name")
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	filename := routeFilename(r)
	if h.pendingEdit(w, r, name, "/stacks/"+name+"/edit", func(st *store.Stack, by string) error {
		return h.repos.DeleteFile(r.Context(), st, filename, by)
	}) {
		return
	}
	made, ok := h.changing(w, r, name)
	if !ok {
		return
	}
	defer made()
	if err := h.store.DeleteFile(name, filename); err != nil {
		h.renderAlert(w, "error", err.Error())
		return
	}
	w.Header().Set("HX-Redirect", checkpointNotice(w, checkpoint(name), "/stacks/"+name+"/edit"))
	w.WriteHeader(http.StatusOK)
}

func (h *Handler) stackSetEntrypoint(w http.ResponseWriter, r *http.Request) {
	checkpoint, release := h.BeginSourceSave(r)
	defer release()
	name := chi.URLParam(r, "name")
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	if err := r.ParseForm(); err != nil {
		h.renderAlert(w, "error", "Invalid form data")
		return
	}
	filename := r.FormValue("filename")
	made, ok := h.changing(w, r, name)
	if !ok {
		return
	}
	defer made()
	if err := h.store.SetEntrypoint(name, filename); err != nil {
		h.renderAlert(w, "error", err.Error())
		return
	}
	if status := checkpoint(name); status != "" {
		checkpointNotice(w, status, "")
		h.renderAlert(w, "warning", checkpointWarning(status))
		return
	}
	h.renderAlert(w, "success", "Entrypoint set to "+filename)
}

// --- Git HTMX partials ---

// stackGitCreate clones a remote repo and registers the stack.
// Accepts a form with: name, engine, git_url, git_branch, git_folder,
// git_auto_deploy (checkbox), git_poll_interval, git_entrypoint.
func (h *Handler) stackGitCreate(w http.ResponseWriter, r *http.Request) {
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

	ctx, cancel := gitpkg.CreateContext(r.Context(), h.deployTimeout)
	defer cancel()
	if h.agent != nil && h.agent.Dill() != nil {
		unlock, err := h.agent.Dill().LockStackContext(ctx, name)
		if err != nil {
			h.renderAlert(w, "error", "Git stack creation failed; check the stack name before retrying")
			return
		}
		defer unlock()
	}
	if _, err := gitpkg.CreateStack(ctx, h.store, h.git, name, src, entrypoint); err != nil {
		h.renderAlert(w, "error", gitpkg.CreateFailure(err))
		return
	}
	if !h.recordMaker(w, r, name) {
		return
	}
	location := "/stacks/" + name
	if lacked := h.lackedSecrets(r.Context(), name).Encode(); lacked != "" {
		location += "?" + lacked
	}
	w.Header().Set("HX-Redirect", location)
	w.WriteHeader(http.StatusOK)
}

// stackGitPull pulls from origin and shows the result.
func (h *Handler) stackGitPull(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.store.Get(name)
	if err != nil || stack.Git == nil {
		h.renderAlert(w, "error", "Stack not found or not git-backed")
		return
	}
	repoDir, err := h.store.RepoDir(name)
	if err != nil {
		h.renderAlert(w, "error", "Repository directory unavailable")
		return
	}
	ctx, cancel := httpx.Detached(r.Context(), h.deployTimeout)
	defer cancel()
	if err := h.fetchRepository(r.Context(), stack); err != nil {
		h.renderAlert(w, "error", "The repository could not be fetched: "+store.RedactURLs(err.Error()))
		return
	}
	changed, commit, err := gitpkg.PullAndRecord(gitpkg.KeepEdits(ctx), h.git, h.store, name, repoDir, stack.Git)
	if errors.Is(err, gitpkg.ErrDiverged) || errors.Is(err, gitpkg.ErrBranchChanged) || errors.Is(err, gitpkg.ErrEditsOverlap) {
		h.renderPartial(w, r, "git-remote-offer", map[string]any{"Stack": name, "Message": "Git pull: " + err.Error() + "."})
		return
	}
	if err != nil {
		h.renderAlert(w, "error", "git pull: "+err.Error())
		return
	}
	if commit == "" {
		h.renderAlert(w, "warning", "Git pull completed, but the current revision is unavailable. Inspect the working tree and revision before deploying.")
		return
	}
	if changed {
		h.renderAlert(w, "success", fmt.Sprintf("Pulled — now at %s", commit))
	} else {
		h.renderAlert(w, "info", fmt.Sprintf("Already up to date (%s)", commit))
	}
}

// stackGitUpdateSource saves updated git source settings.
func (h *Handler) stackGitUpdateSource(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	if err := r.ParseForm(); err != nil {
		h.renderAlert(w, "error", "Invalid form data")
		return
	}
	stack, err := h.store.Get(name)
	if err != nil || stack.Git == nil {
		h.renderAlert(w, "error", "Stack not found or not git-backed")
		return
	}
	src := *stack.Git
	if v := r.FormValue("git_branch"); v != "" {
		src.Branch = v
	}
	src.Folder = r.FormValue("git_folder")
	src.ReadOnly = r.FormValue("git_read_only") == "on"
	src.AutoDeploy = r.FormValue("git_auto_deploy") == "on"
	src.PollInterval = r.FormValue("git_poll_interval")
	src.Submodules = r.FormValue("git_submodules") == "on"
	// Its repository decides the rest, so the form sends only auto-deploy.
	if src.Repository != "" {
		src = *stack.Git
		src.AutoDeploy = r.FormValue("git_auto_deploy") == "on"
	}

	if src.Branch != stack.Git.Branch || src.Folder != stack.Git.Folder || src.Submodules != stack.Git.Submodules {
		made, ok := h.changing(w, r, name)
		if !ok {
			return
		}
		defer made()
	}
	if err := h.store.UpdateGitSource(name, &src); err != nil {
		h.renderAlert(w, "error", err.Error())
		return
	}
	h.renderAlert(w, "success", "Git settings saved")
}

// stackAutoRollback saves whether the stack's automatic deploys roll back. Only
// the owner, signed in with a browser session, may.
func (h *Handler) stackAutoRollback(w http.ResponseWriter, r *http.Request) {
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
	if err := h.store.SetAutoRollback(name, r.PostFormValue("auto_rollback") == "on"); err != nil {
		h.renderAlert(w, "error", "The setting could not be saved")
		return
	}
	h.renderAlert(w, "success", "Automatic deploy setting saved")
}

// renderAlert writes what an action did, for an HTMX swap target: an error as
// an alert, anything else as a line or a waiting alert.
func (h *Handler) renderAlert(w http.ResponseWriter, alertType, msg string) {
	if alertType == "error" {
		audit.Failed(w)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	switch alertType {
	case "success":
		fmt.Fprintf(w, `<p class="ui-okline" role="status"><span class="ui-mark ui-mark-ok" role="img" aria-label="Done"></span><span>%s</span></p>`, htmlEscape(msg))
	case "error":
		fmt.Fprintf(w, `%s<p class="ui-alert-text ui-alert-raw">%s</p></div>`, alertStart("wrong"), htmlEscape(msg))
	case "warning": // what happened could not be confirmed
		fmt.Fprintf(w, `%s<p class="ui-alert-text ui-alert-raw">%s</p></div>`, alertStart("unknown"), htmlEscape(msg))
	default:
		fmt.Fprintf(w, `%s<p class="ui-alert-text ui-alert-raw">%s</p></div>`, alertStart("waiting"), htmlEscape(msg))
	}
}

// alertStart opens an alert written without a template, as ui/alert-open does.
func alertStart(level string) string {
	return `<div class="ui-alert ui-alert-` + level + `"><span class="ui-mark ui-mark-` + level + `" role="img" aria-label="` + levelName(level) + `"></span>`
}

// renderValidationFailure renders a validation error. When Dill reported
// per-line diagnostics they follow as a list; entries for editorFile (the file
// open in the draft editor) are buttons that move the editor caret, all others
// are plain text with their file name. Everything is escaped.
func (h *Handler) renderValidationFailure(w http.ResponseWriter, prefix string, err error, editorFile string, draft bool) {
	if _, held := hostdeploy.HeldReason(err); held != "" {
		h.renderAlert(w, "warning", "Not checked: "+held+".")
		return
	}
	var ev *dill.EvaluatorError
	if !errors.As(err, &ev) || len(ev.Diagnostics) == 0 {
		h.renderAlert(w, "error", prefix+err.Error())
		return
	}
	var b strings.Builder
	b.WriteString(alertStart("wrong") + `<p class="ui-alert-text ui-alert-raw">`)
	b.WriteString(htmlEscape(prefix + ev.Message))
	b.WriteString(`</p><div class="ui-alert-more"><p class="ui-diag-title">Locations reported by Dill`)
	if draft {
		for _, d := range ev.Diagnostics {
			if d.File == editorFile {
				b.WriteString(`. F8 in the editor jumps to the next problem`)
				break
			}
		}
	}
	b.WriteString(`</p><ol class="ui-diag-list" data-diagnostics>`)
	for _, d := range ev.Diagnostics {
		loc := d.File + ":" + strconv.Itoa(d.Line)
		if d.Column > 0 {
			loc += ":" + strconv.Itoa(d.Column)
		}
		text := `<code class="ui-diag-loc">` + htmlEscape(loc) + `</code> <span class="ui-diag-msg">` + htmlEscape(d.Message) + `</span>`
		if draft && d.File == editorFile {
			fmt.Fprintf(&b, `<li><button type="button" class="ui-diag-item" data-diag-line="%d" data-diag-col="%d">%s</button></li>`, d.Line, d.Column, text)
		} else {
			b.WriteString(`<li class="ui-diag-item">` + text + `</li>`)
		}
	}
	b.WriteString(`</ol></div></div>`)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, b.String())
}

func htmlEscape(s string) string {
	replacer := strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		`"`, "&#34;",
	)
	return replacer.Replace(s)
}

// routeFilename is the file named in the route. A path below the top level
// arrives with its slashes escaped, which the router leaves as they came.
func routeFilename(r *http.Request) string {
	name := chi.URLParam(r, "filename")
	if decoded, err := url.PathUnescape(name); err == nil {
		return decoded
	}
	return name
}

// stackFileUpload keeps an uploaded file, of any bytes, in a workspace stack: a
// new file under the name given or the one it came with, or the bytes of a file
// that is already kept.
func (h *Handler) stackFileUpload(w http.ResponseWriter, r *http.Request) {
	checkpoint, release := h.BeginSourceSave(r)
	defer release()
	name := chi.URLParam(r, "name")
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	files, ok := h.store.(store.BinaryFiles)
	if !ok {
		h.renderAlert(w, "error", "This storage cannot keep uploaded files")
		return
	}
	// A little more than the limit, so a file one byte over is refused by the
	// store with its reason, not cut short here.
	r.Body = http.MaxBytesReader(w, r.Body, store.MaxFileBytes+1<<20)
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		h.renderAlert(w, "error", "The upload could not be read; it may be larger than "+strconv.Itoa(store.MaxFileBytes>>20)+" MiB")
		return
	}
	defer r.MultipartForm.RemoveAll()
	file, header, err := r.FormFile("file")
	if err != nil {
		h.renderAlert(w, "error", "Choose a file to upload")
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, store.MaxFileBytes+1))
	if err != nil {
		h.renderAlert(w, "error", "The upload could not be read")
		return
	}
	filename := strings.TrimSpace(r.FormValue("path"))
	if filename == "" {
		filename = path.Base(strings.ReplaceAll(header.Filename, "\\", "/"))
	}
	made, ok := h.changing(w, r, name)
	if !ok {
		return
	}
	defer made()
	if err := files.WriteFileBytes(name, filename, data); err != nil {
		h.renderAlert(w, "error", err.Error())
		return
	}
	audit.NoteObject(r.Context(), name+"/"+filename)
	w.Header().Set("HX-Redirect", checkpointNotice(w, checkpoint(name), "/stacks/"+name+"/edit?file="+url.QueryEscape(filename)))
	w.WriteHeader(http.StatusOK)
}

// readOnly reports whether the stack's files are only shown: its repository is
// read-only and takes no change from Brine.
func (h *Handler) readOnly(st *store.Stack) bool {
	return st.Git != nil && st.Git.ReadOnly && !h.repos.AllowsChanges(st)
}

func (h *Handler) isGitStack(name string) bool {
	stack, err := h.store.Get(name)
	return err == nil && stack.Git != nil
}

// shippedFile reports whether filename is a file the stack deploys. A workspace
// stack's store already says so; a Git stack's checkout also holds what a
// container wrote through a bind, which is neither read nor downloaded.
func (h *Handler) shippedFile(ctx context.Context, name, filename string) bool {
	stack, err := h.store.Get(name)
	if err != nil {
		return false
	}
	if stack.Git == nil {
		return true
	}
	repo, err := h.store.RepoDir(name)
	if err != nil {
		return false
	}
	own, _ := h.store.GitSourceFiles(name)
	return h.git.Shipped(ctx, repo, stack.Git.Folder, own, filename)
}

// stackFileDownload sends a kept file as the bytes it holds, never as a page.
func (h *Handler) stackFileDownload(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	unlock, admitted := h.readStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	files, ok := h.store.(store.BinaryFiles)
	if !ok {
		http.Error(w, "File unavailable", http.StatusNotFound)
		return
	}
	filename := r.URL.Query().Get("file")
	if !h.shippedFile(r.Context(), name, filename) {
		http.Error(w, "File unavailable", http.StatusNotFound)
		return
	}
	var data []byte
	var err error
	if gf, ok := h.store.(store.GitFiles); ok && h.isGitStack(name) {
		data, err = gf.ReadGitFile(name, filename)
	} else {
		data, err = files.ReadFileBytes(name, filename)
	}
	if err != nil {
		http.Error(w, "File unavailable", http.StatusNotFound)
		return
	}
	httpx.ServeAttachment(w, path.Base(filename), data)
}

// recordMaker records who made the stack that was made just now, under its lock.
// When that fails it takes the stack back and says whether it is gone.
func (h *Handler) recordMaker(w http.ResponseWriter, r *http.Request, name string) bool {
	if h.store.RecordChange(name, auth.By(r.Context())) == nil {
		return true
	}
	state := "Stack not created"
	if h.store.Delete(name) != nil {
		state = "Stack created"
	}
	h.renderAlert(w, "error", state+": who made it could not be saved")
	return false
}

// changing records the person as one who changed what a plan of the stack reads,
// every stack's when name is "". It is called before the change, which is not
// made when that fails, and what it returns once the change is made, so that a
// plan which read what was there before does not count it as deployed.
func (h *Handler) changing(w http.ResponseWriter, r *http.Request, name string) (made func(), ok bool) {
	by := auth.By(r.Context())
	record := func() error {
		if name == "" {
			return h.store.RecordGlobalChange(by)
		}
		return h.store.RecordChange(name, by)
	}
	if err := record(); err != nil {
		h.renderAlert(w, "error", "Who is changing the stack could not be saved, so nothing was changed")
		return nil, false
	}
	return func() {
		if err := record(); err != nil {
			log.Print("Who changed a stack could not be saved again after the change")
		}
	}, true
}
