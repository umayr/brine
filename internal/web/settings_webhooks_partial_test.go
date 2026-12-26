package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

type hooksPartialDispatcher struct{ hooksFixtureDispatcher }

func (hooksPartialDispatcher) WebhookOptions(context.Context) ([]WebhookOption, error) {
	return []WebhookOption{{StackID: "valid-local", TargetID: "local", StackName: "Eligible local", TargetName: "Local", Actions: []string{"plan"}}}, webhooks.ErrPartialInventory
}
func TestHooksPartialDiscoveryRetainsValidOptions(t *testing.T) {
	t.Parallel()
	s, e := webhooks.Open(webhooks.Config{Directory: filepath.Join(t.TempDir(), "hooks"), EncryptionKey: bytes.Repeat([]byte{1}, 32)})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	h := newHandler(t, Deps{Stacks: testutil.Stacks(t, "")})
	h.Webhooks, h.Triggers = s, hooksPartialDispatcher{}
	w := httptest.NewRecorder()
	h.settings.hooksInventory(w, httptest.NewRequest("GET", "/api/webhooks/", nil))
	var got struct {
		Options   []WebhookOption
		Available bool `json:"options_available"`
		Partial   bool `json:"options_partial"`
	}
	if e = json.Unmarshal(w.Body.Bytes(), &got); e != nil || w.Code != 200 || !got.Available || !got.Partial || len(got.Options) != 1 || got.Options[0].StackID != "valid-local" {
		t.Fatal("partial discovery discarded valid authority", w.Code, e, w.Body.String())
	}
}

// A trigger's stack with no current choice is named from local inventory, and
// only the stacks the triggers name are listed.
func TestHooksInventoryNamesTriggerStacks(t *testing.T) {
	t.Parallel()
	s, e := webhooks.Open(webhooks.Config{Directory: filepath.Join(t.TempDir(), "hooks"), EncryptionKey: bytes.Repeat([]byte{1}, 32)})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	if _, _, e := s.SaveTrigger(context.Background(), webhooks.Trigger{Name: "Old", StackID: "stk_bound", TargetID: "local", Action: "plan"}); e != nil {
		t.Fatal(e)
	}
	h := newHandler(t, Deps{Stacks: testutil.Stacks(t, "")})
	h.Webhooks, h.Triggers = s, hooksNamedDispatcher{}
	w := httptest.NewRecorder()
	h.settings.hooksInventory(w, httptest.NewRequest("GET", "/api/webhooks/", nil))
	var got struct {
		StackNames map[string]string `json:"stack_names"`
	}
	if e = json.Unmarshal(w.Body.Bytes(), &got); e != nil {
		t.Fatal(e, w.Body.String())
	}
	if len(got.StackNames) != 1 || got.StackNames["stk_bound"] != "edge-app" {
		t.Fatalf("stack names %v", got.StackNames)
	}
}

type hooksNamedDispatcher struct{ hooksPartialDispatcher }

func (hooksNamedDispatcher) ActivityNames() (map[string]string, string, error) {
	return map[string]string{"stk_bound": "edge-app", "stk_other": "other"}, "local", nil
}
