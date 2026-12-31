package web

import (
	"testing"

	"github.com/umayr/brine/internal/store"
)

func TestPinnedImageOffersTheRecipe(t *testing.T) {
	row := stackRow{Stack: &store.Stack{Name: "comics"}, At: "local/comics", PinOutdated: 1}
	row.Level, row.Words = levelWaiting, wordsPinned
	for _, c := range []struct {
		role         may
		edit         string
		action, href string
	}{
		{may{}, "/stacks/local/comics/edit", "Edit", "/stacks/local/comics/edit"},
		{may{}, "", "Open", "/stacks/local/comics"},
		{may{belowDeployer: true, belowOwner: true}, "/stacks/local/comics/edit", "Open", "/stacks/local/comics"},
	} {
		row.EditHref = c.edit
		alerts, _, _, _, _ := dashboardNews(nil, nil, []stackRow{row}, false, c.role)
		if len(alerts) != 1 || alerts[0].Text != wordsPinned || alerts[0].Actions[0].Label != c.action || alerts[0].Actions[0].Href != c.href {
			t.Errorf("role %v, edit %q: %+v", c.role, c.edit, alerts)
		}
	}
}
