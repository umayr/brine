package web

// settingsPage is one entry of the Settings menu and of the command palette: a
// new page is one line in settingsPages. ID is what its template passes as At.
type settingsPage struct{ Group, ID, Label, Href string }

// settingsPages is in menu order, the pages of a group together.
var settingsPages = []settingsPage{
	{"This browser", "appearance", "Appearance", "/settings"},
	{"This browser", "live-updates", "Live Updates", "/settings/live-updates"},
	{"This browser", "logs", "Logs", "/settings/logs"},
	{"Access", "people", "People", "/settings/people"},
	{"Access", "tokens", "API tokens", "/settings/tokens"},
	{"Access", "agents", "Agents", "/settings/agents"},
	{"Sources", "git", "Git", "/settings/git"},
	{"Sources", "catalogs", "Catalogs", "/settings/catalogs"},
	{"Sources", "registries", "Registries", "/settings/registries"},
	{"Sources", "secrets", "Secrets", "/settings/secrets"},
	{"Sources", "variables", "Variables", "/variables"},
	{"Stacks", "groups", "Groups", "/settings/groups"},
	{"Stacks", "updates", "Updates", "/settings/updates"},
	{"Stacks", "reliability", "Reliability", "/settings/reliability"},
	{"Stacks", "files", "Files", "/settings/files"},
	{"Stacks", "source-history", "Source History", "/settings/source-history"},
	{"Watching", "alerts", "Alerts", "/settings/alerts"},
	{"Watching", "webhooks", "Webhooks", "/settings/webhooks"},
	{"Watching", "metrics-history", "Metrics History", "/settings/metrics-history"},
	{"Watching", "audit", "Audit log", "/settings/audit"},
	{"Brine", "general", "General", "/settings/general"},
	{"Brine", "backup", "Backup", "/settings/backup"},
}

type settingsGroup struct {
	Name  string
	Pages []settingsPage
}

type settingsMenuView struct {
	Current string // the label of the page shown
	Groups  []settingsGroup
}

// settingsMenu is the menu beside the page at. An account that is not an owner
// has its browser's pages, and its API tokens if a person signed in. People is
// there only with a sign-in provider.
func settingsMenu(at string, owner, sso, person bool) settingsMenuView {
	var view settingsMenuView
	for _, p := range settingsPages {
		shown := p.ID != "people" || sso
		if !owner {
			shown = p.Group == "This browser" || p.ID == "tokens" && person
		}
		if !shown {
			continue
		}
		if p.ID == at {
			view.Current = p.Label
		}
		if n := len(view.Groups); n == 0 || view.Groups[n-1].Name != p.Group {
			view.Groups = append(view.Groups, settingsGroup{Name: p.Group})
		}
		last := &view.Groups[len(view.Groups)-1]
		last.Pages = append(last.Pages, p)
	}
	return view
}
