package server

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/umayr/brine/internal/webhooks"
)

// Deleting a stack deletes its schedules and triggers. One whose stack is gone
// already is named as such, so that it can be deleted.
func TestDeletedStackKeepsNoTriggers(t *testing.T) {
	s := webhookServer(t)
	s.webhookDispatcher = &webhookDispatcher{s: s}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := s.prepareWebhooks(ctx); err != nil {
		t.Fatal(err)
	}
	defer s.webhooks.Close()
	save := func(name, stackID string) webhooks.Trigger {
		tr, _, err := s.webhooks.SaveTrigger(ctx, webhooks.Trigger{Name: name, StackID: stackID, TargetID: "local_x", Action: "plan", Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		return tr
	}
	for _, name := range []string{"gone", "kept"} {
		st, err := s.store.Create(name, "")
		if err != nil {
			t.Fatal(err)
		}
		save(name, webhooks.StackID(st.Name, st.CreatedAt))
	}
	orphan := save("orphan", "stack_of_nothing")
	token := map[string]string{"Authorization": "Bearer fixture-token"}

	if w := request(s, http.MethodDelete, "/api/stacks/gone", "", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous delete: %d", w.Code)
	}
	if list, _ := s.webhooks.Triggers(ctx); len(list) != 3 {
		t.Fatalf("a refused delete changed triggers: %v", list)
	}
	if w := request(s, http.MethodDelete, "/api/stacks/gone", `{"keep_containers":true}`, token); w.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	list, err := s.webhooks.Triggers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tr := range list {
		names = append(names, tr.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"kept", "orphan"}) {
		t.Fatalf("triggers left: %v", names)
	}

	w := request(s, http.MethodGet, "/api/webhooks", "", token)
	var inventory struct {
		Deleted []string `json:"deleted_stack_triggers"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &inventory); err != nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if !slices.Equal(inventory.Deleted, []string{orphan.ID}) {
		t.Fatalf("marked as deleted: %v", inventory.Deleted)
	}
}
