package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/engine"
	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/legacybroker"
	"github.com/umayr/brine/internal/localattempts"
	"github.com/umayr/brine/internal/pkl"
	"github.com/umayr/brine/internal/planstate"
	"github.com/umayr/brine/internal/store"
)

type stackHandler struct {
	agent             agent.Agent
	store             store.StackStore
	git               *gitpkg.Runner
	runtimeEngine     string
	deployTimeout     time.Duration
	observeSourceSave SourceSaveObserver
	localAttempts     *localattempts.Store
	sourceRevision    func(context.Context, *store.Stack) string
	hosts             HostStacks
	// localDeploys sends a local stack's up, stop, down and plan through hosts.
	localDeploys bool
	hostReads    *pairedHosts
}

func (h *stackHandler) beginSourceSave(r *http.Request) (func(http.ResponseWriter, string), func()) {
	if h.observeSourceSave == nil {
		return func(http.ResponseWriter, string) {}, func() {}
	}
	report, release := h.observeSourceSave(r)
	return func(w http.ResponseWriter, name string) {
		if status := report(name); status != "" {
			w.Header().Set(store.SourceCheckpointHeader, string(status))
		}
	}, release
}

// privateResponse keeps stack action results out of caches and content sniffing.
func privateResponse(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
}

type stackResponse struct {
	*store.Stack
	PklContent *string `json:"pkl_content,omitempty"` // a successful read can return an empty file
}

// stackReadMetadata reports the effective entrypoint without changing stored metadata.
func stackReadMetadata(stack *store.Stack) *store.Stack {
	if stack == nil || (stack.Entrypoint != "" && stack.SourceHistory == nil && stack.EventHead == "") {
		return stack
	}
	metadata := *stack
	metadata.EventHead = ""
	metadata.SourceHistory = nil // private reachability information is browser-History-only
	metadata.Entrypoint = stack.EffectiveEntrypoint()
	return &metadata
}

func (h *stackHandler) list(w http.ResponseWriter, r *http.Request) {
	stacks, err := h.store.List()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Stack list unavailable; check local stack storage")
		return
	}
	metadata := slices.Clone(stacks)
	for i, stack := range stacks {
		metadata[i] = stackReadMetadata(stack)
	}
	writeJSON(w, http.StatusOK, metadata)
}

func writeStackLookupError(w http.ResponseWriter, name string, err error) {
	if errors.Is(err, store.ErrStackNotFound) || store.ValidateStackName(name) != nil {
		writeError(w, http.StatusNotFound, "stack not found")
		return
	}
	writeError(w, http.StatusInternalServerError, "stack metadata unavailable; check local stack storage")
}

func (h *stackHandler) get(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.store.Get(name)
	if err != nil {
		writeStackLookupError(w, name, err)
		return
	}
	pkl, err := h.store.ReadPkl(name)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "unable to read stack configuration")
		return
	}
	writeJSON(w, http.StatusOK, stackResponse{Stack: stackReadMetadata(stack), PklContent: &pkl})
}

type createRequest struct {
	Name       string `json:"name"`
	PklContent string `json:"pkl_content"`
}

func (h *stackHandler) create(w http.ResponseWriter, r *http.Request) {
	var req createRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Name == "" || req.PklContent == "" {
		writeError(w, http.StatusBadRequest, "name and pkl_content are required")
		return
	}
	unlock, admitted := h.admitStack(w, r, req.Name)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.store.Create(req.Name, pkl.WithStackName(req.PklContent, req.Name))
	if err != nil {
		status := http.StatusBadRequest
		if strings.Contains(err.Error(), "already exists") {
			status = http.StatusConflict
		}
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, stackReadMetadata(stack))
}

type updateRequest struct {
	PklContent string `json:"pkl_content"`
}

func (h *stackHandler) update(w http.ResponseWriter, r *http.Request) {
	checkpoint, release := h.beginSourceSave(r)
	defer release()
	name := chi.URLParam(r, "name")
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	var req updateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	stack, err := h.store.Update(name, req.PklContent)
	if err != nil {
		switch {
		case errors.Is(err, os.ErrNotExist):
			writeError(w, http.StatusNotFound, "stack not found")
		case errors.Is(err, store.ErrReadOnly):
			writeError(w, http.StatusForbidden, "stack is read-only")
		default:
			writeError(w, http.StatusInternalServerError, "unable to update stack")
		}
		return
	}
	checkpoint(w, name)
	writeJSON(w, http.StatusOK, stackReadMetadata(stack))
}

const maxStackActionOptionsBytes = 4096

// decodeStackActionOption accepts an omitted body, an empty object, or an
// object with exactly one canonical option of the expected scalar type.
// Unknown or repeated keys must not silently fall back to default options.
func decodeStackActionOption[T bool | string](w http.ResponseWriter, r *http.Request, option string, limit int64) (T, bool) {
	var zero, result T
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil || !utf8.Valid(body) {
		return zero, false
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	tok, err := dec.Token()
	if err == io.EOF {
		return zero, true
	}
	if err != nil || tok != json.Delim('{') {
		return zero, false
	}

	tok, err = dec.Token()
	if key, ok := tok.(string); err == nil && ok && key == option {
		value, valueErr := dec.Token()
		optionValue, ok := value.(T)
		if valueErr != nil || !ok {
			return zero, false
		}
		result = optionValue
		tok, err = dec.Token()
	}
	if err != nil || tok != json.Delim('}') {
		return zero, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return zero, false
	}
	return result, true
}

func (h *stackHandler) delete(w http.ResponseWriter, r *http.Request) {
	opts, ok := decodeDeleteOptions(w, r)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	name := chi.URLParam(r, "name")
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.store.Get(name)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}

	if refuseHostStack(w, stack) {
		return
	}
	// A stack the retired broker protects leaves through its review on the
	// Variables tab, never by deleting its record: that would leave the broker's
	// containers running and an orphaned protected name.
	// The broker's gate is the only legacy gate that answers ErrUnavailable.
	if run := h.agent.Dill(); run != nil && run.BeforeLegacyAction != nil {
		if err := run.BeforeLegacyAction(r.Context(), stack.PklPath); errors.Is(err, legacybroker.ErrUnavailable) {
			writeJSON(w, http.StatusConflict, map[string]string{
				"error": "This stack is protected by the retired secret broker, or its protection state could not be read. Migrate or remove it from the Variables tab. Nothing was deleted.",
				"code":  "broker_stack",
			})
			return
		}
	}
	byLabels := false
	if opts.RemoveContainers && h.localDeploys && h.hosts != nil {
		// Through Brine's own agent, as the stack's down. The typed name lets it
		// run by labels when the project cannot be used; it is checked again
		// before anything is sent.
		ctx, cancel := httpx.Detached(r.Context(), h.deployTimeout)
		defer cancel()
		run := h.hosts.Remove(r.WithContext(ctx), stack.Name, auth.Identity(r), opts.Confirm)
		// Each answer is a fixed sentence with no Dill output, coded so the page
		// can show it.
		notDeleted := func(status int, msg string) {
			writeJSON(w, status, map[string]string{"error": msg, "code": "not_deleted"})
		}
		switch {
		case run.Refused != "":
			msg := fmt.Sprintf("The containers were not removed (%s). Nothing was sent and the stack was not deleted.", run.Refused)
			if opts.Confirm == "" && (run.Refused == "source_unavailable" || run.Refused == "project_does_not_evaluate") {
				msg += " Delete it from the stack page, which asks for its name, to remove its containers by their labels."
			}
			notDeleted(hostRefusalStatus(run.Refused), msg)
			return
		case run.Outcome == "unknown":
			notDeleted(http.StatusBadGateway, "The containers' removal could not be confirmed, so the stack was not deleted. Open its History before retrying.")
			return
		case run.Outcome != "success":
			notDeleted(http.StatusBadGateway, "The containers' removal failed, so the stack was not deleted. Open its History for the reason.")
			return
		}
		byLabels = run.ByLabels
	} else if opts.RemoveContainers {
		ctx, cancel := httpx.Detached(r.Context(), h.deployTimeout)
		defer cancel()
		var out diagnosticOutput
		if err := h.agent.Dill().Down(ctx, stack.PklPath, &out); err != nil {
			msg := strings.TrimSpace(out.String())
			if msg == "" {
				msg = err.Error()
			} else {
				msg = err.Error() + "\n" + msg
			}
			writeError(w, http.StatusBadGateway, "stop/remove containers: "+msg)
			return
		}
	}

	if err := h.store.Delete(name); err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	if byLabels {
		writeJSON(w, http.StatusOK, map[string]string{"deleted": name, "containers": "stopped by labels, recipe unreadable"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// deleteOptions is a delete's optional body. Confirm is the stack name the
// person typed, which a removal of its containers by labels needs.
type deleteOptions struct {
	RemoveContainers bool   `json:"remove_containers"`
	Confirm          string `json:"confirm"`
}

// decodeDeleteOptions reads a delete's body as strictly as the other actions'
// options: an empty body, or one object with each of these keys at most once,
// spelled exactly, with a value of its own type.
func decodeDeleteOptions(w http.ResponseWriter, r *http.Request) (deleteOptions, bool) {
	var opts, none deleteOptions
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxStackActionOptionsBytes))
	if err != nil || !utf8.Valid(body) {
		return none, false
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	tok, err := dec.Token()
	if err == io.EOF {
		return opts, true
	}
	if err != nil || tok != json.Delim('{') {
		return none, false
	}
	seen := map[string]bool{}
	for dec.More() {
		tok, err := dec.Token()
		key, ok := tok.(string)
		if err != nil || !ok || seen[key] {
			return none, false
		}
		seen[key] = true
		value, err := dec.Token()
		if err != nil {
			return none, false
		}
		switch key {
		case "remove_containers":
			if opts.RemoveContainers, ok = value.(bool); !ok {
				return none, false
			}
		case "confirm":
			if opts.Confirm, ok = value.(string); !ok {
				return none, false
			}
		default:
			return none, false
		}
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return none, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return none, false
	}
	return opts, true
}

// lifecycle centralizes the shared authorization, locking, history, and streaming
// steps while keeping action-specific engine checks explicit at the call sites.
func (h *stackHandler) lifecycle(w http.ResponseWriter, r *http.Request, action string, checkEngine bool, run func(context.Context, string, io.Writer) error) {
	privateResponse(w)
	name := chi.URLParam(r, "name")
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.store.Get(name)
	if err != nil {
		writeStackLookupError(w, name, err)
		return
	}
	if h.hostLifecycle(w, r, stack, action) {
		return
	}
	checkedTag := ""
	if observed := r.Header.Get(planstate.Header); action == "up" && observed != "" {
		now, e := planstate.Tag(stack, h.agent.Dill())
		if e != nil || now != observed {
			w.Header().Set("X-Brine-Plan-Stale", "true")
			writeError(w, http.StatusPreconditionFailed, "Inputs changed or unavailable. Plan again; deployment was not started.")
			return
		}
		checkedTag = now
	}
	if checkEngine && !h.ensureRuntimeEngine(w, stack) {
		return
	}
	ctx, cancel := httpx.Detached(r.Context(), h.deployTimeout)
	defer cancel()
	ctx, attempt, err := h.observeLocalAttempt(ctx, r, stack, action, checkedTag)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "Local attempt evidence unavailable; no operation started")
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if action == "up" {
		w.Header().Set("X-Content-Type-Options", "nosniff")
	}
	fw, observerErr := newOutputObserver(w)
	if observerErr != nil {
		writeError(w, http.StatusServiceUnavailable, observerErr.Error())
		return
	}
	defer fw.Finish()
	w.WriteHeader(http.StatusOK)
	result := run(ctx, stack.PklPath, fw)
	attempt.writeWarning(fw)
	writeActionStatus(fw, action, result)
}

func (h *stackHandler) up(w http.ResponseWriter, r *http.Request) {
	h.lifecycle(w, r, "up", true, func(ctx context.Context, path string, out io.Writer) error {
		return h.agent.Dill().Up(ctx, path, out)
	})
}

func (h *stackHandler) down(w http.ResponseWriter, r *http.Request) {
	h.lifecycle(w, r, "down", false, func(ctx context.Context, path string, out io.Writer) error {
		return h.agent.Dill().Down(ctx, path, out)
	})
}

func (h *stackHandler) stop(w http.ResponseWriter, r *http.Request) {
	h.lifecycle(w, r, "stop", false, func(ctx context.Context, path string, out io.Writer) error {
		return h.agent.Dill().Stop(ctx, path, out)
	})
}

func (h *stackHandler) start(w http.ResponseWriter, r *http.Request) {
	h.lifecycle(w, r, "start", true, func(ctx context.Context, path string, out io.Writer) error {
		return h.agent.Dill().Start(ctx, path, out)
	})
}

func (h *stackHandler) restart(w http.ResponseWriter, r *http.Request) {
	h.lifecycle(w, r, "restart", true, func(ctx context.Context, path string, out io.Writer) error {
		return h.agent.Dill().Restart(ctx, path, out)
	})
}

func (h *stackHandler) teardown(w http.ResponseWriter, r *http.Request) {
	privateResponse(w)
	confirmation, ok := decodeStackActionOption[string](w, r, "confirm", maxStackActionOptionsBytes)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	name := chi.URLParam(r, "name")
	if name == "" || confirmation != name {
		writeError(w, http.StatusConflict, "Teardown requires exact stack-name confirmation; no operation started")
		return
	}
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.store.Get(name)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	if h.hostTeardown(w, r, stack, confirmation) {
		return
	}
	if _, err := h.store.ReadPkl(stack.Name); err != nil {
		writeError(w, http.StatusUnprocessableEntity, "teardown requires a safe recipe; stop and down remain available")
		return
	}
	if !h.ensureRuntimeEngine(w, stack) {
		return
	}
	ctx, cancel := httpx.Detached(r.Context(), h.deployTimeout)
	defer cancel()
	ctx, attempt, err := h.observeLocalAttempt(ctx, r, stack, "teardown", "")
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "Local attempt evidence unavailable; no operation started")
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fw, observerErr := newOutputObserver(w)
	if observerErr != nil {
		writeError(w, http.StatusServiceUnavailable, observerErr.Error())
		return
	}
	defer fw.Finish()
	w.WriteHeader(http.StatusOK)
	result := h.agent.Dill().Teardown(ctx, stack.PklPath, fw)
	attempt.writeWarning(fw)
	writeActionStatus(fw, "teardown", result)
}

func (h *stackHandler) plan(w http.ResponseWriter, r *http.Request) {
	privateResponse(w)
	name := chi.URLParam(r, "name")
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.store.Get(name)
	if err != nil {
		writeStackLookupError(w, name, err)
		return
	}
	if h.hostPlan(w, r, stack) {
		return
	}
	if !h.ensureRuntimeEngine(w, stack) {
		return
	}
	result, err := h.agent.Dill().Plan(r.Context(), stack.PklPath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (h *stackHandler) validate(w http.ResponseWriter, r *http.Request) {
	privateResponse(w)
	name := chi.URLParam(r, "name")
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.store.Get(name)
	if err != nil {
		writeStackLookupError(w, name, err)
		return
	}
	if err := h.agent.Dill().Validate(r.Context(), stack.PklPath); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"valid": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"valid": true})
}

func (h *stackHandler) containers(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	if h.store != nil {
		stack, err := h.store.Get(name)
		switch {
		case err == nil:
			// A local stack's containers are on this machine, whichever path deploys it.
			if stack.Host != "" {
				h.hostContainers(w, r, name, stack.Host)
				return
			}
		case !errors.Is(err, store.ErrStackNotFound):
			// Unreadable metadata must not fall back to this machine's engine for
			// what may be a host stack.
			writeStackLookupError(w, name, err)
			return
		}
	}
	all, err := h.agent.Engine().ListContainers(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Stack container inventory unavailable; check the local container engine and retry")
		return
	}
	filtered := []engine.ContainerInfo{}
	for _, c := range all {
		if c.Stack == name {
			filtered = append(filtered, c)
		}
	}
	writeJSON(w, http.StatusOK, filtered)
}

// --- Stack file management ---

func (h *stackHandler) listFiles(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	files, err := h.store.Files(name)
	if err != nil {
		writeError(w, http.StatusNotFound, "Stack file list unavailable; check the stack name and local workspace storage")
		return
	}
	writeJSON(w, http.StatusOK, files)
}

func (h *stackHandler) getFile(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	filename := chi.URLParam(r, "filename")
	content, err := h.store.ReadFile(name, filename)
	if err != nil {
		writeError(w, http.StatusNotFound, "Stack file unavailable; check the file name and local workspace storage")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"filename": filename, "content": content})
}

func (h *stackHandler) writeFile(w http.ResponseWriter, r *http.Request) {
	checkpoint, release := h.beginSourceSave(r)
	defer release()
	name := chi.URLParam(r, "name")
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	filename := chi.URLParam(r, "filename")
	var body struct {
		Content string `json:"content"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if err := h.store.WriteFile(name, filename, body.Content); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	checkpoint(w, name)
	w.WriteHeader(http.StatusNoContent)
}

func (h *stackHandler) deleteFile(w http.ResponseWriter, r *http.Request) {
	checkpoint, release := h.beginSourceSave(r)
	defer release()
	name := chi.URLParam(r, "name")
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	filename := chi.URLParam(r, "filename")
	if err := h.store.DeleteFile(name, filename); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	checkpoint(w, name)
	w.WriteHeader(http.StatusNoContent)
}

func (h *stackHandler) setEntrypoint(w http.ResponseWriter, r *http.Request) {
	checkpoint, release := h.beginSourceSave(r)
	defer release()
	name := chi.URLParam(r, "name")
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	var body struct {
		Filename string `json:"filename"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if err := h.store.SetEntrypoint(name, body.Filename); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	checkpoint(w, name)
	w.WriteHeader(http.StatusNoContent)
}

// --- Git operations ---

// createFromGit clones a remote repo and registers the stack.
func (h *stackHandler) createFromGit(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name       string          `json:"name"`
		Git        store.GitSource `json:"git"`
		Entrypoint string          `json:"entrypoint"` // filename within folder, default compose.pkl
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if req.Name == "" || req.Git.URL == "" {
		writeError(w, http.StatusBadRequest, "name and git.url are required")
		return
	}
	if req.Git.Branch == "" {
		req.Git.Branch = "main"
	}

	ctx, cancel := gitpkg.CreateContext(r.Context(), h.deployTimeout)
	defer cancel()
	if h.agent != nil && h.agent.Dill() != nil {
		unlock, err := h.agent.Dill().LockStackContext(ctx, req.Name)
		if err != nil {
			writeError(w, http.StatusBadGateway, "Git stack creation failed; check the stack name before retrying")
			return
		}
		defer unlock()
	}
	stack, err := gitpkg.CreateStack(ctx, h.store, h.git, req.Name, &req.Git, req.Entrypoint)
	if err != nil {
		writeError(w, http.StatusBadGateway, gitpkg.CreateFailure(err))
		return
	}
	writeJSON(w, http.StatusCreated, stackReadMetadata(stack))
}

// gitInfo returns the git source configuration and sync status.
func (h *stackHandler) gitInfo(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.store.Get(name)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	if stack.Git == nil {
		writeError(w, http.StatusBadRequest, "stack is not git-backed")
		return
	}
	writeJSON(w, http.StatusOK, stack.Git)
}

// gitPull fetches and merges from origin.
func (h *stackHandler) gitPull(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.store.Get(name)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	if stack.Git == nil {
		writeError(w, http.StatusBadRequest, "stack is not git-backed")
		return
	}
	repoDir, err := h.store.RepoDir(name)
	if err != nil {
		writeError(w, http.StatusBadRequest, "repository directory unavailable")
		return
	}
	ctx, cancel := httpx.Detached(r.Context(), h.deployTimeout)
	defer cancel()
	changed, commit, err := gitpkg.PullAndRecord(ctx, h.git, h.store, name, repoDir)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"changed": changed, "commit": commit})
}

const maxGitPushOptionsBytes = 64 * 1024

// gitPush commits local changes and pushes to origin. Streams output.
func (h *stackHandler) gitPush(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.store.Get(name)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	if stack.Git == nil {
		writeError(w, http.StatusBadRequest, "stack is not git-backed")
		return
	}
	if stack.Git.ReadOnly {
		writeError(w, http.StatusForbidden, "stack is read-only")
		return
	}
	message, ok := decodeStackActionOption[string](w, r, "message", maxGitPushOptionsBytes)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if message == "" {
		message = "chore: update stack via brine"
	}

	repoDir, err := h.store.RepoDir(name)
	if err != nil {
		writeError(w, http.StatusBadRequest, "repository directory unavailable")
		return
	}
	ctx, cancel := httpx.Detached(r.Context(), h.deployTimeout)
	defer cancel()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	fw, observerErr := newOutputObserver(w)
	if observerErr != nil {
		writeError(w, http.StatusServiceUnavailable, observerErr.Error())
		return
	}
	defer fw.Finish()
	w.WriteHeader(http.StatusOK)
	if err := h.git.Push(ctx, repoDir, message, fw); err != nil {
		writeActionStatus(fw, "git push", err)
		return
	}
	writeActionStatus(fw, "git push", nil)
}

func writeActionStatus(w http.ResponseWriter, action string, err error) {
	// An operation whose outcome or effects Dill could not establish ends with
	// neither terminal marker, so the browser reports it as unknown, not failed.
	var operationErr *dill.OperationError
	if errors.As(err, &operationErr) && errors.Is(err, dill.ErrProcessUnknown) {
		fmt.Fprintf(w, "\n[brine:unknown] %s outcome unknown: %s\n", action, err)
		return
	}
	if err != nil {
		fmt.Fprintf(w, "\n[brine:error] %s failed: %s\n", action, err)
		return
	}
	fmt.Fprintf(w, "\n[brine:done] %s complete\n", action)
}

func (h *stackHandler) engine() string {
	if h.runtimeEngine == "" {
		return "docker"
	}
	return h.runtimeEngine
}

func (h *stackHandler) ensureRuntimeEngine(w http.ResponseWriter, stack *store.Stack) bool {
	content, err := h.store.ReadPkl(stack.Name)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "unable to read stack configuration")
		return false
	}
	declared := pkl.DeclaredEngine(content)
	if declared == "" || declared == h.engine() {
		return true
	}
	writeError(w, http.StatusConflict, fmt.Sprintf("stack declares %s but Brine is running against %s; update config.engine before running lifecycle actions", declared, h.engine()))
	return false
}

// gitUpdateSource updates the git source configuration (branch, folder, auto_deploy, etc.).
func (h *stackHandler) gitUpdateSource(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.store.Get(name)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	if stack.Git == nil {
		writeError(w, http.StatusBadRequest, "stack is not git-backed")
		return
	}
	var patch struct {
		Branch       *string `json:"branch"`
		Folder       *string `json:"folder"`
		ReadOnly     *bool   `json:"read_only"`
		AutoDeploy   *bool   `json:"auto_deploy"`
		PollInterval *string `json:"poll_interval"`
	}
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	src := *stack.Git // copy
	if patch.Branch != nil {
		src.Branch = *patch.Branch
	}
	if patch.Folder != nil {
		src.Folder = *patch.Folder
	}
	if patch.ReadOnly != nil {
		src.ReadOnly = *patch.ReadOnly
	}
	if patch.AutoDeploy != nil {
		src.AutoDeploy = *patch.AutoDeploy
	}
	if patch.PollInterval != nil {
		src.PollInterval = *patch.PollInterval
	}
	if err := h.store.UpdateGitSource(name, &src); err != nil {
		if errors.Is(err, store.ErrHostAutomation) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, &src)
}

// refuseHostStack answers for a stack that deploys to a paired host. This API
// runs operations on this machine, and a host stack is never run here instead.
func refuseHostStack(w http.ResponseWriter, stack *store.Stack) bool {
	if stack.Host == "" {
		return false
	}
	writeError(w, http.StatusConflict, "This stack deploys to a host, which this operation does not reach yet. Nothing was run on this machine.")
	return true
}
