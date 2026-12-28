package web

import (
	"strings"
	"testing"

	"github.com/umayr/brine/internal/testutil"
)

// A stack that deploys to a paired host can be deleted from both pages. Its
// dialogs say what Brine checks and what stays on the host, and do not say that
// the target must be set back first.
func TestHostStackDeleteDialogsSayWhatStaysOnTheHost(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	testutil.OK(t, r.store.SetHost("web", "h1"))
	detail := r.do("GET", "/stacks/synthetic/web", r.session, nil).Body.String()
	for _, want := range []string{
		"Brine deletes it only if",
		"Nothing on the host is changed.",
		"This changes only where the stack deploys, not its data.",
	} {
		if !strings.Contains(detail, want) {
			t.Errorf("stack page does not say %q", want)
		}
	}
	if strings.Contains(detail, "Its containers will be stopped and removed") {
		t.Error("stack page promises to stop containers on the host")
	}
	header := map[string]string{"Cookie": r.session["Cookie"], "HX-Request": "true"}
	inventory := r.do("GET", "/web/stacks", header, nil).Body.String()
	if strings.Contains(inventory, "Set its target back") || strings.Contains(inventory, "cannot be deleted yet") {
		t.Error("the inventory still refuses to delete a host stack")
	}
	// The list offers no delete; its row leads to the page that does.
	if !strings.Contains(inventory, `href="`+r.onHost("/stacks/synthetic/web")+`"`) || strings.Contains(inventory, "stack-inventory-delete-web") {
		t.Errorf("inventory for a host stack: %s", inventory)
	}
	if delete := button(t, detail, "stack-delete-button"); strings.Contains(delete, " disabled") {
		t.Errorf("stack page Delete for a host stack: %s", delete)
	}
}
