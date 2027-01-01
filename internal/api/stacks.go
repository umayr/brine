package api

import (
	"bytes"
	"cmp"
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
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/history"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/pkl"
	"github.com/umayr/brine/internal/store"
)

type stackHandler struct {
	*API
}

// fetchRepository fetches the repository a stack was added from, so that a
// person's pull is not left with what the last poll saw.
func (h *stackHandler) fetchRepository(ctx context.Context, stack *store.Stack) error {
	if stack.Git == nil || stack.Git.Repository == "" {
		return nil
	}
	return h.Fetch(ctx, stack.Git.Repository)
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
func (h *API) stackReadMetadata(stack *store.Stack) *store.Stack {
	if stack == nil {
		return nil
	}
	metadata := *stack
	metadata.Host = hosts.AddressName(h.Names, stack.Host)
	metadata.Git = stack.Git.Redacted()
	metadata.EventHead = ""
	metadata.SourceHistory = nil
	metadata.Entrypoint = stack.EffectiveEntrypoint()
	return &metadata
}

func (h *stackHandler) list(w http.ResponseWriter, r *http.Request) {
	stacks, err := h.Stacks.List()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Stack list unavailable; check local stack storage")
		return
	}
	metadata := slices.Clone(stacks)[:0]
	for _, stack := range stacks {
		if auth.MayStack(r.Context(), stack.ID, stack.CreatedAt) {
			metadata = append(metadata, h.stackReadMetadata(stack))
		}
	}
	// Which stack an unreadable one is, is not known, so a token for chosen
	// stacks is not told of any.
	_, bound := auth.Bounds(r.Context())
	if bound || auth.Held(r.Context()) {
		writeJSON(w, http.StatusOK, metadata)
		return
	}
	broken, err := h.Stacks.Unreadable()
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
		entry := map[string]any{"name": stack.Name, "unreadable": true}
		if !stack.HostUnknown {
			entry["host"] = hosts.AddressName(h.Names, stack.Host)
		}
		listed = append(listed, entry)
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

// unreadableAt is the ID of the folder that the address names, for one that
// cannot be read, or empty where that is not one folder.
func (h *stackHandler) unreadableAt(r *http.Request) store.StackID {
	host, ok := hosts.ByAddressName(h.Names, chi.URLParam(r, "host"))
	if !ok {
		return ""
	}
	return h.Stacks.FolderOf(host, chi.URLParam(r, "name"))
}

// stackNamed is the stack that the address asked for names.
func (h *stackHandler) stackNamed(r *http.Request) (*store.Stack, error) {
	return hosts.FindStack(h.Stacks, h.Names, chi.URLParam(r, "host"), chi.URLParam(r, "name"))
}

// stackAt is the ID of the stack the address names. It answers the request when
// no stack can be told.
func (h *stackHandler) stackAt(w http.ResponseWriter, r *http.Request) (store.StackID, bool) {
	name := chi.URLParam(r, "name")
	stack, err := h.stackNamed(r)
	if err != nil {
		writeStackLookupError(w, name, err)
		return "", false
	}
	return stack.ID, true
}

func (h *stackHandler) get(w http.ResponseWriter, r *http.Request) {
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
		writeStackLookupError(w, name, err)
		return
	}
	pkl, err := h.Stacks.ReadPkl(id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "unable to read stack configuration")
		return
	}
	writeJSON(w, http.StatusOK, stackResponse{Stack: h.stackReadMetadata(stack), PklContent: &pkl})
}

type createRequest struct {
	Name string `json:"name"`
	// Host is the host's name as a stack's address has it; without one the
	// stack is on Brine's own machine.
	Host       string `json:"host"`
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
		req.Compose.Host = cmp.Or(req.Host, req.Compose.Host)
		h.createFromCompose(w, r, req.Name, req.PklContent, *req.Compose)
		return
	}
	if req.Name == "" || req.PklContent == "" {
		writeError(w, http.StatusBadRequest, "name and pkl_content are required")
		return
	}
	host, ok := h.newStackHost(req.Host)
	if !ok {
		writeError(w, http.StatusBadRequest, "host: there is no such host")
		return
	}
	stack, err := h.Stacks.CreateFiles(host, req.Name, "compose.pkl", map[string]string{"compose.pkl": pkl.WithStackName(req.PklContent, req.Name)})
	if err != nil {
		status := http.StatusBadRequest
		if exists := (*store.ExistsError)(nil); errors.As(err, &exists) {
			status = http.StatusConflict
		}
		writeError(w, status, err.Error())
		return
	}
	audit.NoteMade(r.Context(), stack.Host, stack.Name, stack.ID)
	if err := h.Stacks.RecordMaker(stack.ID, auth.By(r.Context())); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	h.Versions.Saved(r.Context(), stack.ID, auth.By(r.Context()), history.API)
	writeJSON(w, http.StatusCreated, h.stackReadMetadata(stack))
}

type updateRequest struct {
	PklContent *string `json:"pkl_content"` // "" saves an empty file
}

func (h *stackHandler) update(w http.ResponseWriter, r *http.Request) {
	id, ok := h.stackAt(w, r)
	if !ok {
		return
	}
	unlock, admitted := h.admitStack(w, r, id)
	if !admitted {
		return
	}
	defer unlock()
	var req updateRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.PklContent == nil {
		writeError(w, http.StatusBadRequest, "pkl_content is required")
		return
	}
	if refuseStaleSave(w, r, func() (string, error) { return h.Stacks.ReadPkl(id) }) {
		return
	}
	made, ok := h.saving(w, r, id)
	if !ok {
		return
	}
	defer made()
	stack, err := h.Stacks.Update(id, *req.PklContent)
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
	writeJSON(w, http.StatusOK, h.stackReadMetadata(stack))
}

const maxStackActionOptionsBytes = 4096

// decodeOptions reads an action's optional body into the targets of its keys: an
// empty body, or one object with each key at most once, spelled exactly, with a
// value of its target's type and never null, and nothing after it. An unknown
// or repeated key must not fall back to a default.
func decodeOptions(w http.ResponseWriter, r *http.Request, targets map[string]any) bool {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxStackActionOptionsBytes))
	if err != nil || !utf8.Valid(body) {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	tok, err := dec.Token()
	if err == io.EOF {
		return true
	}
	if err != nil || tok != json.Delim('{') {
		return false
	}
	for dec.More() {
		tok, err := dec.Token()
		key, _ := tok.(string)
		target, known := targets[key]
		delete(targets, key) // a second of its name is as unknown as any other
		var value json.RawMessage
		if err != nil || !known || dec.Decode(&value) != nil || string(value) == "null" || json.Unmarshal(value, target) != nil {
			return false
		}
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return false
	}
	_, err = dec.Token()
	return err == io.EOF
}

func (h *stackHandler) delete(w http.ResponseWriter, r *http.Request) {
	var opts deleteOptions
	ok := decodeOptions(w, r, map[string]any{"remove_containers": &opts.RemoveContainers, "keep_containers": &opts.KeepContainers,
		"confirm": &opts.Confirm, "forget": &opts.Forget, "remove_secret_files": &opts.RemoveSecretFiles, "stop_runs": &opts.StopRuns, "stop_anyway": &opts.StopAnyway})
	if !ok || opts.RemoveContainers && opts.KeepContainers {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	name := chi.URLParam(r, "name")
	found, err := h.stackNamed(r)
	if errors.Is(err, store.ErrStackUnreadable) {
		h.deleteUnreadable(w, r, name, opts)
		return
	}
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	unlock, admitted := h.admitStack(w, r, found.ID)
	if !admitted {
		return
	}
	defer unlock()
	// Read again now that it is held.
	stack, err := h.Stacks.Get(found.ID)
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
	if err := h.Deploys.Requests.NotMoving(r.Context(), stack.ID); err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error() + ". Nothing was deleted.", "code": "not_deleted"})
		return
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
		run := h.takeDown(agreed(r, opts.agreement), stack.ID, opts.Confirm)
		// Each answer is a fixed sentence with no Dill output, coded so the page
		// can show it.
		notDeleted := func(status int, msg string) {
			writeJSON(w, status, map[string]string{"error": msg, "code": "not_deleted"})
		}
		switch {
		case run.Held != nil:
			writeHeld(w, "delete", run.Held)
			return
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
func (h *stackHandler) deleteUnreadable(w http.ResponseWriter, r *http.Request, name string, opts deleteOptions) {
	refuse := func(status int, msg string) {
		writeJSON(w, status, map[string]string{"error": msg + " Nothing was deleted.", "code": "not_deleted"})
	}
	if opts.RemoveSecretFiles {
		refuse(http.StatusBadRequest, "Where this stack deployed is unknown, so nothing is removed from a host.")
		return
	}
	switch {
	case opts.RemoveContainers || opts.Forget:
		refuse(http.StatusConflict, "The stack's data cannot be read, so only its folder can be deleted.")
	case opts.Confirm != name:
		refuse(http.StatusBadRequest, "The stack's data cannot be read. Type its name exactly to delete it.")
	default:
		// By host and name: another host may have a damaged stack of this name too.
		id := h.unreadableAt(r)
		broken, err := h.Stacks.Unreadable()
		i := slices.IndexFunc(broken, func(s store.UnreadableStack) bool { return s.ID == id })
		if err != nil || i < 0 {
			refuse(http.StatusInternalServerError, "The stack's folder could not be deleted.")
			return
		}
		unlock, admitted := h.admitStack(w, r, broken[i].ID)
		if !admitted {
			return
		}
		defer unlock()
		if h.Stacks.DeleteUnreadable(broken[i].ID) != nil {
			refuse(http.StatusInternalServerError, "The stack's folder could not be deleted.")
			return
		}
		h.dropVersions(r.Context(), broken[i].ID)
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
		defer cancel()
		if h.OnDeleted(ctx, &store.Stack{ID: broken[i].ID, Name: name, Host: broken[i].Host}) != nil {
			log.Printf("stack %s was deleted, but not all that Brine kept for it", name)
		}
		if h.Disk.UnreadableStackDeleted(broken[i].ID) != nil {
			note := "Its deploy records are kept: one has no final answer or cannot be read. Until host-deploys/" + string(broken[i].ID) + " is deleted from Brine's data folder, no image can be removed. Delete it once nothing of the stack is unfinished on its host."
			log.Printf("stack %s was deleted. %s", name, note)
			writeJSON(w, http.StatusOK, map[string]string{"deleted": name, "note": note})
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
	if h.paired == nil {
		refuseHostStack(w, stack)
		return
	}
	// Each refusal is the page's fixed notice, shown as it is (code not_deleted).
	refuse := func(status int, msg string) {
		writeJSON(w, status, map[string]string{"error": msg, "code": "not_deleted"})
	}
	host, found := h.paired.dir.Get(stack.Host)
	if !found {
		refuse(http.StatusConflict, "The stack's host is no longer paired, so whether its containers remain is unknown. Nothing was deleted. The stack page offers Forget this stack.")
		return
	}
	// Held from before the unresolved check until the record is gone, so no
	// request can start in between and leave containers with no record.
	holdCtx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	release, err := h.Deploys.Hold(holdCtx, stack.ID)
	if err != nil {
		msg := "A request for this stack on " + host.Name + " is being planned or sent."
		if held, words := hostdeploy.HeldReason(err); held != "" {
			msg = words + "."
		}
		refuse(http.StatusConflict, msg+" Nothing was deleted.")
		return
	}
	defer release()
	unresolved, err := h.Deploys.Unresolved(stack.ID)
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
	rm := &remote{host: host, engine: h.paired.open(host.ID)}
	remaining := 0
	if err := h.paired.read(r.Context(), func(ctx context.Context) (err error) {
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
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	release, err := h.Deploys.Hold(ctx, stack.ID)
	if err != nil {
		return refuse(http.StatusConflict, "A request for this stack is being planned or sent.")
	}
	if unresolved, err := h.Deploys.Unresolved(stack.ID); err != nil || unresolved {
		release()
		return refuse(http.StatusConflict, "A request for this stack has no final answer yet, or could not be read.")
	}
	remaining, err := countContainers(ctx, h.Agent.Engine(), stack.Name)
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
	if stack.Host == "" || h.paired == nil {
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
	release, err := h.Deploys.Hold(holdCtx, stack.ID)
	if err != nil {
		msg := "A request for this stack is being planned or sent."
		if held, words := hostdeploy.HeldReason(err); held != "" {
			msg = words + "."
		}
		refuse(http.StatusConflict, msg)
		return
	}
	defer release()
	host, paired := h.paired.dir.Get(stack.Host)
	if paired && host.Connected && host.Refused == "" {
		refuse(http.StatusConflict, host.Name+" is connected, so use Delete.")
		return
	}
	unresolved, err := h.Deploys.Unresolved(stack.ID)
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
	RemoveContainers bool
	// KeepContainers deletes a stack on Brine's own host whose containers remain
	// there, or may.
	KeepContainers bool
	Confirm        string
	Forget         bool
	// RemoveSecretFiles also removes the files Brine wrote on the host.
	RemoveSecretFiles bool
	// The runs of jobs the removal of the containers may stop, and the services
	// it may stop though they said not now.
	agreement
}

// lifecycle centralizes the shared authorization, locking, history, and streaming
// steps while keeping action-specific engine checks explicit at the call sites.
// lifecycle answers a lifecycle route: the stack's host plans the action and
// applies it in one call, whether that is a paired host or Brine's own agent.
func (h *stackHandler) lifecycle(w http.ResponseWriter, r *http.Request, action string) {
	privateResponse(w)
	name := chi.URLParam(r, "name")
	id, ok := h.stackAt(w, r)
	if !ok {
		return
	}
	unlock, admitted := h.admitRun(w, r, id)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.Stacks.Get(id)
	if err != nil {
		writeStackLookupError(w, name, err)
		return
	}
	h.hostLifecycle(w, readAgreement(w, r), stack, action)
}

// up takes {"rollback": true} to put the previous containers back if the deploy
// fails, and {"remove_snapshots": true} to delete expired snapshots once it has
// succeeded. Without them it does neither, as before.
func (h *stackHandler) up(w http.ResponseWriter, r *http.Request) {
	var rollback, removeSnapshots bool
	var takeOver []string
	var stop agreement
	if !decodeOptions(w, r, map[string]any{"rollback": &rollback, "remove_snapshots": &removeSnapshots, "take_over_volumes": &takeOver, "stop_runs": &stop.StopRuns, "stop_anyway": &stop.StopAnyway}) {
		privateResponse(w)
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	r = agreed(r, stop)
	h.withStack(w, r, func(stack *store.Stack) {
		writeHostRun(w, "up", h.run(r, stack.ID, func(ctx context.Context, by string) (hostdeploy.AutomateResult, error) {
			return h.Deploys.Up(ctx, stack.ID, by, rollback, removeSnapshots, takeOver...)
		}))
	})
}

// recover settles an interrupted update with rollback, keeping the previous or
// the current containers. There is no default. It needs no project.
func (h *stackHandler) recover(w http.ResponseWriter, r *http.Request) {
	var choice hostdeploy.RecoverChoice
	if !decodeOptions(w, r, map[string]any{"choice": &choice}) || (choice != hostdeploy.RecoverPrevious && choice != hostdeploy.RecoverCurrent) {
		privateResponse(w)
		writeError(w, http.StatusBadRequest, `choice must be "previous" or "current"`)
		return
	}
	h.withStack(w, r, func(stack *store.Stack) {
		writeHostRun(w, "recover", h.run(r, stack.ID, func(ctx context.Context, by string) (hostdeploy.AutomateResult, error) {
			return h.Deploys.Recover(ctx, stack.ID, by, choice)
		}))
	})
}

// withStack admits the request on the stack and runs do when its host can be
// reached from here.
func (h *stackHandler) withStack(w http.ResponseWriter, r *http.Request, do func(*store.Stack)) {
	privateResponse(w)
	name := chi.URLParam(r, "name")
	id, ok := h.stackAt(w, r)
	if !ok {
		return
	}
	unlock, admitted := h.admitRun(w, r, id)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.Stacks.Get(id)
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
	var confirmation string
	var stop agreement
	if !decodeOptions(w, r, map[string]any{"confirm": &confirmation, "stop_runs": &stop.StopRuns, "stop_anyway": &stop.StopAnyway}) {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	r = agreed(r, stop)
	name := chi.URLParam(r, "name")
	id, ok := h.stackAt(w, r)
	if !ok {
		return
	}
	if name == "" || confirmation != name {
		writeError(w, http.StatusConflict, "Teardown requires exact stack-name confirmation; no operation started")
		return
	}
	unlock, admitted := h.admitRun(w, r, id)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.Stacks.Get(id)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	h.hostTeardown(w, r, stack, confirmation)
}

func (h *stackHandler) plan(w http.ResponseWriter, r *http.Request) {
	privateResponse(w)
	name := chi.URLParam(r, "name")
	id, ok := h.stackAt(w, r)
	if !ok {
		return
	}
	unlock, admitted := h.admitRun(w, r, id)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.Stacks.Get(id)
	if err != nil {
		writeStackLookupError(w, name, err)
		return
	}
	h.hostPlan(w, r, stack)
}

func (h *stackHandler) validate(w http.ResponseWriter, r *http.Request) {
	privateResponse(w)
	name := chi.URLParam(r, "name")
	id, ok := h.stackAt(w, r)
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
		writeStackLookupError(w, name, err)
		return
	}
	copied, err := h.Agent.Dill().Copy(r.Context(), stack.PklPath)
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
	list, rm, ok := h.stackContainers(w, r)
	if !ok {
		return
	}
	// A paired host's agent sends restart counts with its containers.
	if rm == nil {
		engine.AttachRestartCounts(r.Context(), h.Agent.Engine(), list)
	}
	writeJSON(w, http.StatusOK, shown(r, list))
}

// stackContainers reads the containers of the stack in the address from where
// they run: rm is its paired host, or nil for this machine. ok is false when the
// request was answered.
func (h *stackHandler) stackContainers(w http.ResponseWriter, r *http.Request) (list []engine.ContainerInfo, rm *remote, ok bool) {
	name := chi.URLParam(r, "name")
	var all []engine.ContainerInfo
	// A name no stack has is still asked about: containers carry it on the host.
	host, known := hosts.ByAddressName(h.Names, chi.URLParam(r, "host"))
	if !known {
		writeError(w, http.StatusNotFound, "stack not found")
		return nil, nil, false
	}
	stack, err := h.stackNamed(r)
	if err == nil {
		unlock, admitted := h.readStack(w, r, stack.ID)
		if !admitted {
			return nil, nil, false
		}
		defer unlock()
		stack, err = h.Stacks.Get(stack.ID)
		unlock()
	}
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
	if host != "" {
		if all, rm, ok = h.hostContainers(w, r, host); !ok {
			return nil, nil, false
		}
	} else {
		var err error
		if all, err = h.readContainers(r.Context(), hostdeploy.LocalHost); err != nil {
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
	return h.marked(host, list), rm, true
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
		h.paired.containerLogs(w, r, rm, list[at].ID, follow, tail)
		return
	}
	localLogs(w, r, h.Agent.Engine(), list[at].ID, follow, tail)
}

// --- Stack file management ---

func (h *stackHandler) listFiles(w http.ResponseWriter, r *http.Request) {
	const unavailable = "Stack file list unavailable; check the stack name and local workspace storage"
	found, err := h.stackNamed(r)
	if err != nil {
		writeError(w, http.StatusNotFound, unavailable)
		return
	}
	unlock, admitted := h.readStack(w, r, found.ID)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.Stacks.Get(found.ID)
	var files gitpkg.Files
	if err == nil {
		files, err = h.Git.StackFiles(r.Context(), h.Stacks, stack)
	}
	if err != nil || files.Unlisted {
		writeError(w, http.StatusNotFound, unavailable)
		return
	}
	writeJSON(w, http.StatusOK, files.Names)
}

func (h *stackHandler) getFile(w http.ResponseWriter, r *http.Request) {
	id, ok := h.stackAt(w, r)
	if !ok {
		return
	}
	unlock, admitted := h.readStack(w, r, id)
	if !admitted {
		return
	}
	defer unlock()
	filename := routeFilename(r)
	var content string
	var err error
	if h.isGitStack(id) {
		var raw []byte
		raw, err = h.Stacks.ReadGitFile(id, filename)
		content = string(raw)
	} else {
		content, err = h.Stacks.ReadFile(id, filename)
	}
	if err == nil && !h.shippedFile(r.Context(), id, filename) {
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
	id, ok := h.stackAt(w, r)
	if !ok {
		return
	}
	unlock, admitted := h.admitStack(w, r, id)
	if !admitted {
		return
	}
	defer unlock()
	filename := routeFilename(r)
	if refuseStaleSave(w, r, func() (string, error) { return h.Stacks.ReadFile(id, filename) }) {
		return
	}
	// A body of application/octet-stream is the file's bytes themselves.
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt == "application/octet-stream" {
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, store.MaxFileBytes+1))
		if err != nil {
			writeError(w, http.StatusRequestEntityTooLarge, "The file is larger than the stack's files may be")
			return
		}
		made, ok := h.saving(w, r, id)
		if !ok {
			return
		}
		defer made()
		if err := h.Stacks.WriteFileBytes(id, filename, data); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var body struct {
		Content *string `json:"content"` // "" saves an empty file
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if body.Content == nil {
		writeError(w, http.StatusBadRequest, "content is required")
		return
	}
	made, ok := h.saving(w, r, id)
	if !ok {
		return
	}
	defer made()
	if err := h.Git.SaveFile(r.Context(), h.Stacks, id, filename, *body.Content); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *stackHandler) deleteFile(w http.ResponseWriter, r *http.Request) {
	id, ok := h.stackAt(w, r)
	if !ok {
		return
	}
	unlock, admitted := h.admitStack(w, r, id)
	if !admitted {
		return
	}
	defer unlock()
	filename := routeFilename(r)
	made, ok := h.saving(w, r, id)
	if !ok {
		return
	}
	defer made()
	if err := h.Git.RemoveFile(r.Context(), h.Stacks, id, filename); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *stackHandler) setEntrypoint(w http.ResponseWriter, r *http.Request) {
	id, ok := h.stackAt(w, r)
	if !ok {
		return
	}
	unlock, admitted := h.admitStack(w, r, id)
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
	made, ok := h.saving(w, r, id)
	if !ok {
		return
	}
	defer made()
	if err := h.Stacks.SetEntrypoint(id, body.Filename); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// newStackHost is the host a body names for a new stack, by the name or ID its
// address has; none is Brine's own machine.
func (h *stackHandler) newStackHost(name string) (string, bool) {
	if name == "" {
		return "", true
	}
	id, ok := hosts.ByAddressName(h.Names, name)
	if ok && id != "" {
		ok = h.Paired != nil
		if ok {
			_, ok = h.Paired.Get(id)
		}
	}
	return id, ok
}

// --- Git operations ---

// createFromGit clones a remote repo and registers the stack.
func (h *stackHandler) createFromGit(w http.ResponseWriter, r *http.Request) {
	req, err := h.gitCreateRequest(w, r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	ctx, cancel := gitpkg.CreateContext(r.Context(), h.DeployTimeout)
	defer cancel()
	if req.Git.PollInterval, req.Git.Submodules, err = h.Git.Settings.New(req.Git.PollInterval, req.Submodules); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	stack, err := gitpkg.CreateStack(ctx, h.Stacks, h.Git, req.Host, req.Name, &req.Git, req.Entrypoint)
	if err != nil {
		writeError(w, http.StatusBadGateway, gitpkg.CreateFailure(err))
		return
	}
	audit.NoteMade(r.Context(), stack.Host, stack.Name, stack.ID)
	if err := h.Stacks.RecordMaker(stack.ID, auth.By(r.Context())); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, h.stackReadMetadata(stack))
}

type gitCreate struct {
	Name       string
	Host       string // the host's ID, "" for Brine's own machine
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
		Host       string          `json:"host"`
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
	var known bool
	if req.Host, known = h.newStackHost(body.Host); !known {
		return req, errors.New("host: there is no such host")
	}
	if err := h.Stacks.NameFree(req.Host, body.Name, ""); err != nil {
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
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	if stack.Git == nil {
		writeError(w, http.StatusBadRequest, "stack is not git-backed")
		return
	}
	repoDir, err := h.Stacks.RepoDir(id)
	var modules []gitpkg.Submodule
	if err == nil {
		modules, err = h.Git.Submodules(repoDir, stack.Git.Folder)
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
	id, ok := h.stackAt(w, r)
	if !ok {
		return
	}
	unlock, admitted := h.admitStack(w, r, id)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.Stacks.Get(id)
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
	repoDir, err := h.Stacks.RepoDir(id)
	if err != nil {
		writeError(w, http.StatusBadRequest, "repository directory unavailable")
		return
	}
	ctx, cancel := httpx.Detached(r.Context(), h.DeployTimeout)
	defer cancel()
	changed, commit, err := gitpkg.PullAndRecord(gitpkg.KeepEdits(ctx), h.Git, h.Stacks, id, repoDir, stack.Git)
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
	id, ok := h.stackAt(w, r)
	if !ok {
		return
	}
	unlock, admitted := h.admitStack(w, r, id)
	if !admitted {
		return nil, "", nil, false
	}
	fail := func(status int, message string) (*store.Stack, string, func(), bool) {
		unlock()
		writeError(w, status, message)
		return nil, "", nil, false
	}
	stack, err := h.Stacks.Get(id)
	if err != nil {
		return fail(http.StatusNotFound, err.Error())
	}
	if stack.Git == nil {
		return fail(http.StatusBadRequest, "stack is not git-backed")
	}
	if stack.Git.ReadOnly {
		return fail(http.StatusForbidden, "stack is read-only")
	}
	repoDir, err = h.Stacks.RepoDir(id)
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
	ctx, cancel := httpx.Detached(r.Context(), h.DeployTimeout)
	defer cancel()
	review, err := h.Git.ReviewCommit(ctx, repoDir, stack.Git.Branch, stack.EditorFiles())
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

	ctx, cancel := httpx.Detached(r.Context(), h.DeployTimeout)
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
	if err := h.Git.CommitAndPush(ctx, repoDir, stack.Git.Branch, options["token"], message, stack.EditorFiles(), fw); err != nil {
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
	id, ok := h.stackAt(w, r)
	if !ok {
		return
	}
	unlock, admitted := h.admitStack(w, r, id)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.Stacks.Get(id)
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
		made, ok := h.changing(w, r, id)
		if !ok {
			return
		}
		defer made()
	}
	if err := h.Stacks.UpdateGitSource(id, &src); err != nil {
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
	id, ok := h.stackAt(w, r)
	if !ok {
		return
	}
	unlock, admitted := h.admitStack(w, r, id)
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
	if _, err := h.Stacks.Get(id); err != nil {
		writeStackLookupError(w, name, err)
		return
	}
	if err := h.Stacks.SetAutoRollback(id, *body.AutoRollback); err != nil {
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
func (h *stackHandler) shippedFile(ctx context.Context, id store.StackID, filename string) bool {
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

func (h *stackHandler) isGitStack(id store.StackID) bool {
	stack, err := h.Stacks.Get(id)
	return err == nil && stack.Git != nil
}

// changing records the person as one who changed what a plan of the stack reads,
// every stack's when name is "". It is called before the change, which is not
// made when that fails, and what it returns once the change is made, so that a
// plan which read what was there before does not count it as deployed.
func (h *stackHandler) changing(w http.ResponseWriter, r *http.Request, id store.StackID) (made func(), ok bool) {
	by := auth.By(r.Context())
	record := func() error {
		if id == "" {
			return h.Stacks.RecordGlobalChange(by)
		}
		return h.Stacks.RecordChange(id, by)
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

// saving is changing for a save of the stack's files, of which it keeps the
// versions before and after.
func (h *stackHandler) saving(w http.ResponseWriter, r *http.Request, id store.StackID) (made func(), ok bool) {
	changed, ok := h.changing(w, r, id)
	if !ok {
		return nil, false
	}
	saved := h.Versions.Saving(r.Context(), id, auth.By(r.Context()), history.API)
	return func() { changed(); saved() }, true
}
