package server

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/store"
)

// Delete says what stays on the host, and can remove the secret files Brine
// wrote there. A removal that fails keeps the stack.
func TestDeleteCanRemoveTheSecretFilesBrineWrote(t *testing.T) {
	f := secretsServer(t)
	captureLog(t)
	f.bind(t)
	if result := f.webhook(t, "deploy", "req_before_delete"); result.Status != "completed" {
		t.Fatalf("deploy: %+v", result)
	}
	f.log(t)

	note := request(f.s, http.MethodGet, "/web/stacks/local/example/volumes", "", bearer)
	for _, want := range []string{"\nSecret files and uploaded project files stay on ", "\nImages left there stay; Teardown removes them.", "\nSaved data stays where the stack file's save command put it."} {
		if !strings.Contains(note.Body.String(), want) {
			t.Errorf("note lacks %q: %s", want, note.Body)
		}
	}
	if got := note.Header().Get("X-Brine-Secret-Files"); got != "1" {
		t.Errorf("secret files offered: %q", got)
	}

	body := `{"remove_containers":true,"remove_secret_files":true}`
	if w := request(f.s, http.MethodDelete, "/api/stacks/local/example", body, nil); w.Code != http.StatusUnauthorized || f.log(t) != "" {
		t.Fatalf("anonymous delete: %d", w.Code)
	}
	f.host.refuseRemove = true
	w := request(f.s, http.MethodDelete, "/api/stacks/local/example", body, bearer)
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "was not deleted") {
		t.Fatalf("failed removal: %d %s", w.Code, w.Body)
	}
	if _, err := f.st.Get("example"); err != nil {
		t.Fatalf("the stack is gone: %v", err)
	}
	// Nothing was deleted, so nothing of its bindings is.
	bound := func() []store.StackID {
		t.Helper()
		ids, err := f.s.secrets.Store.Stacks()
		if err != nil {
			t.Fatal(err)
		}
		return ids
	}
	if ids := bound(); !slices.Equal(ids, []store.StackID{"example"}) {
		t.Fatalf("bindings after a delete that was refused: %v", ids)
	}
	f.log(t)
	f.host.refuseRemove = false
	if w := request(f.s, http.MethodDelete, "/api/stacks/local/example", body, bearer); w.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	if calls := f.log(t); !strings.Contains(calls, "secrets remove db-password") {
		t.Fatalf("calls:\n%s", calls)
	}
	if ids := bound(); len(ids) != 0 {
		t.Errorf("bindings of the deleted stack stay: %v", ids)
	}
}
