package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/engine"
	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/pkl"
	"github.com/umayr/brine/internal/store"
)

type stackHandler struct {
	agent             agent.Agent
	store             store.StackStore
	git               *gitpkg.Runner
	deployTimeout     time.Duration
	observeSourceSave SourceSaveObserver
	hosts             HostStacks
	// localDeploys sends a local stack's up, stop, down and plan through hosts.
	// localDeploysOff, when set, says why a local stack cannot deploy.
	localDeploys    bool
	localDeploysOff string
	hostReads       *pairedHosts
	// engine is the engine of this machine, which a converted recipe names.
	engine        string
	agents        dill.HostAgents
	onDeleted     func(context.Context, *store.Stack) error
	disk          DiskUsage
	removeSecrets func(context.Context, *store.Stack) error
	// fetch brings a connected repository up to date; nil without any.
	fetch func(context.Context, string) error
}

// fetchRepository fetches the repository a stack was added from, so that a
// person's pull is not left with what the last poll saw.
func (h *stackHandler) fetchRepository(ctx context.Context, stack *store.Stack) error {
	if stack.Git == nil || stack.Git.Repository == "" || h.fetch == nil {
		return nil
	}
	return h.fetch(ctx, stack.Git.Repository)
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

// stackReadMetadata reports the effective entrypoint, and a Git URL without its
// user and password, without changing stored metadata.
func stackReadMetadata(stack *store.Stack) *store.Stack {
	if stack == nil || (stack.Entrypoint != "" && stack.SourceHistory == nil && stack.EventHead == "" && stack.Git == nil) {
		return stack
	}
	metadata := *stack
	metadata.Git = stack.Git.Redacted()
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
	metadata := slices.Clone(stacks)[:0]
	for _, stack := range stacks {
		if auth.MayStack(r.Context(), stack.Name, stack.CreatedAt) {
			metadata = append(metadata, stackReadMetadata(stack))
		}
	}
	// Which stack an unreadable one is, is not known, so a token for chosen
	// stacks is not told of any.
	_, bound := auth.Bounds(r.Context())
	unreadable, ok := h.store.(store.UnreadableStacks)
	if !ok || bound {
		writeJSON(w, http.StatusOK, metadata)
		return
	}
	broken, err := unreadable.Unreadable()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Stack list unavailable; check local stack storage")
		return
	}
	listed := make([]any, 0, len(metadata)+len(broken))
	for _, stack := range metadata {
		listed = append(listed, stack)
	}
	// Nothing else is known of these.
	for _, stack := range broken {
		listed = append(listed, map[string]any{"name": stack.Name, "unreadable": true})
	}
	writeJSON(w, http.StatusOK, listed)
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
	// Compose, when given, is what the stack is converted from: the values of
	// its env files are saved with the stack, and pkl_content may be left out.
	Compose *composeRequest `json:"compose"`
}

func (h *stackHandler) create(w http.ResponseWriter, r *http.Request) {
	var req createRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Compose != nil {
		h.createFromCompose(w, r, req.Name, req.PklContent, *req.Compose)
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
	if err := h.store.RecordChange(stack.Name, auth.By(r.Context())); err != nil {
		writeError(w, http.StatusInternalServerError, "The stack was created, but who made it could not be saved")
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
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if refuseStaleSave(w, r, func() (string, error) { return h.store.ReadPkl(name) }) {
		return
	}
	made, ok := h.changing(w, r, name)
	if !ok {
		return
	}
	defer made()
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
	if errors.Is(err, store.ErrStackUnreadable) {
		h.deleteUnreadable(w, name, opts)
		return
	}
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}

	// Deleting would take the setting with it, and the name could be made again
	// without it.
	if stack.Approval != nil && stack.Approval.Required {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "This stack needs a second person. Turn that off before deleting it. Nothing was deleted.", "code": "not_deleted"})
		return
	}

	if opts.Forget {
		h.forgetStack(w, r, stack, opts)
		return
	}
	if stack.Host != "" {
		h.deleteHostStack(w, r, stack, opts)
		return
	}
	// A stack that is being moved keeps its record, whichever way it is deleted.
	if h.hosts != nil {
		if err := h.hosts.Moving(stack.Name); err != nil {
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error() + ". Nothing was deleted.", "code": "not_deleted"})
			return
		}
	}
	byLabels := false
	switch {
	case opts.RemoveContainers:
		if h.refuseUnreachable(w, stack) {
			return
		}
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
			msg := refusalText("The containers were not removed", run.Refused, run.Words, "Nothing was sent and the stack was not deleted.")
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
	case !opts.KeepContainers:
		release, ok := h.noContainersLeft(w, r, stack)
		if !ok {
			return
		}
		defer release()
	}

	if !h.dropSecretFiles(w, r, stack, opts) {
		return
	}
	if err := h.removeStack(r.Context(), stack); err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	if byLabels {
		writeJSON(w, http.StatusOK, map[string]string{"deleted": name, "containers": "stopped by labels, recipe unreadable"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// deleteUnreadable removes the folder of a stack whose data is missing or
// damaged, after its name was typed. Where it deployed is not known, so nothing
// is sent anywhere.
func (h *stackHandler) deleteUnreadable(w http.ResponseWriter, name string, opts deleteOptions) {
	refuse := func(status int, msg string) {
		writeJSON(w, status, map[string]string{"error": msg + " Nothing was deleted.", "code": "not_deleted"})
	}
	if opts.RemoveSecretFiles {
		refuse(http.StatusBadRequest, "Where this stack deployed is unknown, so nothing is removed from a host.")
		return
	}
	unreadable, ok := h.store.(store.UnreadableStacks)
	switch {
	case !ok:
		refuse(http.StatusInternalServerError, "The stack's data cannot be read.")
	case opts.RemoveContainers || opts.Forget:
		refuse(http.StatusConflict, "The stack's data cannot be read, so only its folder can be deleted.")
	case opts.Confirm != name:
		refuse(http.StatusBadRequest, "The stack's data cannot be read. Type its name exactly to delete it.")
	default:
		if err := unreadable.DeleteUnreadable(name); err != nil {
			refuse(http.StatusInternalServerError, "The stack's folder could not be deleted.")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// deleteHostStack deletes Brine's record of a stack that deploys to a paired
// host. It runs nothing on the host and never a teardown: the stack's volumes,
// files and secrets stay there. It deletes only when the host is connected, a
// fresh read shows none of the stack's containers, and nothing the stack sent is
// unresolved. Anything else is refused and says what is unknown.
func (h *stackHandler) deleteHostStack(w http.ResponseWriter, r *http.Request, stack *store.Stack, opts deleteOptions) {
	if h.hosts == nil || h.hostReads == nil {
		refuseHostStack(w, stack)
		return
	}
	// Each refusal is the page's fixed notice, shown as it is (code not_deleted).
	refuse := func(status int, msg string) {
		writeJSON(w, status, map[string]string{"error": msg, "code": "not_deleted"})
	}
	host, found := h.hostReads.dir.Get(stack.Host)
	if !found {
		refuse(http.StatusConflict, "The stack's host is no longer paired, so whether its containers remain is unknown. Nothing was deleted. The stack page offers Forget this stack.")
		return
	}
	// Held from before the unresolved check until the record is gone, so no
	// request can start in between and leave containers with no record.
	holdCtx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	release, err := h.hosts.Hold(holdCtx, stack.Name)
	if err != nil {
		msg := "A request for this stack on " + host.Name + " is being planned or sent."
		if held, words := hostdeploy.HeldReason(err); held != "" {
			msg = words + "."
		}
		refuse(http.StatusConflict, msg+" Nothing was deleted.")
		return
	}
	defer release()
	unresolved, err := h.hosts.Unresolved(stack.Name)
	if err != nil {
		refuse(http.StatusInternalServerError, "The stack's requests on "+host.Name+" could not be read, so whether it can be deleted is unknown. Nothing was deleted.")
		return
	}
	if unresolved {
		msg := "A request for this stack on " + host.Name + " is not resolved yet. Open its History first. Nothing was deleted."
		if !host.Connected || host.Refused != "" {
			msg += " If the host is gone for good, revoke it on the Hosts page; the stack page then offers Forget this stack."
		}
		refuse(http.StatusConflict, msg)
		return
	}
	if !host.Connected || host.Refused != "" {
		refuse(http.StatusServiceUnavailable, host.Name+" is not connected, so whether its containers for this stack remain is unknown. Nothing was deleted. The stack page offers Forget this stack.")
		return
	}
	rm := &remote{host: host, engine: h.hostReads.open(host.ID)}
	remaining := 0
	if err := h.hostReads.read(r.Context(), func(ctx context.Context) (err error) {
		remaining, err = countContainers(ctx, rm.engine, stack.Name)
		return err
	}); err != nil {
		refuse(http.StatusBadGateway, host.Name+"'s containers could not be read, so whether this stack's containers remain is unknown. Nothing was deleted.")
		return
	}
	if remaining > 0 {
		refuse(http.StatusConflict, fmt.Sprintf("%d of this stack's containers remain on %s. Nothing was deleted. Use Teardown on the stack page to remove them through the host's own review.", remaining, host.Name))
		return
	}
	if !h.dropSecretFiles(w, r, stack, opts) {
		return
	}
	if err := h.removeStack(r.Context(), stack); err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// countContainers counts a stack's containers with the same ownership as its
// container list: the engine's stack and the stack label, never a name.
func countContainers(ctx context.Context, eng interface {
	ListContainers(context.Context) ([]engine.ContainerInfo, error)
}, stack string) (int, error) {
	all, err := eng.ListContainers(ctx)
	count := 0
	for _, c := range all {
		if c.Stack == stack || c.Labels["dill.stack"] == stack {
			count++
		}
	}
	return count, err
}

// noContainersLeft refuses to delete a stack on Brine's own host that may still
// have containers there, which would run on with no stack. If there are none, no
// request for the stack starts until release is called.
func (h *stackHandler) noContainersLeft(w http.ResponseWriter, r *http.Request, stack *store.Stack) (release func(), ok bool) {
	const choice = " Nothing was deleted. Send remove_containers to remove them too, or keep_containers to leave them as they are."
	refuse := func(status int, msg string) (func(), bool) {
		writeJSON(w, status, map[string]string{"error": msg + choice, "code": "not_deleted"})
		return nil, false
	}
	if h.agent == nil || h.agent.Engine() == nil {
		return refuse(http.StatusServiceUnavailable, "There is no engine to ask whether this stack's containers remain.")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	release = func() {}
	if h.hosts != nil {
		var err error
		if release, err = h.hosts.Hold(ctx, stack.Name); err != nil {
			return refuse(http.StatusConflict, "A request for this stack is being planned or sent.")
		}
		unresolved, err := h.hosts.Unresolved(stack.Name)
		if err != nil || unresolved {
			release()
			return refuse(http.StatusConflict, "A request for this stack has no final answer yet, or could not be read.")
		}
	}
	remaining, err := countContainers(ctx, h.agent.Engine(), stack.Name)
	switch {
	case err != nil:
		release()
		return refuse(http.StatusBadGateway, "This machine's containers could not be read, so whether this stack's remain is unknown.")
	case remaining > 0:
		release()
		return refuse(http.StatusConflict, fmt.Sprintf("%d of this stack's containers remain on this machine.", remaining))
	}
	return release, true
}

// forgetStack deletes only Brine's record of a stack whose host cannot answer a
// delete: it is no longer paired, not connected or refused. Nothing is sent to
// any host, and what runs there stays unknown. A request with no final answer
// blocks it while the host is paired, as it may still answer.
func (h *stackHandler) forgetStack(w http.ResponseWriter, r *http.Request, stack *store.Stack, opts deleteOptions) {
	audit.NoteOption(r.Context(), "forget")
	audit.NoteTarget(r.Context(), stack.Host, stack.Name, "")
	refuse := func(status int, msg string) {
		writeJSON(w, status, map[string]string{"error": msg + " Nothing was deleted.", "code": "not_deleted"})
	}
	if stack.Host == "" || h.hosts == nil || h.hostReads == nil {
		refuse(http.StatusConflict, "Only a stack on a paired host that cannot be reached can be forgotten.")
		return
	}
	if opts.RemoveContainers {
		refuse(http.StatusBadRequest, "Forgetting a stack removes no containers.")
		return
	}
	if opts.RemoveSecretFiles {
		refuse(http.StatusBadRequest, "Forgetting a stack removes no files.")
		return
	}
	if opts.Confirm != stack.Name {
		refuse(http.StatusBadRequest, "Type the stack's name exactly to forget it.")
		return
	}
	holdCtx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	release, err := h.hosts.Hold(holdCtx, stack.Name)
	if err != nil {
		msg := "A request for this stack is being planned or sent."
		if held, words := hostdeploy.HeldReason(err); held != "" {
			msg = words + "."
		}
		refuse(http.StatusConflict, msg)
		return
	}
	defer release()
	host, paired := h.hostReads.dir.Get(stack.Host)
	if paired && host.Connected && host.Refused == "" {
		refuse(http.StatusConflict, host.Name+" is connected, so use Delete.")
		return
	}
	unresolved, err := h.hosts.Unresolved(stack.Name)
	if err != nil {
		refuse(http.StatusInternalServerError, "The stack's requests could not be read.")
		return
	}
	if unresolved && paired {
		refuse(http.StatusConflict, "A request for this stack has no final answer and "+host.Name+" is still paired. Revoke the host first if it is gone for good.")
		return
	}
	if err := h.removeStack(r.Context(), stack); err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// deleteOptions is a delete's optional body. Confirm is the stack name the
// person typed, which a removal of its containers by labels needs, as does
// Forget.
type deleteOptions struct {
	RemoveContainers bool `json:"remove_containers"`
	// KeepContainers deletes a stack on Brine's own host whose containers remain
	// there, or may.
	KeepContainers bool   `json:"keep_containers"`
	Confirm        string `json:"confirm"`
	Forget         bool   `json:"forget"`
	// RemoveSecretFiles also removes the files Brine wrote on the host.
	RemoveSecretFiles bool `json:"remove_secret_files"`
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
		case "keep_containers":
			if opts.KeepContainers, ok = value.(bool); !ok {
				return none, false
			}
		case "remove_secret_files":
			if opts.RemoveSecretFiles, ok = value.(bool); !ok {
				return none, false
			}
		case "confirm":
			if opts.Confirm, ok = value.(string); !ok {
				return none, false
			}
		case "forget":
			if opts.Forget, ok = value.(bool); !ok {
				return none, false
			}
		default:
			return none, false
		}
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return none, false
	}
	if _, err := dec.Token(); err != io.EOF || opts.RemoveContainers && opts.KeepContainers {
		return none, false
	}
	return opts, true
}

// lifecycle centralizes the shared authorization, locking, history, and streaming
// steps while keeping action-specific engine checks explicit at the call sites.
// lifecycle answers a lifecycle route: the stack's host plans the action and
// applies it in one call, whether that is a paired host or Brine's own agent.
func (h *stackHandler) lifecycle(w http.ResponseWriter, r *http.Request, action string) {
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
	h.hostLifecycle(w, r, stack, action)
}

// upOptions is up's optional body.
type upOptions struct {
	Rollback        bool
	RemoveSnapshots bool
	TakeOverVolumes []string
}

// decodeUpOptions reads it as strictly as the other actions' options: an empty
// body, or one object with each of these keys at most once, spelled exactly,
// with a value of its own type.
func decodeUpOptions(w http.ResponseWriter, r *http.Request) (opts upOptions, ok bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxStackActionOptionsBytes))
	if err != nil || !utf8.Valid(body) {
		return upOptions{}, false
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	tok, err := dec.Token()
	if err == io.EOF {
		return opts, true
	}
	if err != nil || tok != json.Delim('{') {
		return upOptions{}, false
	}
	seen := map[string]bool{}
	for dec.More() {
		tok, err := dec.Token()
		key, isKey := tok.(string)
		if err != nil || !isKey || seen[key] {
			return upOptions{}, false
		}
		seen[key] = true
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil || string(value) == "null" {
			return upOptions{}, false
		}
		var target any
		switch key {
		case "rollback":
			target = &opts.Rollback
		case "remove_snapshots":
			target = &opts.RemoveSnapshots
		case "take_over_volumes":
			target = &opts.TakeOverVolumes
		default:
			return upOptions{}, false
		}
		if json.Unmarshal(value, target) != nil {
			return upOptions{}, false
		}
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return upOptions{}, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return upOptions{}, false
	}
	return opts, true
}

// confirmTakeOver carries the volumes an owner route's request named to the
// plan it makes. Only these routes call it, after the owner check.
func confirmTakeOver(r *http.Request, volumes []string) *http.Request {
	return r.WithContext(hostdeploy.WithTakeOverVolumes(r.Context(), volumes))
}

// up takes {"rollback": true} to put the previous containers back if the deploy
// fails, and {"remove_snapshots": true} to delete expired snapshots once it has
// succeeded. Without them it does neither, as before.
func (h *stackHandler) up(w http.ResponseWriter, r *http.Request) {
	opts, ok := decodeUpOptions(w, r)
	if !ok {
		privateResponse(w)
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	r = confirmTakeOver(r, opts.TakeOverVolumes)
	if !opts.Rollback && !opts.RemoveSnapshots {
		h.lifecycle(w, r, "up")
		return
	}
	h.withStack(w, r, func(stack *store.Stack) {
		h.hostAnswer(w, r, "up", func(r *http.Request) HostRun {
			return h.hosts.RunUp(r, stack.Name, auth.Identity(r), opts.Rollback, opts.RemoveSnapshots)
		})
	})
}

// recover settles an interrupted update with rollback, keeping the previous or
// the current containers. There is no default. It needs no project.
func (h *stackHandler) recover(w http.ResponseWriter, r *http.Request) {
	choice, ok := decodeStackActionOption[string](w, r, "choice", maxStackActionOptionsBytes)
	if !ok || (choice != hostdeploy.RecoverPrevious && choice != hostdeploy.RecoverCurrent) {
		privateResponse(w)
		writeError(w, http.StatusBadRequest, `choice must be "previous" or "current"`)
		return
	}
	h.withStack(w, r, func(stack *store.Stack) {
		h.hostAnswer(w, r, "recover", func(r *http.Request) HostRun {
			return h.hosts.RunRecover(r, stack.Name, auth.Identity(r), choice)
		})
	})
}

// withStack admits the request on the stack and runs do when its host can be
// reached from here.
func (h *stackHandler) withStack(w http.ResponseWriter, r *http.Request, do func(*store.Stack)) {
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
	if !h.refuseUnreachable(w, stack) {
		do(stack)
	}
}
func (h *stackHandler) down(w http.ResponseWriter, r *http.Request)    { h.lifecycle(w, r, "down") }
func (h *stackHandler) stop(w http.ResponseWriter, r *http.Request)    { h.lifecycle(w, r, "stop") }
func (h *stackHandler) start(w http.ResponseWriter, r *http.Request)   { h.lifecycle(w, r, "start") }
func (h *stackHandler) restart(w http.ResponseWriter, r *http.Request) { h.lifecycle(w, r, "restart") }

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
	h.hostTeardown(w, r, stack, confirmation)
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
	h.hostPlan(w, r, stack)
}

func (h *stackHandler) validate(w http.ResponseWriter, r *http.Request) {
	privateResponse(w)
	name := chi.URLParam(r, "name")
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	// The lock is held to read and copy the files, not while they are evaluated.
	release := sync.OnceFunc(unlock)
	defer release()
	stack, err := h.store.Get(name)
	if err != nil {
		writeStackLookupError(w, name, err)
		return
	}
	copied, err := h.agent.Dill().Copy(stack.PklPath)
	release()
	if held, words := hostdeploy.HeldReason(err); held != "" {
		writeError(w, http.StatusConflict, refusalText("not checked", held, words+".", "Nothing was evaluated."))
		return
	}
	if err == nil {
		defer copied.Close()
		err = copied.Validate(r.Context(), nil)
	}
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"valid": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"valid": true})
}

func (h *stackHandler) containers(w http.ResponseWriter, r *http.Request) {
	if list, _, ok := h.stackContainers(w, r); ok {
		writeJSON(w, http.StatusOK, shown(r, list))
	}
}

// stackContainers reads the containers of the stack in the address from where
// they run: rm is its paired host, or nil for this machine. ok is false when the
// request was answered.
func (h *stackHandler) stackContainers(w http.ResponseWriter, r *http.Request) (list []engine.ContainerInfo, rm *remote, ok bool) {
	name := chi.URLParam(r, "name")
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return nil, nil, false
	}
	defer unlock()
	var all []engine.ContainerInfo
	host := ""
	if h.store != nil {
		stack, err := h.store.Get(name)
		switch {
		case err == nil:
			// A local stack's containers are on this machine, whichever path deploys it.
			host = stack.Host
		case !errors.Is(err, store.ErrStackNotFound):
			// Unreadable metadata must not fall back to this machine's engine for
			// what may be a host stack.
			writeStackLookupError(w, name, err)
			return nil, nil, false
		}
	}
	if host != "" {
		if all, rm, ok = h.hostContainers(w, r, host); !ok {
			return nil, nil, false
		}
	} else {
		var err error
		if all, err = h.agent.Engine().ListContainers(r.Context()); err != nil {
			writeError(w, http.StatusInternalServerError, "Stack container inventory unavailable; check the local container engine and retry")
			return nil, nil, false
		}
	}
	list = []engine.ContainerInfo{}
	for _, c := range all {
		if c.Stack == name {
			c.Service = c.Labels["dill.service"]
			list = append(list, c)
		}
	}
	return list, rm, true
}

// containerLogs streams the logs of one of the stack's own containers, by name
// or ID. Any other container is not found.
func (h *stackHandler) containerLogs(w http.ResponseWriter, r *http.Request) {
	list, rm, ok := h.stackContainers(w, r)
	if !ok {
		return
	}
	ref := chi.URLParam(r, "container")
	at := slices.IndexFunc(list, func(c engine.ContainerInfo) bool { return c.ID == ref || strings.TrimPrefix(c.Name, "/") == ref })
	if at < 0 {
		writeError(w, http.StatusNotFound, "the stack has no such container")
		return
	}
	follow, tail := logOptions(r)
	if rm != nil {
		h.hostReads.containerLogs(w, r, rm, list[at].ID, follow, tail)
		return
	}
	localLogs(w, r, h.agent.Engine(), list[at].ID, follow, tail)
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
	filename := routeFilename(r)
	var content string
	var err error
	if gf, ok := h.store.(store.GitFiles); ok && h.isGitStack(name) {
		var raw []byte
		raw, err = gf.ReadGitFile(name, filename)
		content = string(raw)
	} else {
		content, err = h.store.ReadFile(name, filename)
	}
	if err == nil && !h.shippedFile(r.Context(), name, filename) {
		err = errors.New("not a file the stack deploys")
	}
	if err != nil {
		writeError(w, http.StatusNotFound, "Stack file unavailable; check the file name and local workspace storage")
		return
	}
	// ?raw=1 is the file as the bytes it holds, as a download.
	if r.URL.Query().Get("raw") == "1" {
		httpx.ServeAttachment(w, path.Base(filename), []byte(content))
		return
	}
	// A file that is not text has no content to show: it says so and how big
	// it is, and is fetched with ?raw=1.
	if !store.IsPklFile(path.Base(filename)) && store.IsBinary([]byte(content)) {
		writeJSON(w, http.StatusOK, map[string]any{"filename": filename, "binary": true, "size": len(content)})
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
	filename := routeFilename(r)
	if refuseStaleSave(w, r, func() (string, error) { return h.store.ReadFile(name, filename) }) {
		return
	}
	// A body of application/octet-stream is the file's bytes themselves.
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt == "application/octet-stream" {
		files, ok := h.store.(store.BinaryFiles)
		if !ok {
			writeError(w, http.StatusBadRequest, "This storage cannot keep binary files")
			return
		}
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, store.MaxFileBytes+1))
		if err != nil {
			writeError(w, http.StatusRequestEntityTooLarge, "The file is larger than the stack's files may be")
			return
		}
		made, ok := h.changing(w, r, name)
		if !ok {
			return
		}
		defer made()
		if err := files.WriteFileBytes(name, filename, data); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		checkpoint(w, name)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var body struct {
		Content string `json:"content"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	made, ok := h.changing(w, r, name)
	if !ok {
		return
	}
	defer made()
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
	filename := routeFilename(r)
	made, ok := h.changing(w, r, name)
	if !ok {
		return
	}
	defer made()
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
	if err := decodeJSON(w, r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	made, ok := h.changing(w, r, name)
	if !ok {
		return
	}
	defer made()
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
	req, err := h.gitCreateRequest(w, r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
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
	if req.Git.PollInterval, req.Git.Submodules, err = h.git.Settings.New(req.Git.PollInterval, req.Submodules); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	stack, err := gitpkg.CreateStack(ctx, h.store, h.git, req.Name, &req.Git, req.Entrypoint)
	if err != nil {
		writeError(w, http.StatusBadGateway, gitpkg.CreateFailure(err))
		return
	}
	if err := h.store.RecordChange(stack.Name, auth.By(r.Context())); err != nil {
		writeError(w, http.StatusInternalServerError, "The stack was created, but who made it could not be saved")
		return
	}
	writeJSON(w, http.StatusCreated, stackReadMetadata(stack))
}

type gitCreate struct {
	Name       string
	Entrypoint string // filename within folder, default compose.pkl
	Git        store.GitSource
	Submodules *bool // nil is the default in Settings → Git
}

// gitCreateRequest reads what a Git stack is made from. Its error names the
// wrong or missing field.
func (h *stackHandler) gitCreateRequest(w http.ResponseWriter, r *http.Request) (gitCreate, error) {
	var req gitCreate
	var body struct {
		Name       string          `json:"name"`
		Git        json.RawMessage `json:"git"`
		Entrypoint string          `json:"entrypoint"`
	}
	if err := httpx.DecodeStrict(http.MaxBytesReader(w, r.Body, maxJSONBody), &body, ""); err != nil {
		return req, err
	}
	var src struct {
		URL          string `json:"url"`
		Branch       string `json:"branch"`
		Folder       string `json:"folder"`
		ReadOnly     bool   `json:"read_only"`
		AutoDeploy   bool   `json:"auto_deploy"`
		PollInterval string `json:"poll_interval"`
		Submodules   *bool  `json:"submodules"`
	}
	if len(body.Git) > 0 {
		if err := httpx.DecodeStrict(bytes.NewReader(body.Git), &src, "git."); err != nil {
			return req, err
		}
	}
	if body.Name == "" {
		return req, errors.New("name: is required")
	}
	if src.URL == "" {
		return req, errors.New("git.url: is required")
	}
	if err := store.ValidateNewStackName(body.Name); err != nil {
		return req, fmt.Errorf("name: %w", err)
	}
	if _, err := h.store.Get(body.Name); err == nil {
		return req, errors.New("name: a stack of that name already exists")
	}
	if src.Folder != "" && !filepath.IsLocal(src.Folder) {
		return req, errors.New("git.folder: must be a relative path inside the repository")
	}
	if e := body.Entrypoint; e != "" && (!strings.HasSuffix(e, ".pkl") || strings.ContainsAny(e, `/\`)) {
		return req, errors.New("entrypoint: must be the name of a .pkl file in the folder")
	}
	if src.Branch == "" {
		src.Branch = "main"
	}
	req.Name, req.Entrypoint, req.Submodules = body.Name, body.Entrypoint, src.Submodules
	req.Git = store.GitSource{URL: src.URL, Branch: src.Branch, Folder: src.Folder, ReadOnly: src.ReadOnly, AutoDeploy: src.AutoDeploy, PollInterval: src.PollInterval}
	return req, nil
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
	repoDir, err := h.store.RepoDir(name)
	var modules []gitpkg.Submodule
	if err == nil {
		modules, err = h.git.Submodules(repoDir, stack.Git.Folder)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "the checkout cannot be read")
		return
	}
	writeJSON(w, http.StatusOK, struct {
		*store.GitSource
		SubmoduleCommits []gitpkg.Submodule `json:"submodule_commits,omitempty"`
	}{stack.Git.Redacted(), modules})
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
	if err := h.fetchRepository(r.Context(), stack); err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	repoDir, err := h.store.RepoDir(name)
	if err != nil {
		writeError(w, http.StatusBadRequest, "repository directory unavailable")
		return
	}
	ctx, cancel := httpx.Detached(r.Context(), h.deployTimeout)
	defer cancel()
	changed, commit, err := gitpkg.PullAndRecord(gitpkg.KeepEdits(ctx), h.git, h.store, name, repoDir, stack.Git)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"changed": changed, "commit": commit})
}

const maxGitPushOptionsBytes = 64 * 1024

// gitPushStack admits a request to commit and push a Git stack, holding the
// stack's lock.
func (h *stackHandler) gitPushStack(w http.ResponseWriter, r *http.Request) (stack *store.Stack, repoDir string, unlock func(), ok bool) {
	name := chi.URLParam(r, "name")
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return nil, "", nil, false
	}
	fail := func(status int, message string) (*store.Stack, string, func(), bool) {
		unlock()
		writeError(w, status, message)
		return nil, "", nil, false
	}
	stack, err := h.store.Get(name)
	if err != nil {
		return fail(http.StatusNotFound, err.Error())
	}
	if stack.Git == nil {
		return fail(http.StatusBadRequest, "stack is not git-backed")
	}
	if stack.Git.ReadOnly {
		return fail(http.StatusForbidden, "stack is read-only")
	}
	repoDir, err = h.store.RepoDir(name)
	if err != nil {
		return fail(http.StatusBadRequest, "repository directory unavailable")
	}
	return stack, repoDir, unlock, true
}

// gitPushReview lists what a push would commit, with the token the push needs.
func (h *stackHandler) gitPushReview(w http.ResponseWriter, r *http.Request) {
	stack, repoDir, unlock, ok := h.gitPushStack(w, r)
	if !ok {
		return
	}
	defer unlock()
	ctx, cancel := httpx.Detached(r.Context(), h.deployTimeout)
	defer cancel()
	review, err := h.git.ReviewCommit(ctx, repoDir, stack.Git.Branch, stack.EditorFiles())
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, review)
}

// decodeGitPushOptions reads {"token":"…","message":"…"}: an object of those
// strings, each at most once. No body is no options.
func decodeGitPushOptions(w http.ResponseWriter, r *http.Request) (map[string]string, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxGitPushOptionsBytes))
	if err != nil || !utf8.Valid(body) {
		return nil, false
	}
	options := map[string]string{}
	dec := json.NewDecoder(bytes.NewReader(body))
	tok, err := dec.Token()
	if err == io.EOF {
		return options, true
	}
	if err != nil || tok != json.Delim('{') {
		return nil, false
	}
	for dec.More() {
		tok, err := dec.Token()
		key, _ := tok.(string)
		if _, again := options[key]; err != nil || again || key != "token" && key != "message" {
			return nil, false
		}
		tok, err = dec.Token()
		value, ok := tok.(string)
		if err != nil || !ok {
			return nil, false
		}
		options[key] = value
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return nil, false
	}
	_, err = dec.Token()
	return options, err == io.EOF
}

// gitPush commits what gitPushReview listed and pushes it to origin. Streams
// output, ending without a marker when the outcome is unknown.
func (h *stackHandler) gitPush(w http.ResponseWriter, r *http.Request) {
	stack, repoDir, unlock, ok := h.gitPushStack(w, r)
	if !ok {
		return
	}
	defer unlock()
	options, ok := decodeGitPushOptions(w, r)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if options["token"] == "" {
		writeError(w, http.StatusBadRequest, "review the changes first: send the token that GET on this path returns")
		return
	}
	message := options["message"]
	if message == "" {
		message = "chore: update stack via brine"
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
	if err := h.git.CommitAndPush(ctx, repoDir, stack.Git.Branch, options["token"], message, stack.EditorFiles(), fw); err != nil {
		if errors.Is(err, gitpkg.ErrPushUnknown) {
			fmt.Fprintf(fw, "\n%s. The checkout keeps the commit.\n", err)
			return
		}
		writeActionStatus(fw, "git push", err)
		return
	}
	writeActionStatus(fw, "git push", nil)
}

func writeActionStatus(w http.ResponseWriter, action string, err error) {
	if err != nil {
		fmt.Fprintf(w, "\n[brine:error] %s failed: %s\n", action, err)
		return
	}
	fmt.Fprintf(w, "\n[brine:done] %s complete\n", action)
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
		Submodules   *bool   `json:"submodules"`
	}
	if err := decodeJSON(w, r, &patch); err != nil {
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
	if patch.Submodules != nil {
		src.Submodules = *patch.Submodules
	}
	if src.Branch != stack.Git.Branch || src.Folder != stack.Git.Folder || src.Submodules != stack.Git.Submodules {
		made, ok := h.changing(w, r, name)
		if !ok {
			return
		}
		defer made()
	}
	if err := h.store.UpdateGitSource(name, &src); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, store.ErrRepositorySource) {
			status = http.StatusConflict
		}
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, src.Redacted())
}

// setAutoRollback sets whether the stack's automatic deploys put the old
// containers back if they fail. Only the owner may.
func (h *stackHandler) setAutoRollback(w http.ResponseWriter, r *http.Request) {
	if !auth.IsOwner(r) {
		writeError(w, http.StatusForbidden, "only the owner can change this")
		return
	}
	name := chi.URLParam(r, "name")
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	var body struct {
		AutoRollback *bool `json:"auto_rollback"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxStackActionOptionsBytes)).Decode(&body); err != nil || body.AutoRollback == nil {
		writeError(w, http.StatusBadRequest, `invalid JSON: {"auto_rollback": true or false} is required`)
		return
	}
	if _, err := h.store.Get(name); err != nil {
		writeStackLookupError(w, name, err)
		return
	}
	if err := h.store.SetAutoRollback(name, *body.AutoRollback); err != nil {
		writeError(w, http.StatusInternalServerError, "the setting could not be saved")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"auto_rollback": *body.AutoRollback})
}

// refuseHostStack answers for a stack that deploys to a paired host. This API
// runs operations on this machine, and a host stack is never run here instead.
func refuseHostStack(w http.ResponseWriter, stack *store.Stack) bool {
	if stack.Host == "" {
		return false
	}
	writeError(w, http.StatusConflict, "This stack deploys to a host, which this operation does not reach yet. Nothing was run on Brine's own host.")
	return true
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

// shippedFile reports whether filename is a file the stack deploys: any kept
// file of a workspace stack, and of a Git stack only what Git tracks or the
// editor keeps, not what a container wrote there through a bind.
func (h *stackHandler) shippedFile(ctx context.Context, name, filename string) bool {
	stack, err := h.store.Get(name)
	if err != nil {
		return false
	}
	if stack.Git == nil {
		return true
	}
	repo, err := h.store.RepoDir(name)
	if err != nil || h.git == nil {
		return false
	}
	own, _ := h.store.GitSourceFiles(name)
	return h.git.Shipped(ctx, repo, stack.Git.Folder, own, filename)
}

func (h *stackHandler) isGitStack(name string) bool {
	stack, err := h.store.Get(name)
	return err == nil && stack.Git != nil
}

// changing records the person as one who changed what a plan of the stack reads,
// every stack's when name is "". It is called before the change, which is not
// made when that fails, and what it returns once the change is made, so that a
// plan which read what was there before does not count it as deployed.
func (h *stackHandler) changing(w http.ResponseWriter, r *http.Request, name string) (made func(), ok bool) {
	by := auth.By(r.Context())
	record := func() error {
		if name == "" {
			return h.store.RecordGlobalChange(by)
		}
		return h.store.RecordChange(name, by)
	}
	if err := record(); err != nil {
		writeError(w, http.StatusInternalServerError, "Who is changing the stack could not be saved, so nothing was changed")
		return nil, false
	}
	return func() {
		if err := record(); err != nil {
			log.Print("Who changed a stack could not be saved again after the change")
		}
	}, true
}
