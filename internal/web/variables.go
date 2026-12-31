package web

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/audit"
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
	// Read says that the rest was read. A page leaves that to the tab.
	Read        bool
	Rows        []stackVariableRow
	Offered     []offeredVariable
	Unavailable bool
	Error       string
}

// visibleVariable reports which of the stack's variables the request's person is
// shown, by name. An owner is shown all. With Edit, shared variables: only those
// the stack reads, and none where one of its files cannot be read.
func (h *Handler) visibleVariable(ctx context.Context, id store.StackID) func(name string) bool {
	if mayOfContext(ctx).CanOwn() {
		return func(string) bool { return true }
	}
	_, local, err := h.Agent.Dill().Variables.Snapshot(id)
	if err != nil {
		return func(string) bool { return false }
	}
	var reads []string
	if files, _, err := h.Deploys.RepositoryModules(ctx, id, h.Stacks.ReadEditorFile); err == nil {
		reads, _ = pkl.Variables(strings.Join(slices.Collect(maps.Values(files)), "\n"))
	}
	return func(name string) bool {
		_, own := local[name]
		return own || slices.Contains(reads, name)
	}
}

func (h *secretPages) stackVariables(ctx context.Context, id store.StackID, message string) stackVariablesData {
	data := stackVariablesData{Read: true, Error: message}
	shared, local, err := h.Agent.Dill().Variables.Snapshot(id)
	if err != nil {
		data.Unavailable = true
		return data
	}
	visible := h.visibleVariable(ctx, id)
	shared = maps.Clone(shared)
	maps.DeleteFunc(shared, func(name, _ string) bool { return !visible(name) })
	names := make(map[string]struct{}, len(shared)+len(local))
	for id := range shared {
		names[id] = struct{}{}
	}
	for id := range local {
		names[id] = struct{}{}
	}
	for id := range names {
		sharedValue, hasShared := shared[id]
		value, localValue := local[id]
		if !localValue {
			value = sharedValue
		}
		data.Rows = append(data.Rows, stackVariableRow{Name: id, Value: value, SharedValue: sharedValue, Local: localValue, HasShared: hasShared})
	}
	// Files that cannot be read offer nothing; what is set is shown all the same.
	// A template's reads are the stack's own.
	if files, _, _ := h.Deploys.RepositoryModules(ctx, id, h.Stacks.ReadEditorFile); files != nil {
		data.Offered = offeredVariables(files, func(id string) bool {
			_, set := names[id]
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

// stackVariablesTab is what the Variables tab of a stack's page reads when it is
// opened. It is the owner's, as the tab is.
func (h *secretPages) stackVariablesTab(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	stack, err := h.stackNamed(r)
	if !stackFound(w, err) {
		return
	}
	h.render(w, "stack-variables", &stackDetailData{pageData: h.head(r, "stacks"), Ref: h.at(stack), Stack: stack, Variables: h.stackVariables(r.Context(), stack.ID, "")})
}

func (h *secretPages) variablesPage(w http.ResponseWriter, r *http.Request) {
	if chi.URLParam(r, "name") != "" {
		if _, err := h.stackNamed(r); err != nil {
			http.Error(w, "Stack not found", http.StatusNotFound)
			return
		}
		http.Redirect(w, r, "/stacks/"+addressed(r)+"#variables", http.StatusSeeOther)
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
	labels := map[store.StackID]string{}
	for _, s := range stacks {
		labels[s.ID] = h.label(s)
	}
	for _, s := range broken {
		labels[s.ID] = h.label(&store.Stack{Name: s.Name, Host: s.Host})
	}
	// By ID: two damaged folders can be shown under one label.
	ids := slices.SortedFunc(maps.Keys(labels), func(a, b store.StackID) int {
		return cmp.Or(cmp.Compare(labels[a], labels[b]), cmp.Compare(a, b))
	})
	local := make(map[store.StackID]map[string]string, len(ids))
	for _, stack := range ids {
		_, own, snapshotErr := h.Agent.Dill().Variables.Snapshot(stack)
		err = errors.Join(err, snapshotErr)
		local[stack] = own
	}
	for name := range values {
		var losers []string
		for _, stack := range ids {
			if _, own := local[stack][name]; !own {
				losers = append(losers, labels[stack])
			}
		}
		switch {
		case errors.Join(err, brokenErr) != nil:
			out[name] = "Which stacks lose it is unknown."
		case len(ids) == 0:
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
	var id store.StackID // empty for a global variable
	if stack != "" {
		var ok bool
		if id, ok = h.alertStackAt(w, r); !ok {
			return
		}
	}
	name := strings.TrimSpace(r.PostForm.Get("name"))
	action := r.PostForm.Get("action")
	if action != "save" && action != "delete" {
		http.Error(w, "Invalid action", http.StatusBadRequest)
		return
	}
	authority := h.variableAuthority(r, id)
	// A global variable, with no stack named, is every stack's.
	made, ok := h.changing(w, r, id)
	if !ok {
		return
	}
	defer made()
	if err := h.Agent.Dill().Variables.SetContext(r.Context(), id, name, r.PostForm.Get("value"), action == "delete", authority); err != nil {
		if r.Context().Err() != nil {
			http.Error(w, "Save cancelled", http.StatusRequestTimeout)
			return
		}
		if auth.CookieAuthenticated(r) && errors.Is(err, errVariableSession) {
			http.Error(w, "Session unavailable", http.StatusUnauthorized)
			return
		}
		if errors.Is(err, errNotStillEditing) {
			audit.Failed(w)
			http.Error(w, notStillEditing, http.StatusForbidden)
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
		target = stackHref(addressed(r)) + "#variables"
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}
