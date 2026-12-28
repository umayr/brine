package web

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/testutil"
)

// A stack whose data cannot be read is on the Stacks page and in Attention,
// never silently missing.
func TestUnreadableStackIsListed(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	root := t.TempDir()
	st := testutil.Stacks(t, root)
	useStacks(t, r.handler, st)
	testutil.OK(t, os.Mkdir(filepath.Join(root, "stacks", "half"), 0o700))
	body := r.do("GET", "/web/stacks", r.session, nil).Body.String()
	if !strings.Contains(body, `data-unreadable-stack="half"`) || !strings.Contains(body, `href="/stacks/synthetic/half"`) || strings.Contains(body, "No stacks yet") {
		t.Fatalf("inventory: %s", body)
	}
	// Every count includes it.
	if !strings.Contains(body, `data-total="1"`) || !strings.Contains(body, `data-attention="1"`) {
		t.Fatalf("inventory counts: %s", body)
	}
	if body := r.do("GET", "/attention", r.session, nil).Body.String(); !strings.Contains(body, "Stack data unreadable") || !strings.Contains(body, `href="/stacks/synthetic/half"`) {
		t.Fatalf("attention: %s", body)
	}
	if body := r.do("GET", "/web/dashboard", r.session, nil).Body.String(); !strings.Contains(body, `data-total="1"`) || !strings.Contains(body, `id="stack-row-half"`) || strings.Contains(body, "No stacks yet") {
		t.Fatalf("dashboard: %s", body)
	}
	// Its own page is in the shell, says what is wrong and offers Delete.
	page := r.do("GET", "/stacks/synthetic/half", r.session, nil)
	for _, want := range []string{`aria-label="Breadcrumb"`, "This stack's data cannot be read.", `id="unreadable-delete"`} {
		if page.Code != 200 || !strings.Contains(page.Body.String(), want) {
			t.Fatalf("stack page missing %q: %d %s", want, page.Code, page.Body.String())
		}
	}
}
