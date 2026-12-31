package web

// A diff answers what a deploy of files sent with it would change. It saves
// nothing, records no request or version and starts nothing. The files are
// checked as those of a push are, and the host plans them as it plans an agent's
// draft. auth.Middleware lets only an owner's token reach it.

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"log"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agents"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

const (
	// maxDiffBody holds all the files a stack may keep, as JSON with each in
	// base64.
	maxDiffBody = 8 << 20
	// diffReadTime bounds the sending of the files.
	diffReadTime = 30 * time.Second
)

const (
	diffBody    = `send {"files": {"<name>": "<content in base64>"}} with all the files of the stack`
	diffFromGit = "This stack's files come from a Git repository. A diff takes the files of a workspace stack only."
	diffBusy    = "another draft is being checked; try again"
	diffSlow    = "the files could not be planned in time"
	diffNoPlan  = "the host could not plan it: it may not be answering. Brine's log says more"
)

// The notes on what a plan of a draft cannot tell.
const (
	unknownHeld    = "Containers that Brine did not make and that hold services of this stack are not looked for. A deploy stops at them or asks to take them over."
	unknownSecrets = "A diff delivers no secret file, so whether a deploy restarts the services that use these is not known: "
	unknownDeploy  = "Which files differ from the last deploy is not known: Brine has no record of one whose files it can still make."
)

// verbUnknown is of a container that the plan cannot say stays as it is.
const verbUnknown = "unknown"

type diffPages struct{ *Handler }

func (h *diffPages) routes(r router) { r.long.Post("/api/stacks/{host}/{name}/diff", h.stackDiff) }

// stackDiff is the answer to a diff.
type stackDiff struct {
	DiffersFromSaved bool `json:"differs_from_saved"`
	// Files are those that differ from the last deploy that succeeded, and null
	// where what it was of is not known.
	Files []diffFile `json:"files"`
	// Changes are all that the plan lists, what stays as it is too.
	Changes []planChange `json:"changes"`
	// Unknown says what the answer cannot tell.
	Unknown []string `json:"unknown"`
}

// diffFile is how a file differs from the last deploy. Its lines are not counted
// where Why says why.
type diffFile struct {
	Name    string `json:"name"`
	Status  string `json:"status"` // added, changed or removed
	Added   *int   `json:"added"`
	Removed *int   `json:"removed"`
	Why     string `json:"why,omitempty"`
}

// noDiff is why there is no answer.
type noDiff struct {
	status  int
	why     string
	details []string
}

func (e *noDiff) Error() string { return e.why }

func noDiffFor(status int, why string, details ...string) error {
	return &noDiff{status, why, details}
}

func (h *diffPages) stackDiff(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	out, err := func() (*stackDiff, error) {
		if !auth.MayDiff(r.Context()) {
			return nil, noDiffFor(http.StatusForbidden, auth.NotComparer)
		}
		files, err := readDiffFiles(w, r)
		if err != nil {
			return nil, err
		}
		return h.diff(r, files)
	}()
	var answer any = out
	if err != nil {
		refused, ok := errors.AsType[*noDiff](err)
		if !ok {
			log.Printf("diff of %s: %v", chi.URLParam(r, "name"), err)
			refused = &noDiff{status: http.StatusInternalServerError, why: "Brine could not compare the files. Its log says why"}
		}
		if refused.status == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", "5")
		}
		w.WriteHeader(refused.status)
		answer = struct {
			Error   string   `json:"error"`
			Details []string `json:"details,omitempty"`
		}{refused.why, refused.details}
	}
	_ = json.NewEncoder(w).Encode(answer)
}

// readDiffFiles reads the files of a diff. The body is read to its end, from
// where on the server notices a client that leaves.
func readDiffFiles(w http.ResponseWriter, r *http.Request) (map[string]string, error) {
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(diffReadTime))
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxDiffBody))
	if _, over := errors.AsType[*http.MaxBytesError](err); over {
		return nil, noDiffFor(http.StatusRequestEntityTooLarge, store.ErrSourceLimit.Error())
	}
	var body struct {
		Files map[string][]byte `json:"files"`
	}
	if err != nil || json.Unmarshal(data, &body) != nil || body.Files == nil {
		return nil, noDiffFor(http.StatusBadRequest, diffBody)
	}
	files := make(map[string]string, len(body.Files))
	for name, content := range body.Files {
		files[name] = string(content)
	}
	return files, nil
}

// comparable is the workspace stack the address names, and the host that plans
// it.
func (h *diffPages) comparable(r *http.Request) (*store.Stack, string, error) {
	stack, err := h.stackNamed(r)
	switch {
	case errors.Is(err, store.ErrStackNotFound):
		return nil, "", noDiffFor(http.StatusNotFound, "stack not found")
	case err != nil:
		return nil, "", err
	case stack.Git != nil:
		return nil, "", noDiffFor(http.StatusConflict, diffFromGit)
	}
	// What Brine does not take with a push, it does not evaluate either.
	if why := h.mayNotSave(r.Context(), stack.ID); why != "" {
		return nil, "", noDiffFor(http.StatusConflict, why)
	}
	where, hosted := h.Deploys.Host(stack)
	switch {
	case stack.Host == "" && h.Deploys.LocalOff() != "":
		return nil, "", noDiffFor(http.StatusConflict, h.Deploys.LocalOff()+".")
	case !hosted || !h.Deploys.Ready():
		return nil, "", noDiffFor(http.StatusConflict, "nothing here can plan this stack")
	}
	return stack, where, nil
}

func (h *diffPages) diff(r *http.Request, files map[string]string) (*stackDiff, error) {
	stack, where, err := h.comparable(r)
	if err != nil {
		return nil, err
	}
	// One recipe that nobody accepted is evaluated at a time, and the client
	// that leaves ends it.
	ctx, done, ok := h.Agents.TryDraft(r.Context())
	if !ok {
		return nil, noDiffFor(http.StatusTooManyRequests, diffBusy)
	}
	defer done()

	was, err := h.sourceOf(ctx, stack.ID)
	switch {
	case errors.Is(err, errSourceBusy):
		return nil, noDiffFor(http.StatusConflict, "the stack is busy; try again")
	case err != nil && h.recordedMissing(stack):
		return nil, noDiffFor(http.StatusConflict, pushMissing)
	case err != nil:
		return nil, err
	}
	if err := store.CheckPushed(stack, was, files); err != nil {
		return nil, noDiffFor(http.StatusUnprocessableEntity, err.Error())
	}
	entrypoint := stack.EffectiveEntrypoint()
	found, err := h.Agent.Dill().CheckFiles(ctx, stack.ID, stack.Name, entrypoint, files)
	switch {
	case ctx.Err() != nil:
		return nil, noDiffFor(http.StatusGatewayTimeout, diffSlow)
	case err != nil:
		refused, ok := errors.AsType[*refusedPush](recipeErrors(err))
		if !ok {
			return nil, err
		}
		return nil, noDiffFor(http.StatusUnprocessableEntity, refused.why, refused.said...)
	}

	// The variables a deploy gets.
	variables, err := h.Deploys.Variables(stack.ID)
	if err != nil {
		return nil, noDiffFor(http.StatusInternalServerError, "the variables cannot be read")
	}
	hide := hider(variables)
	plan, err := h.Deploys.Requests.PlanDraft(ctx, hostdeploy.DraftInput{
		Stack: stack.Name, Host: where, Entrypoint: entrypoint, Variables: variables,
		Source: hostdeploy.Source{Kind: "draft", Archive: func() (io.ReadCloser, error) {
			return hostdeploy.ArchiveFiles(slices.Collect(maps.Keys(files)), func(name string) (string, error) { return files[name], nil })
		}},
	})
	if err != nil {
		return nil, noPlanOf(ctx, stack, err, hide)
	}

	out := &stackDiff{DiffersFromSaved: !maps.Equal(was, files), Changes: planChanges(plan, hide), Unknown: []string{unknownHeld}}
	if secrets := h.unsureSecrets(stack.ID, found, plan); len(secrets) > 0 {
		markUnknown(out.Changes, found.Needs, secrets)
		out.Unknown = append(out.Unknown, unknownSecrets+strings.Join(secrets, ", "))
	}
	if before, ok := h.Deploys.DeployedFiles(ctx, stack); ok {
		out.Files = filesSince(before, files)
	} else {
		out.Unknown = append(out.Unknown, unknownDeploy)
	}
	return out, nil
}

// noPlanOf is why the host's plan of a diff failed.
func noPlanOf(ctx context.Context, stack *store.Stack, err error, hide func(string) string) error {
	var late *hostdeploy.TimeoutError
	var refused *hostdeploy.Refused
	switch {
	case errors.Is(err, hostdeploy.ErrHostBusy):
		return noDiffFor(http.StatusTooManyRequests, err.Error())
	case errors.As(err, &refused):
		why, detail := agents.PlanProblem(err)
		var lines []string
		if detail != "" {
			lines = strings.Split(hide(detail), "\n")
		}
		return noDiffFor(http.StatusUnprocessableEntity, why, lines...)
	case errors.As(err, &late), ctx.Err() != nil:
		return noDiffFor(http.StatusGatewayTimeout, "the host did not answer in time")
	}
	log.Printf("diff of %s: %v", stack.Name, err)
	return noDiffFor(http.StatusBadGateway, diffNoPlan)
}

// unsureSecrets are the granted secret files that a deploy may find otherwise
// than the draft did, in name order: those Brine writes before a deploy, and
// those the host has no usable file of.
func (h *diffPages) unsureSecrets(id store.StackID, found host.Validation, plan *agentapi.DeployPlan) []string {
	// Bindings that cannot be read may be of any.
	bound, err := h.Secrets.Store.Load(id)
	out := slices.Clone(plan.GetUncheckedSecrets())
	for _, grant := range found.Secrets {
		if _, written := bound.Bindings[grant.Name]; written || err != nil {
			out = append(out, grant.Name)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// markUnknown says of the containers of the services that are granted one of
// secrets that what becomes of them is not known, where the plan has them stay
// as they are or be made anew for their secrets alone.
func markUnknown(changes []planChange, needs []host.Need, secrets []string) {
	uses := map[string]bool{}
	for _, need := range needs {
		if need.Kind == host.NeedSecret && slices.Contains(secrets, need.Value) {
			uses[need.Workload] = true
		}
	}
	for i := range changes {
		c := &changes[i]
		if c.of == nil || c.Kind != string(host.Container) || !uses[c.of.GetResource().GetService()] {
			continue
		}
		otherwise := slices.ContainsFunc(c.of.GetFields(), func(f *agentapi.PlannedField) bool { return !strings.HasPrefix(f.GetName(), "secret") })
		if c.Verb == "none" || c.Verb == "recreate" && !otherwise {
			c.Verb, c.Restarts = verbUnknown, nil
		}
	}
}

// filesSince are the files of after that differ from before, and those of before
// that are gone, in name order.
func filesSince(before map[string]hostdeploy.ProjectFile, after map[string]string) []diffFile {
	names := slices.AppendSeq(slices.Collect(maps.Keys(before)), maps.Keys(after))
	slices.Sort(names)
	out := []diffFile{}
	for _, name := range slices.Compact(names) {
		was, had := before[name]
		text, has := after[name]
		var now hostdeploy.ProjectFile
		if has {
			now = hostdeploy.ProjectFile{Sum: sha256.Sum256([]byte(text)), Data: []byte(text)}
		}
		file := diffFile{Name: name, Status: "changed"}
		switch {
		case !had:
			file.Status = "added"
		case !has:
			file.Status = "removed"
		case was.Sum == now.Sum:
			continue
		}
		if c := deploys.CompareFile(was, now); c.Why != "" {
			file.Why = c.Why
		} else {
			file.Added, file.Removed = &c.Added, &c.Removed
		}
		out = append(out, file)
	}
	return out
}
