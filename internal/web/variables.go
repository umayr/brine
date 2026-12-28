package web

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/pkl"
	"github.com/umayr/brine/internal/store"
)

var errVariableSession = errors.New("session unavailable")

type variablesData struct {
	pageData
	Values map[string]string
	// Losers says, per variable, which stacks a delete takes it from.
	Losers map[string]string
	Error  string
}

type stackVariableRow struct {
	Name, Value, SharedValue string
	Local, HasShared         bool
}

// offeredVariable is one that the stack's recipe reads and nobody has set.
type offeredVariable struct {
	Name, Default string
	HasDefault    bool
}

// offeredVariables are those of the Pkl files that set does not have, with the
// values the files write out for them.
func offeredVariables(files map[string]string, set func(name string) bool) []offeredVariable {
	var all strings.Builder
	for _, name := range slices.Sorted(maps.Keys(files)) {
		all.WriteString(files[name] + "\n")
	}
	names, _ := pkl.Variables(all.String())
	defaults := pkl.Defaults(all.String())
	var out []offeredVariable
	for _, name := range names {
		if configvars.ValidName(name) && !set(name) {
			value, has := defaults[name]
			out = append(out, offeredVariable{name, value, has})
		}
	}
	return out
}

type stackVariablesData struct {
	Rows        []stackVariableRow
	Offered     []offeredVariable
	Unavailable bool
	Error       string
}

func (h *secretPages) stackVariables(ctx context.Context, name, message string) stackVariablesData {
	data := stackVariablesData{Error: message}
	shared, local, err := h.Agent.Dill().Variables.Snapshot(store.TmpID(name))
	if err != nil {
		data.Unavailable = true
		return data
	}
	names := make(map[string]struct{}, len(shared)+len(local))
	for name := range shared {
		names[name] = struct{}{}
	}
	for name := range local {
		names[name] = struct{}{}
	}
	for name := range names {
		sharedValue, hasShared := shared[name]
		value, localValue := local[name]
		if !localValue {
			value = sharedValue
		}
		data.Rows = append(data.Rows, stackVariableRow{Name: name, Value: value, SharedValue: sharedValue, Local: localValue, HasShared: hasShared})
	}
	// Files that cannot be read offer nothing; what is set is shown all the same.
	// A template's reads are the stack's own.
	if files, _, _ := h.Deploys.RepositoryModules(ctx, name, h.Stacks.ReadEditorFile); files != nil {
		data.Offered = offeredVariables(files, func(name string) bool {
			_, set := names[name]
			return set
		})
	}
	sort.Slice(data.Rows, func(i, j int) bool {
		if data.Rows[i].Local != data.Rows[j].Local {
			return !data.Rows[i].Local
		}
		return data.Rows[i].Name < data.Rows[j].Name
	})
	return data
}

func (h *secretPages) variablesPage(w http.ResponseWriter, r *http.Request) {
	if name := chi.URLParam(r, "name"); name != "" {
		if _, err := h.Stacks.Get(name); err != nil {
			http.Error(w, "Stack not found", http.StatusNotFound)
			return
		}
		http.Redirect(w, r, "/stacks/"+name+"#variables", http.StatusSeeOther)
		return
	}
	h.variablesRender(w, r, "")
}

func (h *secretPages) variablesRender(w http.ResponseWriter, r *http.Request, message string) {
	values, err := h.Agent.Dill().Variables.Values("")
	if err != nil {
		http.Error(w, "Configuration variables unavailable", http.StatusServiceUnavailable)
		return
	}
	h.render(w, "settings/variables.html", &variablesData{pageData: h.head(r, "variables"), Values: values, Losers: h.variableLosers(values), Error: message})
}

// variableLosers names, for each shared variable, the stacks that are given it:
// those without a value of their own. Stacks or values that cannot be read make
// the answer unknown, never none.
func (h *secretPages) variableLosers(values map[string]string) map[string]string {
	out := make(map[string]string, len(values))
	stacks, err := h.Stacks.List()
	broken, brokenErr := h.Stacks.Unreadable()
	names := make([]string, 0, len(stacks)+len(broken))
	for _, s := range stacks {
		names = append(names, s.Name)
	}
	for _, s := range broken {
		names = append(names, s.Name)
	}
	sort.Strings(names)
	local := make(map[string]map[string]string, len(names))
	for _, stack := range names {
		_, own, snapshotErr := h.Agent.Dill().Variables.Snapshot(store.TmpID(stack))
		err = errors.Join(err, snapshotErr)
		local[stack] = own
	}
	for name := range values {
		var losers []string
		for _, stack := range names {
			if _, own := local[stack][name]; !own {
				losers = append(losers, stack)
			}
		}
		switch {
		case errors.Join(err, brokenErr) != nil:
			out[name] = "Which stacks lose it is unknown."
		case len(names) == 0:
			out[name] = "There are no stacks, so none loses it."
		case len(losers) == 0:
			out[name] = "No stack loses it: each has its own value."
		default:
			out[name] = "Stacks that lose it: " + strings.Join(losers, ", ") + "."
		}
	}
	return out
}

func (h *secretPages) variablesSave(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 20000)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return
	}
	stack := chi.URLParam(r, "name")
	if stack != "" {
		if _, err := h.Stacks.Get(stack); err != nil {
			http.Error(w, "Stack not found", http.StatusNotFound)
			return
		}
	}
	name := strings.TrimSpace(r.PostForm.Get("name"))
	action := r.PostForm.Get("action")
	if action != "save" && action != "delete" {
		http.Error(w, "Invalid action", http.StatusBadRequest)
		return
	}
	authority := h.variableAuthority(r)
	// A global variable, with no stack named, is every stack's.
	made, ok := h.changing(w, r, stack)
	if !ok {
		return
	}
	defer made()
	if err := h.Agent.Dill().Variables.SetContext(r.Context(), store.TmpID(stack), name, r.PostForm.Get("value"), action == "delete", authority); err != nil {
		if r.Context().Err() != nil {
			http.Error(w, "Save cancelled", http.StatusRequestTimeout)
			return
		}
		if auth.CookieAuthenticated(r) && errors.Is(err, errVariableSession) {
			http.Error(w, "Session unavailable", http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		if stack != "" {
			h.stacks.stackDetailWithVariableError(w, r, err.Error())
		} else {
			h.variablesRender(w, r, err.Error())
		}
		return
	}
	target := "/variables"
	if stack != "" {
		target = "/stacks/" + stack + "#variables"
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}
