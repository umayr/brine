package web

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
)

// driftView is a check of deploys.Drift, in the page's words.
type driftView struct {
	Stack string
	deploys.Drift
	Changes []string
	More    int
	Why     string
	What    string
}

// maxDriftChanges is how many changes the page lists.
const maxDriftChanges = 12

// stackDrift answers the stack page's drift line. Only the owner may ask, as
// for a plan; nothing is changed, uploaded or saved.
func (h *Handler) stackDrift(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.hostAccess(w, r, false)
	if !ok {
		return
	}
	host, hosted := h.deploys.Host(stack)
	if !hosted {
		http.NotFound(w, r)
		return
	}
	view := h.driftView(stack.Name, h.deploys.Drift(r.Context(), stack, host, r.URL.Query().Get("fresh") == "1"))
	if !mayOf(r).CanRun() {
		// What a plan would change, and why it failed, can quote the source.
		view.Changes, view.More, view.Why = nil, 0, ""
	}
	h.renderPartial(w, r, "stack-drift", view)
}

func (h *Handler) driftView(stack string, d deploys.Drift) driftView {
	v := driftView{Stack: stack, Drift: d, What: joinWords(d.What), More: max(0, len(d.Changes)-maxDriftChanges)}
	for _, c := range d.Changes[:len(d.Changes)-v.More] {
		v.Changes = append(v.Changes, driftChange(c))
	}
	switch {
	case d.Err == nil:
	case errors.Is(d.Err, deploys.ErrRecords):
		v.Why = "Deploy records could not be read."
	case errors.Is(d.Err, deploys.ErrVariables):
		v.Why = "Variables could not be read."
	default:
		n := h.hostMessage(d.Err)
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
