package api

import (
	"errors"
	"net/http"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/history"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/pkl"
	"github.com/umayr/brine/internal/store"
)

// maxComposeBody holds a Compose file of the largest size as a JSON string.
const maxComposeBody = 6*dill.MaxComposeBytes + 4<<10

type composeRequest struct {
	Compose string `json:"compose"`
	Name    string `json:"name"`
	Running bool   `json:"running"`
	Project string `json:"project"`
	Folder  string `json:"folder"`
	// EnvFiles is the text of each file env_file names, by the name in the file.
	EnvFiles map[string]string `json:"env_files"`
	// Host, "local" or a paired host's ID, reads the running project there
	// instead of a file. Project names it, and no other field but name is taken.
	Host string `json:"host"`
	// Services brings in only those of the running project.
	Services []string `json:"services"`
}

type composeProblem struct {
	Line    int    `json:"line,omitempty"`
	Service string `json:"service,omitempty"`
	Field   string `json:"field,omitempty"`
	// File is the env file the problem is in, and line then counts in it.
	File    string `json:"file,omitempty"`
	Message string `json:"message"`
	Advice  string `json:"advice"`
}

type composeVariable struct {
	Name     string `json:"name"`
	Required bool   `json:"required"`
}

type composeEnvFile struct {
	Name     string `json:"name"`
	Required bool   `json:"required"`
}

type composeSecret struct {
	Service string `json:"service"`
	Key     string `json:"key"`
	Line    int    `json:"line,omitempty"`
	// Variable holds the value; without it the value is in the recipe.
	Variable string `json:"variable,omitempty"`
}

type composeResponse struct {
	Recipe    string            `json:"recipe"`
	Variables []composeVariable `json:"variables"`
	Secrets   []composeSecret   `json:"secrets"`
	Notes     []string          `json:"notes"`
	Volumes   []string          `json:"volumes"`
	Project   string            `json:"project,omitempty"`
	Folders   []string          `json:"folders"`
	EnvFiles  []composeEnvFile  `json:"env_files"`
	// Blockers are what a running app may not work without and Dill cannot do.
	Blockers []string `json:"blockers,omitempty"`
	// Shared is what a running app has in common with containers outside it.
	Shared []composeShared `json:"shared,omitempty"`
	// Stop is set for Quadlet files whose units run: the command for the host
	// that stops them, to run before the stack is planned.
	Stop string `json:"stop,omitempty"`
}

type composeShared struct {
	Kind      string `json:"kind"`
	Name      string `json:"name,omitempty"`
	Text      string `json:"text"`
	ByCompose bool   `json:"by_compose"`
}

// compose converts Compose or Quadlet text into a recipe and what needs attention. It
// stores nothing, and the text is never logged.
func (h *stackHandler) compose(w http.ResponseWriter, r *http.Request) {
	privateResponse(w)
	var req composeRequest
	r.Body = http.MaxBytesReader(w, r.Body, maxComposeBody)
	if err := decodeJSON(w, r, &req); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			writeError(w, http.StatusRequestEntityTooLarge, "The Compose file is larger than 1 MiB.")
		} else {
			writeError(w, http.StatusBadRequest, "invalid request body")
		}
		return
	}
	if err := store.ValidateNewStackName(req.Name); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	converted, ok := h.convertCompose(w, r, req)
	if !ok {
		return
	}
	result := converted.Result
	out := composeResponse{
		Recipe: string(result.Pkl), Project: result.Project,
		Variables: []composeVariable{}, Secrets: []composeSecret{},
		Notes: append([]string{}, result.Notes...), Volumes: append([]string{}, result.Volumes...),
		Folders: append([]string{}, result.Folders...), Blockers: converted.Blockers,
	}
	// A running app's volumes and folders are those it has now.
	if req.Host != "" {
		out.Volumes = append([]string{}, converted.Volumes...)
		out.Folders = append([]string{}, converted.Folders...)
	}
	out.EnvFiles = composeEnvFiles(result.EnvFiles)
	if q := result.Quadlet; q != nil {
		out.Stop, _ = host.QuadletStop(q.Units, q.Files)
	}
	for _, v := range result.Variables {
		out.Variables = append(out.Variables, composeVariable(v))
	}
	for _, s := range result.Secrets {
		out.Secrets = append(out.Secrets, composeSecret(s))
	}
	for _, p := range converted.Shared {
		out.Shared = append(out.Shared, composeShared{p.GetKind(), p.GetName(), p.GetText(), p.GetByCompose()})
	}
	writeJSON(w, http.StatusOK, out)
}

func composeEnvFiles(files []host.ComposeEnvFile) []composeEnvFile {
	out := []composeEnvFile{}
	for _, f := range files {
		out = append(out, composeEnvFile(f))
	}
	return out
}

// convertCompose converts a file or a running app, or writes why it cannot.
func (h *stackHandler) convertCompose(w http.ResponseWriter, r *http.Request, req composeRequest) (dill.Running, bool) {
	if req.Host != "" {
		// A paired host goes by the name a stack's address gives it, or its ID.
		if id, ok := hosts.ByAddressName(h.Paired, req.Host); ok && id != "" {
			req.Host = id
		}
		if req.Compose != "" || req.Folder != "" || len(req.EnvFiles) > 0 || req.Running {
			writeError(w, http.StatusBadRequest, "a running app is read from its host: give only name, host, project and services")
			return dill.Running{}, false
		}
		audit.NoteOption(r.Context(), "from-host")
		running, err := dill.FromHost(r.Context(), h.Agents, req.Host, dill.App{Project: req.Project, Name: req.Name, Services: req.Services})
		if err == nil && !running.Apart() {
			err = errors.New(running.Shared[0].GetText())
		}
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, err.Error())
			return running, false
		}
		return running, true
	}
	if len(req.Services) > 0 {
		writeError(w, http.StatusBadRequest, "services are chosen only from a running app: give its host")
		return dill.Running{}, false
	}
	result, err := dill.ConvertCompose(dill.ComposeRequest{Compose: req.Compose, Name: req.Name, Running: req.Running,
		Project: req.Project, Folder: req.Folder, EnvFiles: req.EnvFiles}, h.Engine)
	if problems, ok := errors.AsType[host.ComposeProblems](err); ok {
		out := make([]composeProblem, len(problems))
		for i, p := range problems {
			out[i] = composeProblem{p.Line, p.Service, p.Field, p.File, p.Message, p.Advice}
		}
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "the Compose file cannot be converted",
			"problems": out, "env_files": composeEnvFiles(result.EnvFiles)})
		return dill.Running{}, false
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return dill.Running{}, false
	}
	return dill.Running{Result: result}, true
}

// createFromCompose stores a stack converted from Compose with the variables its
// env files give it, or nothing. pklContent, when given, is saved in place of the
// converted recipe.
func (h *stackHandler) createFromCompose(w http.ResponseWriter, r *http.Request, name, pklContent string, req composeRequest) {
	privateResponse(w)
	if err := store.ValidateNewStackName(name); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	req.Name = name
	target, known := "", true
	if req.Host != "" && req.Host != hostdeploy.LocalHost {
		target, known = hosts.ByAddressName(h.Paired, req.Host)
	}
	if !known {
		writeError(w, http.StatusBadRequest, "host: there is no such host")
		return
	}
	converted, ok := h.convertCompose(w, r, req)
	if !ok {
		return
	}
	result := converted.Result
	content := pklContent
	if content == "" {
		content = string(result.Pkl)
	}
	stack, err := h.Agent.Dill().Variables.CreateStack(r.Context(), target, name, "compose.pkl",
		map[string]string{"compose.pkl": pkl.WithStackName(content, name)}, result.Values, nil)
	if err != nil {
		status := http.StatusBadRequest
		if exists := (*store.ExistsError)(nil); errors.As(err, &exists) {
			status = http.StatusConflict
		}
		writeError(w, status, err.Error())
		return
	}
	audit.NoteMade(r.Context(), stack.Host, name, stack.ID)
	// Held so that nothing deploys it before its target is set.
	unlock, admitted := h.admitStack(w, r, stack.ID)
	if !admitted {
		return
	}
	defer unlock()
	if err := h.Stacks.RecordMaker(stack.ID, auth.By(r.Context())); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	h.Versions.Saved(r.Context(), stack.ID, auth.By(r.Context()), history.API)
	writeJSON(w, http.StatusCreated, h.stackReadMetadata(stack))
}
