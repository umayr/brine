package web

import (
	"strings"
	"testing"
	"time"
)

// What Brine found at startup shows on the stack list, every finding with its
// fix and every check that could not run, and on the stack's own page.
func TestLocalInventoryShowsOnTheStackListAndPage(t *testing.T) {
	r, _ := newLocalDeployRig(t)
	list := func() string { return r.do("GET", "/web/stacks", r.session, nil).Body.String() }
	page := func() string { return r.do("GET", "/stacks/web", r.session, nil).Body.String() }
	if strings.Contains(list(), "local-agent-inventory") || strings.Contains(page(), "local-agent-inventory") {
		t.Fatal("shown before the inventory ran")
	}
	at := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	r.handler.NoteLocalInventory(LocalInventory{Checked: at,
		Findings:  []LocalInventoryFinding{{Stack: "web", Kind: "differs", Reason: "its recipe reads outside its folder", Fix: "Move the file it reads into the stack's folder"}},
		Unchecked: []string{"stack broken, which cannot be read"}})
	body := list()
	for _, want := range []string{`id="local-agent-inventory"`, `<a href="/stacks/web">web</a>: its recipe reads outside its folder. Move the file it reads into the stack&#39;s folder.`,
		"Could not check stack broken, which cannot be read.", `datetime="2026-12-19T10:00:00Z"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("list: missing %q in %s", want, body)
		}
	}
	body = page()
	if !strings.Contains(body, `id="local-agent-inventory"`) || !strings.Contains(body, "<li>its recipe reads outside its folder. Move the file it reads into the stack&#39;s folder.</li>") {
		t.Fatalf("page: %s", body)
	}
	// Nothing found and nothing unchecked shows nothing.
	r.handler.NoteLocalInventory(LocalInventory{Checked: at})
	if strings.Contains(list(), "local-agent-inventory") || strings.Contains(page(), "local-agent-inventory") {
		t.Fatal("shown with nothing to show")
	}
}

// With local stacks on the dill program the inventory is not shown.
func TestLocalInventoryIsNotShownWithoutBrinesOwnAgent(t *testing.T) {
	r := newDeployRig(t)
	r.handler.NoteLocalInventory(LocalInventory{Checked: time.Now(), Findings: []LocalInventoryFinding{{Stack: "web", Reason: "r", Fix: "f"}}})
	if body := r.do("GET", "/web/stacks", r.session, nil).Body.String(); strings.Contains(body, "local-agent-inventory") {
		t.Fatalf("list: %s", body)
	}
}
