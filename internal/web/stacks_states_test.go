package web

import (
	"errors"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

func TestStackInventoryStates(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		stacks []*store.Stack
		want   []string
	}{
		{"empty", nil, []string{"No stacks yet", "New stack"}},
		{"error", nil, []string{"Stacks not readable", "/&lt;offline&gt;/", "Retry", "data-refresh"}},
		{"populated", []*store.Stack{{ID: "example", Name: "example"}}, []string{"example", `data-total="1"`, `href="/stacks/local/example"`, `data-level="unknown"`, "ui-mark-unknown", ">not read<"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := testutil.Stacks(t, filepath.Join(t.TempDir(), "<offline>"), tc.stacks...)
			if tc.name == "error" {
				testutil.Unlisted(t, st)
			}
			h := newHandler(t, Deps{Stacks: st, Agent: agent.NewLocalAgent(containerListEngine{err: errors.New("engine down")}, nil)})
			w := httptest.NewRecorder()
			h.stacks.stackInventory(w, httptest.NewRequest("GET", "/web/stacks", nil))
			if w.Code != 200 {
				t.Fatalf("status %d", w.Code)
			}
			for _, want := range tc.want {
				if !strings.Contains(w.Body.String(), want) {
					t.Errorf("missing %q in %s", want, w.Body.String())
				}
			}
		})
	}
}

func TestStackInventoryControlIDsAreUnique(t *testing.T) {
	t.Parallel()
	h := newHandler(t, Deps{Stacks: testutil.Stacks(t, "", &store.Stack{ID: "foo", Name: "foo"}, &store.Stack{ID: "edit-foo", Name: "edit-foo"}, &store.Stack{ID: "new", Name: "new"}, &store.Stack{ID: "a_b-9", Name: "a_b-9"})})
	w := httptest.NewRecorder()
	h.stacks.stackInventory(w, httptest.NewRequest("GET", "/web/stacks", nil))
	ids := regexp.MustCompile(`\bid="([^"]+)"`).FindAllStringSubmatch(w.Body.String(), -1)
	seen := make(map[string]bool)
	for _, match := range ids {
		if seen[match[1]] {
			t.Errorf("duplicate ID %q", match[1])
		}
		seen[match[1]] = true
	}
	for _, name := range []string{"foo", "edit-foo", "new", "a_b-9"} {
		for _, part := range []string{"row", "open"} {
			id := "stack-" + part + "-" + name
			if !seen[id] {
				t.Errorf("missing ID %q", id)
			}
		}
	}
}
