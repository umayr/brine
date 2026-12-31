package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/dill"
	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/pkl"
	"github.com/umayr/brine/internal/store"
)

// editorPages change a stack's files, here and with its Git remote.
type editorPages struct{ *Handler }

func (h *editorPages) routes(r router) {
	r.short.Get("/stacks/{host}/{name}/edit", h.stackEditor)
	r.short.Put("/web/stacks/{host}/{name}", h.stackUpdate)
	r.short.Post("/web/stacks/{host}/{name}/validate", h.stackValidate)
	r.short.Post("/web/stacks/{host}/{name}/validate/saved", h.stackValidateSaved)
	r.short.Post("/web/stacks/{host}/{name}/fmt", h.stackFmt)
	r.short.Post("/web/stacks/{host}/{name}/files", h.stackFileCreate)
	r.short.Post("/web/stacks/{host}/{name}/files/upload", h.stackFileUpload)
	r.short.Get("/web/stacks/{host}/{name}/download", h.stackFileDownload)
	r.short.Put("/web/stacks/{host}/{name}/files/{filename}", h.stackFileUpdate)
	r.short.Delete("/web/stacks/{host}/{name}/files/{filename}", h.stackFileDelete)
	r.short.Post("/web/stacks/{host}/{name}/entrypoint", h.stackSetEntrypoint)
	r.short.Put("/web/stacks/{host}/{name}/git", h.stackGitUpdateSource)
	r.long.Post("/web/stacks/{host}/{name}/git/pull", h.stackGitPull)
	r.long.Post("/web/stacks/{host}/{name}/git/remote", h.stackGitRemoteReview)
	r.long.Post("/web/stacks/{host}/{name}/git/remote/apply", h.stackGitRemoteApply)
}

type stackEditorData struct {
	Ref        string // the stack's "host/name"
	NestedFile bool
	// ActiveFileURL is ActiveFile as one path segment.
	ActiveFileURL string
	// PlainFile is a file that is not Pkl, such as a config a stack binds: it is
	// saved as it is, and Dill neither validates nor formats it.
	PlainFile bool
	// BinaryFile is a plain file that is not text: it is listed, downloaded,
	// replaced and deleted, never edited here. FileSize is its size in bytes.
	BinaryFile bool
	// ReadOnlyFile is a tracked file of a Git stack: shown and downloaded, never
	// replaced or deleted here.
	ReadOnlyFile bool
	// ReadOnlyStack is a stack of a read-only repository: nothing is edited,
	// added or removed.
	ReadOnlyStack bool
	// Pending is a stack whose edits are kept as a change of its repository, and
	// Changed whether it has one.
	Pending, Changed  bool
	FileSize          int
	DownloadURL       string
	NestedListWarning bool
	// MoreFiles says that the stack has more files than are listed.
	MoreFiles bool
	pageData
	Stack      *store.Stack
	ActiveFile string
	PklContent string
	// OpenedHash is the hash of PklContent, which a save sends back.
	OpenedHash         string
	Files              []string
	Snippets           map[string][]*store.Recipe
	SnippetCompletions []map[string]string
	EngineAlignment    engineAlignment
	// VariableNames are the stack's configuration variables, offered inside
	// dill.variable("…"). Names only.
	VariableNames []string
	// TemplateSettings are what the templates of the open file declare.
	TemplateSettings []pkl.Setting
}

func (h *editorPages) stackEditor(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	id, ok := h.stackAt(w, r)
	if !ok {
		return
	}
	unlock, admitted := h.readStack(w, r, id)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.Stacks.Get(id)
	if err != nil {
		http.Error(w, "Stack not found", http.StatusNotFound)
		return
	}

	// Active file: from query param or entrypoint.
	activeFile := r.URL.Query().Get("file")
	if activeFile == "" {
		activeFile = stack.EffectiveEntrypoint()
	}

	change, pending, err := h.repositories.pending(stack)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	typed, changed := change.Files[activeFile]
	if typed.Deleted {
		http.Error(w, "The pending change of "+name+" deletes "+activeFile, http.StatusNotFound)
		return
	}
	if stack.Git != nil && !changed && !h.shippedFile(r.Context(), id, activeFile) {
		http.Error(w, activeFile+" is "+store.ErrNotKept.Error(), http.StatusNotFound)
		return
	}
	// A Git stack's file that is not Pkl is read from the checkout, unless the
	// pending change holds it.
	var content string
	if stack.Git != nil && !changed && !store.IsPklFile(path.Base(activeFile)) {
		var raw []byte
		raw, err = h.Stacks.ReadGitFile(id, activeFile)
		content = string(raw)
	} else {
		content, err = h.editorReadFile(id, activeFile)
	}
	if errors.Is(err, store.ErrNotKept) {
		http.Error(w, activeFile+" is "+store.ErrNotKept.Error(), http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "Unable to read stack file", http.StatusInternalServerError)
		return
	}
	listed, err := h.Git.StackFiles(r.Context(), h.Stacks, stack)
	if err != nil {
		http.Error(w, "Unable to list stack files", http.StatusInternalServerError)
		return
	}
	files := pendingList(listed.Names, change)
	nested, err := h.Stacks.LocalEditorFiles(id)
	nestedListWarning := err != nil
	entrypoint := stack.EffectiveEntrypoint()
	files = entrypointFirst(append(files, nested...), entrypoint)
	// The open file has its tab, also when the list is full.
	if !slices.Contains(files, activeFile) {
		files = append(files, activeFile)
	}
	// A read-only repository is only shown, as on the stack page.
	readOnly := h.readOnly(stack)
	size := len(content)
	binary := !store.IsPklFile(path.Base(activeFile)) && store.IsBinary([]byte(content))
	// Of a Git stack's files that are not Pkl, one that is binary, in a
	// submodule or not to be written by name, such as a certificate, is only shown.
	gitFile := stack.Git != nil && !store.IsPklFile(path.Base(activeFile)) &&
		(binary || store.ValidateGitFile(activeFile) != nil || h.inSubmodule(stack, activeFile))
	fileContents := map[string]string{activeFile: content}
	opened := store.ContentHash([]byte(content))
	if binary {
		content, fileContents = "", map[string]string{}
	}
	if activeFile != entrypoint || changed { // what is deployed, not what is typed
		entrypointContent, err := h.Stacks.ReadFile(id, entrypoint)
		if err != nil {
			http.Error(w, "Unable to read stack entrypoint", http.StatusInternalServerError)
			return
		}
		fileContents[entrypoint] = entrypointContent
	}
	// Building blocks are the owner's library, not the stack's.
	var byCategory map[string][]*store.Recipe
	var completions []map[string]string
	if mayOf(r).CanOwn() {
		byCategory, _ = h.Recipes.ListByCategory()
		completions = h.snippetCompletions()
	}

	h.render(w, "stacks/editor.html", &stackEditorData{
		Ref:                addressed(r),
		pageData:           h.head(r, "stacks").under(stackHref(addressed(r))).showing(addressed(r), stack.ID),
		Stack:              stack,
		ActiveFile:         activeFile,
		NestedFile:         store.IsNestedModule(activeFile),
		PlainFile:          !store.IsPklFile(path.Base(activeFile)),
		BinaryFile:         binary,
		ReadOnlyFile:       gitFile || readOnly,
		ReadOnlyStack:      readOnly,
		Pending:            pending,
		Changed:            len(change.Files) > 0,
		FileSize:           size,
		DownloadURL:        "/web/stacks/" + addressed(r) + "/download?file=" + url.QueryEscape(activeFile),
		ActiveFileURL:      url.PathEscape(activeFile),
		NestedListWarning:  nestedListWarning || listed.Unlisted,
		MoreFiles:          listed.More,
		PklContent:         content,
		OpenedHash:         opened,
		Files:              files,
		Snippets:           byCategory,
		SnippetCompletions: completions,
		EngineAlignment:    h.stacks.engineAlignmentFor(stack, fileContents),
		VariableNames:      h.variableNames(r.Context(), id),
		TemplateSettings:   h.templateSettings(r.Context(), id, activeFile),
	})
}

// inSubmodule reports whether a Git stack's file is one of a submodule, or
// whether that cannot be told.
func (h *editorPages) inSubmodule(st *store.Stack, file string) bool {
	repo, err := h.Stacks.RepoDir(st.ID)
	if err != nil {
		return true
	}
	modules, err := h.Git.Submodules(repo, st.Git.Folder)
	return err != nil || slices.ContainsFunc(modules, func(m gitpkg.Submodule) bool {
		return strings.HasPrefix(path.Join(st.Git.Folder, file), m.Path+"/")
	})
}

// entrypointFirst puts the file a stack is deployed from at the head of its files.
func entrypointFirst(files []string, entrypoint string) []string {
	if at := slices.Index(files, entrypoint); at > 0 {
		files = slices.Insert(slices.Delete(files, at, at+1), 0, entrypoint)
	}
	return files
}

// templateSettings are those of the templates of file, or none when the stack's
// files cannot be read: the editor then offers less.
func (h *editorPages) templateSettings(ctx context.Context, stack store.StackID, file string) []pkl.Setting {
	modules, folder, _ := h.Deploys.RepositoryModules(ctx, stack, h.editorReadFile)
	return pkl.TemplateSettings(path.Join(folder, file), func(name string) (string, error) {
		if text, ok := modules[name]; ok {
			return text, nil
		}
		return "", fs.ErrNotExist
	})
}

// variableNames are a stack's variable names, as a recipe asks dill:helpers for
// them, or none when they cannot be read. Values stay on the Variables tab.
func (h *editorPages) variableNames(ctx context.Context, stack store.StackID) []string {
	variables, err := h.Agent.Dill().Variables.Effective(stack)
	if err != nil {
		return nil
	}
	visible := h.visibleVariable(ctx, stack)
	var names []string
	for _, name := range slices.Sorted(maps.Keys(variables)) {
		if name = strings.TrimPrefix(name, configvars.Prefix); visible(name) {
			names = append(names, name)
		}
	}
	return names
}

func (h *editorPages) snippetCompletions() []map[string]string {
	items, err := h.Recipes.List()
	if err != nil {
		return nil
	}
	completions := make([]map[string]string, 0, len(items))
	for _, item := range items {
		full, err := h.Recipes.Get(item.Slug)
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

func (h *editorPages) editorReadFile(id store.StackID, filename string) (string, error) {
	if stack, err := h.Stacks.Get(id); err == nil {
		change, _, err := h.repositories.pending(stack)
		if err != nil {
			return "", err
		}
		if f, ok := change.Files[filename]; f.Deleted {
			return "", fs.ErrNotExist
		} else if ok {
			return f.Text, nil
		}
	}
	return h.Stacks.ReadEditorFile(id, filename)
}

// fileHashHeader tells the editor what a save left in the file.
const fileHashHeader = "Brine-File-Hash"

// refuseStaleSave answers a save made from content the file no longer holds.
// base, when the form has it, is the hash of what the editor opened. The caller
// holds the stack, so nothing else writes between this and the save.
func (h *editorPages) refuseStaleSave(w http.ResponseWriter, r *http.Request, id store.StackID, name, filename, content string) bool {
	if !r.PostForm.Has("base") {
		return false
	}
	current, err := h.editorReadFile(id, filename)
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
	audit.Failed(w)
	h.render(w, "file-conflict", struct{ Hash, ReloadURL string }{
		now, stackHref(addressed(r)) + "/edit?file=" + url.QueryEscape(filename),
	})
	return true
}

func (h *editorPages) stackUpdate(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	id, ok := h.alertStackAt(w, r)
	if !ok {
		return
	}
	unlock, admitted := h.admitStack(w, r, id)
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
		stack, err := h.Stacks.Get(id)
		if err != nil {
			h.renderAlert(w, "error", err.Error())
			return
		}
		opened = stack.EffectiveEntrypoint()
	}
	if h.refuseStaleSave(w, r, id, name, opened, pkl) {
		return
	}
	if h.repositories.pendingEdit(w, r, "/stacks/"+addressed(r), func(st *store.Stack, by string) error {
		w.Header().Set(fileHashHeader, store.ContentHash([]byte(pkl)))
		return h.Repos.WriteFile(r.Context(), st, opened, pkl, by)
	}) {
		return
	}
	made, ok := h.saving(w, r, id)
	if !ok {
		return
	}
	defer made()
	if filename != "" {
		if err := h.Git.SaveFile(r.Context(), h.Stacks, id, filename, pkl); err != nil {
			h.renderAlert(w, "error", err.Error())
			return
		}
	} else {
		if _, err := h.Stacks.Update(id, pkl); err != nil {
			h.renderAlert(w, "error", err.Error())
			return
		}
	}
	w.Header().Set(fileHashHeader, store.ContentHash([]byte(pkl)))
	w.Header().Set("HX-Redirect", stackHref(addressed(r)))
	w.WriteHeader(http.StatusOK)
}

func (h *editorPages) stackValidate(w http.ResponseWriter, r *http.Request) {
	id, ok := h.alertStackAt(w, r)
	if !ok {
		return
	}
	release, admitted := h.readStack(w, r, id)
	if !admitted {
		return
	}
	defer release()
	stack, err := h.Stacks.Get(id)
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
	if store.IsNestedModule(r.FormValue("active_file")) {
		h.renderAlert(w, "warning", "Nested module drafts cannot be validated directly. Save the module, then validate the saved entrypoint.")
		return
	}
	if f := r.FormValue("active_file"); f != "" && !store.IsPklFile(path.Base(f)) {
		h.renderAlert(w, "warning", "Only Pkl files are validated. This file is kept as it is.")
		return
	}
	file := filepath.Base(stack.PklPath)
	if filename := r.FormValue("active_file"); filename != "" {
		if _, err := h.editorReadFile(id, filename); err != nil {
			h.renderAlert(w, "error", err.Error())
			return
		}
		file = filename
	}
	if err := h.validateCopy(r.Context(), stack, file, &content[0], release); err != nil {
		h.renderValidationFailure(w, err, filepath.Base(file))
		return
	}
	edited := r.FormValue("active_file")
	h.renderValid(r.Context(), w, id, cmp.Or(edited, filepath.Base(stack.PklPath)), content[0])
}

// renderValid says that the stack's files have no problems, and names the
// variables they read that are not set. edited, when named, holds content in
// place of the saved file.
func (h *editorPages) renderValid(ctx context.Context, w http.ResponseWriter, stack store.StackID, edited, content string) {
	said := "No problems"
	files, folder, _ := h.Deploys.RepositoryModules(ctx, stack, h.editorReadFile)
	set, setErr := h.Agent.Dill().Variables.Effective(stack)
	// A name that a person is not shown counts as not set, and tells nothing.
	visible := h.visibleVariable(ctx, stack)
	maps.DeleteFunc(set, func(name, _ string) bool { return !visible(strings.TrimPrefix(name, pkl.VariablePrefix)) })
	if files != nil && setErr == nil {
		if edited != "" {
			files[path.Join(folder, edited)] = content
		}
		var unset []string
		for _, v := range offeredVariables(files, func(name string) bool {
			_, ok := set[pkl.VariablePrefix+name]
			return ok
		}) {
			if v.HasDefault {
				v.Name += " (default " + cmp.Or(v.Default, "empty") + ")"
			}
			unset = append(unset, v.Name)
		}
		if len(unset) > 0 {
			said += ". Variables read and not set: " + strings.Join(unset, ", ") + "."
		}
	}
	h.renderAlert(w, "success", said)
}

// stackValidateSaved checks what is saved, and reads nothing the request
// carries: it is the check of those who may not send text to be evaluated.
func (h *editorPages) stackValidateSaved(w http.ResponseWriter, r *http.Request) {
	id, ok := h.alertStackAt(w, r)
	if !ok {
		return
	}
	release, admitted := h.readStack(w, r, id)
	if !admitted {
		return
	}
	defer release()
	stack, err := h.Stacks.Get(id)
	if err != nil {
		h.renderAlert(w, "error", "Stack not found")
		return
	}
	h.validateSaved(w, r, stack, release)
}

func (h *editorPages) validateSaved(w http.ResponseWriter, r *http.Request, stack *store.Stack, release func()) {
	if err := h.validateCopy(r.Context(), stack, "", nil, release); err != nil {
		h.renderValidationFailure(w, err, "")
		return
	}
	h.renderValid(r.Context(), w, stack.ID, "", "")
}

// validateCopy checks a private copy of the stack's folder, releasing the
// stack's lock once it is made: what is saved, or text typed for file.
func (h *editorPages) validateCopy(ctx context.Context, stack *store.Stack, file string, text *string, release func()) error {
	var copied *dill.Copy
	var err error
	if text == nil {
		copied, err = h.Agent.Dill().Copy(ctx, stack.PklPath)
	} else {
		copied, err = h.repositories.draftCopy(ctx, stack, file)
	}
	release()
	if err != nil {
		return err
	}
	defer copied.Close()
	// Typed text could read any variable and say its value.
	if text != nil {
		h.keepVisible(ctx, stack.ID, copied)
	}
	return copied.Validate(ctx, text)
}

// keepVisible leaves a check of typed text only the variables its person is shown.
func (h *Handler) keepVisible(ctx context.Context, id store.StackID, copied *dill.Copy) {
	if !mayOfContext(ctx).CanOwn() {
		visible := h.visibleVariable(ctx, id)
		copied.KeepVariables(func(name string) bool { return visible(strings.TrimPrefix(name, pkl.VariablePrefix)) })
	}
}

// foundProblem is one thing Dill said is wrong. File is empty for the file in
// the editor, and Line is 0 where Dill named no place.
type foundProblem struct {
	File    string
	Line    int
	Message string
}

// renderValidationFailure shows the first problem, which opens to the rest and
// to Dill's own output. editorFile is the file open in the editor, which takes
// the problems into its own list.
func (h *editorPages) renderValidationFailure(w http.ResponseWriter, err error, editorFile string) {
	if _, held := hostdeploy.HeldReason(err); held != "" {
		h.renderAlert(w, "warning", "Not checked: "+held+".")
		return
	}
	output := err.Error()
	var problems []foundProblem
	if ev, ok := errors.AsType[*dill.EvaluatorError](err); ok {
		for _, d := range ev.Diagnostics {
			p := foundProblem{File: d.File, Line: d.Line, Message: d.Message}
			if d.File == editorFile {
				p.File = ""
			}
			problems = append(problems, p)
		}
	}
	if len(problems) == 0 {
		audit.Failed(w)
		problems = []foundProblem{{Message: firstLine(output)}}
	}
	h.render(w, "validation-failed", map[string]any{"Problems": problems, "Output": output})
}

// firstLine is the first line of Dill's report that says something.
func firstLine(report string) string {
	for line := range strings.Lines(report) {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "––") && !strings.HasSuffix(line, "failed:") {
			return line
		}
	}
	return "Dill did not accept the file."
}

func (h *editorPages) stackFmt(w http.ResponseWriter, r *http.Request) {
	id, ok := h.stackAt(w, r)
	if !ok {
		return
	}
	unlock, admitted := h.readStack(w, r, id)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.Stacks.Get(id)
	if err != nil {
		http.Error(w, "Stack not found", http.StatusNotFound)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form data", http.StatusBadRequest)
		return
	}
	activeFile := r.FormValue("active_file")
	if store.IsNestedModule(activeFile) {
		http.Error(w, "Nested module formatting is unsupported; save the module, then validate the saved entrypoint", http.StatusUnprocessableEntity)
		return
	}
	if activeFile != "" && !store.IsPklFile(path.Base(activeFile)) {
		http.Error(w, "Only Pkl files are formatted", http.StatusUnprocessableEntity)
		return
	}
	content := r.FormValue("pkl_content")

	if activeFile != "" {
		if _, err := h.editorReadFile(id, activeFile); err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
	}

	formatted, err := h.Agent.Dill().Fmt(r.Context(), stack.PklPath, content)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprint(w, formatted)
}

func (h *editorPages) stackFileCreate(w http.ResponseWriter, r *http.Request) {
	id, ok := h.alertStackAt(w, r)
	if !ok {
		return
	}
	unlock, admitted := h.admitStack(w, r, id)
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
	if h.repositories.pendingEdit(w, r, "/stacks/"+addressed(r)+"/edit?file="+url.QueryEscape(filename), func(st *store.Stack, by string) error {
		// What the change holds, or the checkout does and the stack deploys.
		if _, err := h.editorReadFile(id, filename); err == nil {
			change, _, _ := h.repositories.pending(st)
			if _, typed := change.Files[filename]; typed || h.shippedFile(r.Context(), id, filename) {
				return fmt.Errorf("%s is already a file of the stack", filename)
			}
		}
		return h.Repos.WriteFile(r.Context(), st, filename, "", by)
	}) {
		return
	}
	made, ok := h.saving(w, r, id)
	if !ok {
		return
	}
	defer made()
	if err := h.Stacks.WriteFile(id, filename, ""); err != nil {
		h.renderAlert(w, "error", err.Error())
		return
	}
	// Redirect to editor with the new file active.
	w.Header().Set("HX-Redirect", stackHref(addressed(r))+"/edit?file="+url.QueryEscape(filename))
	w.WriteHeader(http.StatusOK)
}

func (h *editorPages) stackFileUpdate(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	id, ok := h.alertStackAt(w, r)
	if !ok {
		return
	}
	unlock, admitted := h.admitStack(w, r, id)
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
	if h.refuseStaleSave(w, r, id, name, filename, content) {
		return
	}
	made, ok := h.saving(w, r, id)
	if !ok {
		return
	}
	defer made()
	if err := h.Git.SaveFile(r.Context(), h.Stacks, id, filename, content); err != nil {
		h.renderAlert(w, "error", err.Error())
		return
	}
	h.renderAlert(w, "success", "Saved")
}

func (h *editorPages) stackFileDelete(w http.ResponseWriter, r *http.Request) {
	id, ok := h.alertStackAt(w, r)
	if !ok {
		return
	}
	unlock, admitted := h.admitStack(w, r, id)
	if !admitted {
		return
	}
	defer unlock()
	filename := routeFilename(r)
	if h.repositories.pendingEdit(w, r, "/stacks/"+addressed(r)+"/edit", func(st *store.Stack, by string) error {
		return h.Repos.DeleteFile(r.Context(), st, filename, by)
	}) {
		return
	}
	made, ok := h.saving(w, r, id)
	if !ok {
		return
	}
	defer made()
	if err := h.Git.RemoveFile(r.Context(), h.Stacks, id, filename); err != nil {
		h.renderAlert(w, "error", err.Error())
		return
	}
	w.Header().Set("HX-Redirect", stackHref(addressed(r))+"/edit")
	w.WriteHeader(http.StatusOK)
}

// stackFileUpload keeps an uploaded file, of any bytes, in a workspace stack: a
// new file under the name given or the one it came with, or the bytes of a file
// that is already kept.
func (h *editorPages) stackFileUpload(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	id, ok := h.alertStackAt(w, r)
	if !ok {
		return
	}
	unlock, admitted := h.admitStack(w, r, id)
	if !admitted {
		return
	}
	defer unlock()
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
	made, ok := h.saving(w, r, id)
	if !ok {
		return
	}
	defer made()
	if err := h.Stacks.WriteFileBytes(id, filename, data); err != nil {
		h.renderAlert(w, "error", err.Error())
		return
	}
	audit.NoteObject(r.Context(), name+"/"+filename)
	w.Header().Set("HX-Redirect", stackHref(addressed(r))+"/edit?file="+url.QueryEscape(filename))
	w.WriteHeader(http.StatusOK)
}

// shippedFile reports whether filename is a file the stack deploys. A workspace
// stack's store already says so; a Git stack's checkout also holds what a
// container wrote through a bind, which is neither read nor downloaded.
func (h *editorPages) shippedFile(ctx context.Context, id store.StackID, filename string) bool {
	stack, err := h.Stacks.Get(id)
	if err != nil {
		return false
	}
	if stack.Git == nil {
		return true
	}
	repo, err := h.Stacks.RepoDir(id)
	if err != nil {
		return false
	}
	own, _ := h.Stacks.GitSourceFiles(id)
	return h.Git.Shipped(ctx, repo, stack.Git.Folder, own, filename)
}

// stackFileDownload sends a kept file as the bytes it holds, never as a page.
func (h *editorPages) stackFileDownload(w http.ResponseWriter, r *http.Request) {
	id, ok := h.stackAt(w, r)
	if !ok {
		return
	}
	unlock, admitted := h.readStack(w, r, id)
	if !admitted {
		return
	}
	defer unlock()
	filename := r.URL.Query().Get("file")
	if !h.shippedFile(r.Context(), id, filename) {
		http.Error(w, "File unavailable", http.StatusNotFound)
		return
	}
	var data []byte
	var err error
	if h.isGitStack(id) {
		data, err = h.Stacks.ReadGitFile(id, filename)
	} else {
		data, err = h.Stacks.ReadFileBytes(id, filename)
	}
	if err != nil {
		http.Error(w, "File unavailable", http.StatusNotFound)
		return
	}
	httpx.ServeAttachment(w, path.Base(filename), data)
}

func (h *editorPages) stackSetEntrypoint(w http.ResponseWriter, r *http.Request) {
	id, ok := h.alertStackAt(w, r)
	if !ok {
		return
	}
	unlock, admitted := h.admitStack(w, r, id)
	if !admitted {
		return
	}
	defer unlock()
	if err := r.ParseForm(); err != nil {
		h.renderAlert(w, "error", "Invalid form data")
		return
	}
	filename := r.FormValue("filename")
	made, ok := h.saving(w, r, id)
	if !ok {
		return
	}
	defer made()
	if err := h.Stacks.SetEntrypoint(id, filename); err != nil {
		h.renderAlert(w, "error", err.Error())
		return
	}
	h.renderAlert(w, "success", "Entrypoint set to "+filename)
}

// stackGitPull pulls from origin and shows the result.
func (h *editorPages) stackGitPull(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	id, ok := h.alertStackAt(w, r)
	if !ok {
		return
	}
	unlock, admitted := h.admitStack(w, r, id)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.Stacks.Get(id)
	if err != nil || stack.Git == nil {
		h.renderAlert(w, "error", "Stack not found or not git-backed")
		return
	}
	repoDir, err := h.Stacks.RepoDir(id)
	if err != nil {
		h.renderAlert(w, "error", "Repository directory unavailable")
		return
	}
	ctx, cancel := httpx.Detached(r.Context(), h.DeployTimeout)
	defer cancel()
	if err := h.repositories.fetchRepository(r.Context(), stack); err != nil {
		h.renderAlert(w, "error", "The repository could not be fetched: "+store.RedactURLs(err.Error()))
		return
	}
	changed, commit, err := gitpkg.PullAndRecord(gitpkg.KeepEdits(ctx), h.Git, h.Stacks, id, repoDir, stack.Git)
	if errors.Is(err, gitpkg.ErrDiverged) || errors.Is(err, gitpkg.ErrBranchChanged) || errors.Is(err, gitpkg.ErrEditsOverlap) {
		h.render(w, "git-remote-offer", map[string]any{"Stack": name, "Ref": addressed(r), "Message": "Git pull: " + err.Error() + "."})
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
func (h *editorPages) stackGitUpdateSource(w http.ResponseWriter, r *http.Request) {
	id, ok := h.alertStackAt(w, r)
	if !ok {
		return
	}
	unlock, admitted := h.admitStack(w, r, id)
	if !admitted {
		return
	}
	defer unlock()
	if err := r.ParseForm(); err != nil {
		h.renderAlert(w, "error", "Invalid form data")
		return
	}
	stack, err := h.Stacks.Get(id)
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
		made, ok := h.changing(w, r, id)
		if !ok {
			return
		}
		defer made()
	}
	if err := h.Stacks.UpdateGitSource(id, &src); err != nil {
		h.renderAlert(w, "error", err.Error())
		return
	}
	h.renderAlert(w, "success", "Git settings saved")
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
