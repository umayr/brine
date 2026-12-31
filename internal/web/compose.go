package web

import (
	"errors"
	"maps"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/pkl"
	"github.com/umayr/brine/internal/store"
)

// maxComposeForm holds a Compose file of the largest size, percent-encoded.
const maxComposeForm = 3*dill.MaxComposeBytes + 4<<10

var variableName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,127}$`)

// composeResult is what converting a Compose file shows: why it could not be
// converted, or the recipe and what needs attention.
type composeResult struct {
	Error    string
	Problems host.ComposeProblems
	// Stack and the fields below are set for a recipe.
	Stack   string
	Running bool
	Recipe  string
	Result  host.ComposeResult
	// Defaults are the values the recipe writes out for variables not set.
	Defaults map[string]string
	// Quadlet says what was given is Quadlet files, not Compose.
	Quadlet bool
	// LocalFolder is where this machine keeps the folders the recipe binds
	// relatively.
	LocalFolder string
	// EnvFiles are the files to paste, one box each. Waiting says the recipe is
	// held back until they are given. Ask is set when the boxes are to be
	// brought up to date, as they are after every conversion.
	EnvFiles []host.ComposeEnvFile
	Waiting  bool
	Ask      bool
	// Fill are the variables left to set; Filled those the env files give.
	Fill   []host.ComposeVariable
	Filled []string
	// Warnings are shown at once and Groups behind NotesTitle.
	Warnings   []composeWarning
	Groups     []composeNotes
	NotesTitle string
}

// composeRequest reads the form the New stack page converts and creates from.
func composeRequest(r *http.Request, name string) dill.ComposeRequest {
	files := map[string]string{}
	texts := r.PostForm["env_text"]
	for i, file := range r.PostForm["env_name"] {
		if i < len(texts) {
			files[file] = texts[i]
		}
	}
	request := dill.ComposeRequest{
		Compose: r.PostFormValue("compose"), Name: name, Running: r.PostFormValue("running") == "yes",
		Project: r.PostFormValue("project"), Folder: r.PostFormValue("folder"), EnvFiles: files,
	}
	// The page asks Quadlet files for their folder on its own.
	if host.IsQuadlet(request.Compose) {
		request.Folder = r.PostFormValue("quadlet_folder")
	}
	return request
}

// stackCompose converts a Compose file for review. Nothing is stored or sent
// anywhere; Create posts the recipe as a written stack does. The file is never
// logged and its text is only shown back, escaped.
func (h *bringPages) stackCompose(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	show := func(result composeResult) { h.render(w, "compose-result", result) }
	r.Body = http.MaxBytesReader(w, r.Body, maxComposeForm)
	if err := r.ParseForm(); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			show(composeResult{Error: "The Compose file is larger than 1 MiB."})
		} else {
			show(composeResult{Error: "Invalid form data"})
		}
		return
	}
	name, running := r.PostFormValue("name"), r.PostFormValue("running")
	if err := store.ValidateNewStackName(name); err != nil {
		show(composeResult{Error: err.Error()})
		return
	}
	if running != "yes" && running != "no" {
		show(composeResult{Error: "Say whether the stack is running now."})
		return
	}
	request := composeRequest(r, name)
	result, err := dill.ConvertCompose(request, h.Engine)
	var problems host.ComposeProblems
	if err != nil && !errors.As(err, &problems) {
		show(composeResult{Error: err.Error()})
		return
	}
	shown := composeResult{EnvFiles: result.EnvFiles, Ask: true, Quadlet: host.IsQuadlet(request.Compose)}
	// A file that may be left out still gets its box before the recipe.
	for _, file := range result.EnvFiles {
		if _, given := request.EnvFiles[file.Name]; !given {
			shown.Waiting = true
		}
	}
	for _, p := range problems {
		if _, given := request.EnvFiles[p.Needs]; p.Needs != "" && !given {
			shown.Waiting = true
			continue
		}
		shown.Problems = append(shown.Problems, p)
	}
	if len(shown.Problems) == 0 && !shown.Waiting {
		shown.Stack, shown.Running, shown.Recipe, shown.Result = name, running == "yes", string(result.Pkl), result
		shown.Defaults = pkl.Defaults(shown.Recipe)
		for _, v := range result.Variables {
			if _, filled := result.Values[v.Name]; filled {
				shown.Filled = append(shown.Filled, v.Name)
			} else {
				shown.Fill = append(shown.Fill, v)
			}
		}
		if h.LocalData != "" {
			shown.LocalFolder = filepath.Join(h.LocalData, name)
		}
		shown.review()
	}
	show(shown)
}

// composeCreate makes a stack whose env files give it variables. It converts
// again for the values, saves the recipe as edited, and stores the stack with
// all of its variables or nothing.
func (h *bringPages) composeCreate(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	refuse := func(message string) { h.renderAlert(w, "error", "Stack not created. "+message) }
	// The recipe comes with what it was converted from.
	r.Body = http.MaxBytesReader(w, r.Body, 2*maxComposeForm)
	if err := r.ParseForm(); err != nil {
		refuse("Invalid or oversized form data.")
		return
	}
	name, recipe := r.PostFormValue("name"), r.PostFormValue("filecontent")
	if err := store.ValidateNewStackName(name); err != nil {
		refuse(err.Error())
		return
	}
	if recipe == "" {
		refuse("The stack file is empty.")
		return
	}
	result, err := dill.ConvertCompose(composeRequest(r, name), h.Engine)
	if err != nil {
		refuse("Convert again: what was given no longer converts.")
		return
	}
	host, hostErr := h.formHost(r.PostFormValue("host"))
	if hostErr != nil {
		refuse("The host " + hostErr.Error() + ".")
		return
	}
	made, err := h.Agent.Dill().Variables.CreateStack(r.Context(), host, name, "compose.pkl",
		map[string]string{"compose.pkl": pkl.WithStackName(recipe, name)}, result.Values, h.variableAuthority(r, ""))
	if err != nil {
		refuse(err.Error())
		return
	}
	audit.NoteMade(r.Context(), made.Host, name, made.ID)
	defer h.Agent.Dill().LockStack(made.ID)()
	if err := h.Stacks.RecordMaker(made.ID, auth.By(r.Context())); err != nil {
		refuse(sentence(err.Error()) + ".")
		return
	}
	h.created(r, made.ID)
	left := composeNotice(r.PostForm)
	maps.Copy(left, h.catalog.lackedSecrets(r.Context(), made.ID))
	w.Header().Set("HX-Redirect", madeLocation(r, h.at(made), left))
	w.WriteHeader(http.StatusOK)
}

// composeNotice is the query that makes the page of a stack just made from a
// Compose file say what is left to do.
func composeNotice(form url.Values) url.Values {
	query := url.Values{}
	if project := form.Get("compose_project"); project != "" && host.ValidComposeProject(project) {
		query.Set("compose", project)
	}
	if units, files := form["quadlet_unit"], form["quadlet_file"]; len(units) > 0 {
		if _, ok := host.QuadletStop(units, files); ok {
			query["unit"], query["file"] = units, files
		}
	}
	for _, name := range form["compose_var"] {
		if variableName.MatchString(name) && len(query["var"]) < 50 {
			query.Add("var", name)
		}
	}
	return query
}

// quadletStop is the command that composeNotice's units and files make, for a
// stack made from Quadlet files that systemd still runs, or "".
func quadletStop(r *http.Request) string {
	command, _ := host.QuadletStop(r.URL.Query()["unit"], r.URL.Query()["file"])
	return command
}

// composeProject and composeVariables read what composeNotice wrote, showing
// only well-formed names.
func composeProject(r *http.Request) string {
	if project := r.URL.Query().Get("compose"); len(project) <= 128 && host.ValidComposeProject(project) {
		return project
	}
	return ""
}

func composeVariables(r *http.Request) []string {
	var names []string
	for _, name := range r.URL.Query()["var"] {
		if variableName.MatchString(name) && len(names) < 50 {
			names = append(names, name)
		}
	}
	return names
}
