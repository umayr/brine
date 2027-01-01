package web

import (
	"encoding/json"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/groups"
)

func TestFoundationsAreShownAndSavedInOrder(t *testing.T) {
	t.Parallel()
	r, _ := reliabilityRig(t)
	r.handler.Groups = groups.Open(filepath.Join(t.TempDir(), "groups.json"), groups.Stacks(r.handler.Stacks, r.handler))
	st, err := r.store.Get("web")
	if err != nil {
		t.Fatal(err)
	}
	identity, _, err := groups.Stacks(r.handler.Stacks, r.handler).Stack(st.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.handler.Groups.SaveFoundations([]groups.Member{{Stack: st.ID, Identity: identity}}); err != nil {
		t.Fatal(err)
	}
	page := r.do("GET", "/settings/reliability", r.session, nil).Body.String()
	for _, want := range []string{`data-tip="Start first, stop and update last"`, `id="foundations-row"`, `>web</a>`, `aria-label="Move web up"`} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	at := r.handler.at(st)
	// The API reads the ordered list.
	req := r.do("GET", "/api/foundations", r.session, nil)
	var got struct{ Stacks []string }
	if req.Code != 200 || json.Unmarshal(req.Body.Bytes(), &got) != nil || len(got.Stacks) != 1 || got.Stacks[0] != at {
		t.Fatalf("read: %d %s", req.Code, req.Body)
	}
	if w := r.post("/settings/foundations", url.Values{"stack": {at}}); w.Code != 200 || !strings.Contains(w.Body.String(), "Saved") {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	if w := r.post("/settings/foundations/move", url.Values{"stack": {at}, "to": {"up"}}); !strings.Contains(w.Body.String(), "cannot be moved") {
		t.Fatalf("move: %d %s", w.Code, w.Body)
	}
}
