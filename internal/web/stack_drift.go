package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
)

// driftView is a check of deploys.Drift, in the page's words.
type driftView struct {
	Ref   string
	Stack string
	may
	deploys.Drift
	Changes []string
	More    int
	Why     string
	// Ahead is what changed of the source besides its files, which the page
	// says itself (pageNews).
	Ahead string
}

// VariablesAhead is whether a variable changed since the last deploy.
func (v driftView) VariablesAhead() bool { return slices.Contains(v.What, "variables") }

// Quiet is why there was nothing to compare, or what another notice explains.
func (v driftView) Quiet() string {
	switch v.Running {
	case "restored":
		return "Runs the restored image"
	case "secret_files":
		return "A secret file changed since the last deploy"
	case "rolledback":
		return "The last update was rolled back"
	case "unchecked":
		return "No: " + v.Unchecked
	}
	return ""
}

// maxDriftChanges is how many changes the page lists.
const maxDriftChanges = 12

// stackDrift answers the stack page's drift line. Only the owner may ask, as
// for a plan; nothing is changed, uploaded or saved.
func (h *deployPages) stackDrift(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.hostAccess(w, r, false)
	if !ok {
		return
	}
	host, hosted := h.Deploys.Host(stack)
	if !hosted {
		http.NotFound(w, r)
		return
	}
	view := h.driftView(r.Context(), mayOf(r), stack.Name, h.Deploys.Drift(r.Context(), stack, host, r.URL.Query().Get("fresh") == "1"))
	view.Ref = h.at(stack)
	if !view.CanRun() {
		// What a plan would change, and why it failed, can quote the source.
		view.Changes, view.More, view.Why = nil, 0, ""
	}
	h.render(w, "stack-drift", view)
}

func (h *deployPages) driftView(ctx context.Context, who may, stack string, d deploys.Drift) driftView {
	v := driftView{Stack: stack, may: who, Drift: d, More: max(0, len(d.Changes)-maxDriftChanges)}
	for _, c := range d.Changes[:len(d.Changes)-v.More] {
		v.Changes = append(v.Changes, driftChange(c))
	}
	if d.Source == "changed" && !slices.Contains(d.What, "files") {
		v.Ahead = joinWords(d.What)
	}
	switch {
	case d.Err == nil:
	case errors.Is(d.Err, deploys.ErrRecords):
		v.Why = "Deploy records could not be read."
	case errors.Is(d.Err, deploys.ErrVariables):
		v.Why = "Variables could not be read."
	default:
		n := h.hostMessage(ctx, d.Err)
		v.Why = strings.TrimSuffix(n.Title, ".") + ". " + n.Text
	}
	return v
}

// driftChange names a planned change: the resource, the verb and the fields
// it would change, without their values.
func driftChange(c *agentapi.PlannedChange) string {
	s := strings.TrimSpace(c.GetResource().GetKind() + " " + c.GetResource().GetName())
	s += ": " + c.GetVerb()
	var fields []string
	for _, f := range c.GetFields() {
		fields = append(fields, fieldLabel(f.GetName()))
	}
	if len(fields) > 0 {
		s += " (" + strings.Join(fields, ", ") + ")"
	}
	return s
}

// fieldLabel names a changed field as the pages show it. Dill names a mount
// "volume." and its path in the container, which reads as a volume of that name
// even for a delivered file.
func fieldLabel(name string) string {
	if path, ok := strings.CutPrefix(name, "volume."); ok {
		return "mount at " + path
	}
	return name
}

// joinWords is "a", "a and b" or "a, b and c".
func joinWords(words []string) string {
	switch len(words) {
	case 0:
		return ""
	case 1:
		return words[0]
	}
	return fmt.Sprintf("%s and %s", strings.Join(words[:len(words)-1], ", "), words[len(words)-1])
}
