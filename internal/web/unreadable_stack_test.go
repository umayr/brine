package web

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/store"
)

// A stack whose data cannot be read is on the Stacks page and in Attention,
// never silently missing.
func TestUnreadableStackIsListed(t *testing.T) {
	r := newDeployRig(t)
	root := t.TempDir()
	st, err := store.NewFSStore(root)
	if err != nil {
		t.Fatal(err)
	}
	r.handler.store = st
	if err := os.Mkdir(filepath.Join(root, "stacks", "half"), 0o700); err != nil {
		t.Fatal(err)
	}
	body := r.do("GET", "/web/stacks", r.session, nil).Body.String()
	if !strings.Contains(body, `data-unreadable-stack="half"`) || !strings.Contains(body, "deleteUnreadableStack(") || strings.Contains(body, "No stacks yet") {
		t.Fatalf("inventory: %s", body)
	}
	if body := r.do("GET", "/attention", r.session, nil).Body.String(); !strings.Contains(body, "Stack data unreadable") {
		t.Fatalf("attention: %s", body)
	}
}
