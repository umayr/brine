package web

import (
	"errors"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/dill"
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
	result, err := dill.ConvertCompose(dill.ComposeRequest{
		Compose: r.PostFormValue("compose"), Name: name,
		Running: running == "yes", Project: r.PostFormValue("project"), Folder: r.PostFormValue("folder"),
	}, h.engine)
	var problems host.ComposeProblems
	switch {
	case errors.As(err, &problems):
		show(composeResult{Problems: problems})
	case err != nil:
		show(composeResult{Error: err.Error()})
	default:
		converted := composeResult{Stack: name, Running: running == "yes", Recipe: string(result.Pkl), Result: result}
		if h.localStackData != "" {
			converted.LocalFolder = filepath.Join(h.localStackData, name)
		}
		show(converted)
	}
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
