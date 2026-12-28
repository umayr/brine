package web

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/groups"
	"github.com/umayr/brine/internal/webhooks"
)

func TestGroupSaysWhichStackLacksItsRule(t *testing.T) {
	t.Parallel()
	r, svc := waitRig(t)
	ctx, h := context.Background(), r.handler
	h.Groups = groups.Open(filepath.Join(t.TempDir(), "groups.json"), groups.Stacks(h.Stacks, h.Paired))
	d := &backupFixtureDispatcher{refuse: true}
	h.Webhooks, h.Triggers = svc, d
	st, err := h.Stacks.Get("web")
	if err != nil {
		t.Fatal(err)
	}
	id := webhooks.StackID(st.ID, st.CreatedAt)
	if _, err := h.Groups.Save(groups.Group{Name: "media", Stacks: []groups.Member{{Stack: "web", Identity: id}},
		Rule: &groups.Rule{Steps: []string{"same"}, Days: webhooks.UpdateDays, From: "01:00", Until: "05:00", Zone: "UTC"}}); err != nil {
		t.Fatal(err)
	}
	const lacks = "does not have this rule"
	page := func() string { return r.do("GET", "/settings/groups", r.session, nil).Body.String() }
	h.SyncGroupRules(ctx)
	if rule, err := svc.UpdateRule(ctx, id); err != nil || rule != nil || !strings.Contains(page(), lacks) {
		t.Fatalf("a rule that could not be saved is not told: %+v %v %s", rule, err, page())
	}
	d.refuse = false
	h.SyncGroupRules(ctx)
	if rule, err := svc.UpdateRule(ctx, id); err != nil || rule == nil || strings.Contains(page(), lacks) {
		t.Fatalf("after it could: %+v %v", rule, err)
	}
}
