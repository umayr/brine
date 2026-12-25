package web

import (
	"errors"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/umayr/brine/dill/host"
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
	return dill.ComposeRequest{
		Compose: r.PostFormValue("compose"), Name: name, Running: r.PostFormValue("running") == "yes",
		Project: r.PostFormValue("project"), Folder: r.PostFormValue("folder"), EnvFiles: files,
	}
}

// stackCompose converts a Compose file for review. Nothing is stored or sent
// anywhere; Create posts the recipe as a written stack does. The file is never
// logged and its text is only shown back, escaped.
func (h *Handler) stackCompose(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	show := func(result composeResult) { h.renderPartial(w, r, "compose-result", result) }
	r.Body = http.MaxBytesReader(w, r.Body, maxComposeForm)
	if err := r.ParseForm(); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			show(composeResult{Error: "The Compose file is larger than 1 MiB."})
		} else {
			show(composeResult{Error: "Invalid form data"})
		}
		return
	}
	name, running := r.PostFormValue("name"), r.PostFormValue("running")
	if err := store.ValidateStackName(name); err != nil {
		show(composeResult{Error: err.Error()})
		return
	}
	if running != "yes" && running != "no" {
		show(composeResult{Error: "Say whether the stack is running now."})
		return
	}
	request := composeRequest(r, name)
	result, err := dill.ConvertCompose(request, h.engine)
	var problems host.ComposeProblems
	if err != nil && !errors.As(err, &problems) {
		show(composeResult{Error: err.Error()})
		return
	}
	shown := composeResult{EnvFiles: result.EnvFiles, Ask: true}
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
		for _, v := range result.Variables {
			if _, filled := result.Values[v.Name]; filled {
				shown.Filled = append(shown.Filled, v.Name)
			} else {
				shown.Fill = append(shown.Fill, v)
			}
		}
		if h.localStackData != "" {
			shown.LocalFolder = filepath.Join(h.localStackData, name)
		}
	}
	show(shown)
}

// composeCreate makes a stack whose env files give it variables. It converts
// again for the values, saves the recipe as edited, and stores the stack with
// all of its variables or nothing.
func (h *Handler) composeCreate(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	refuse := func(message string) { h.renderAlert(w, "error", "Stack not created. "+message) }
	// The recipe comes with what it was converted from.
	r.Body = http.MaxBytesReader(w, r.Body, 2*maxComposeForm)
	if err := r.ParseForm(); err != nil {
		refuse("Invalid or oversized form data.")
		return
	}
	name, recipe := r.PostFormValue("name"), r.PostFormValue("filecontent")
	if err := store.ValidateStackName(name); err != nil {
		refuse(err.Error())
		return
	}
	if recipe == "" {
		refuse("The stack file is empty.")
		return
	}
	result, err := dill.ConvertCompose(composeRequest(r, name), h.engine)
	if err != nil {
		refuse("Convert again: what was given no longer converts.")
		return
	}
	if h.variableModeDisabled() || h.agent.Dill().Variables == nil {
		refuse("Variables are unavailable.")
		return
	}
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	_, err = h.agent.Dill().Variables.CreateStack(r.Context(), name, "compose.pkl",
		map[string]string{"compose.pkl": pkl.WithStackName(recipe, name)}, result.Values, h.variableAuthority(r))
	if err != nil {
		refuse(err.Error())
		return
	}
	if err := h.store.RecordChange(name, auth.By(r.Context())); err != nil {
		refuse("The stack was created, but who made it could not be saved.")
		return
	}
	location := "/stacks/" + name + "/edit"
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

// composeNotice is the query that makes the editor of a stack just made from a
// Compose file say what is left to do.
func composeNotice(form url.Values) string {
	query := url.Values{}
	if project := form.Get("compose_project"); project != "" && host.ValidComposeProject(project) {
		query.Set("compose", project)
	}
	for _, name := range form["compose_var"] {
		if variableName.MatchString(name) && len(query["var"]) < 50 {
			query.Add("var", name)
		}
	}
	return query.Encode()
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
