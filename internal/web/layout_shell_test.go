package web

import (
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func renderShellPage(t *testing.T, h *Handler, page string, data any) string {
	t.Helper()
	set, err := parseTemplates()
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	if err := set.pages[page].Execute(w, h.withGlobalTemplateData(httptest.NewRequest("GET", "/", nil), data)); err != nil {
		t.Fatal(err)
	}
	return w.Body.String()
}

func links(body, landmark string) []string {
	nav := regexp.MustCompile(`(?s)<nav class="[^"]*" aria-label="` + landmark + `"[^>]*>(.*?)</nav>`).FindStringSubmatch(body)
	if nav == nil {
		return nil
	}
	var out []string
	for _, m := range regexp.MustCompile(`<a [^>]*href="([^"]+)"[^>]*>([^<]+)</a>`).FindAllStringSubmatch(nav[1], -1) {
		out = append(out, m[2]+" "+m[1])
	}
	return out
}

func TestShellNavigation(t *testing.T) {
	h := &Handler{}
	body := renderShellPage(t, h, "dashboard.html", &dashboardData{pageData: pageData{Page: "dashboard"}})
	want := []string{"Dashboard /", "Stacks /stacks", "Containers /containers", "Images /images", "Hosts /hosts", "Settings /settings"}
	if got := links(body, "Main navigation"); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("main nav %v, want %v", got, want)
	}
	if !regexp.MustCompile(`<a href="/" [^>]*aria-current="page"[^>]*>Dashboard</a>`).MatchString(body) {
		t.Error("Dashboard is not marked current")
	}
	for _, gone := range []string{"desk-more", "More navigation", "desk-product"} {
		if strings.Contains(body, gone) {
			t.Errorf("old More menu remains: %q", gone)
		}
	}
	if got := strings.Join(links(body, "Other pages"), "|"); got != "Recipes /recipes|Networks &amp; volumes /resources|Runs /runs" {
		t.Errorf("overflow links %q", got)
	}
	for _, want := range []string{
		`id="attention-pill"`, `data-palette-open`, `Search or run…`, `id="palette"`, `id="keys-dialog"`,
		`<script src="/static/vendor/app.js?v=shell-3" type="module" defer>`,
		`href="#main-content"`, `id="main-content"`, `id="toasts"`, `id="confirm-modal"`, `data-desk-theme`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("layout missing %q", want)
		}
	}
	if !regexp.MustCompile(`<a id="attention-pill"[^>]* hidden>`).MatchString(body) {
		t.Error("attention pill slot must start hidden")
	}
}

func TestShellCurrentSectionForSecondaryPages(t *testing.T) {
	h := &Handler{}
	current := func(page string) string {
		body := renderShellPage(t, h, "settings/appearance.html", &pageData{Page: page})
		wide, phone, _ := strings.Cut(body, `class="ui-bar ui-bar-nav"`)
		if sheet := map[string]string{"variables": "/settings", "recipes": "/recipes", "resources": "/resources", "runs": "/runs"}[page]; !strings.Contains(phone, `href="`+sheet+`" aria-current="page"`) || !strings.Contains(phone, `aria-haspopup="dialog" aria-current="true"`) {
			t.Errorf("%s page is not current on a phone", page)
		}
		body = wide
		m := regexp.MustCompile(`<a [^>]*href="([^"]+)"[^>]*aria-current="page"[^>]*>([^<]+)</a>`).FindAllStringSubmatch(body, -1)
		var names []string
		for _, x := range m {
			names = append(names, x[2])
		}
		return strings.Join(names, ",")
	}
	if got := current("variables"); !strings.HasPrefix(got, "Settings") {
		t.Errorf("variables page current: %q", got)
	}
	if got := current("recipes"); got != "Recipes,Appearance" {
		t.Errorf("recipes page current: %q", got)
	}
	if got := current("resources"); got != "Networks &amp; volumes,Appearance" {
		t.Errorf("resources page current: %q", got)
	}
	if got := current("runs"); got != "Runs,Appearance" {
		t.Errorf("runs page current: %q", got)
	}
}

func TestSettingsSideNav(t *testing.T) {
	want := []string{"Appearance /settings", "Live Updates /settings/live-updates", "Logs /settings/logs", "API tokens /settings/tokens", "Agents /settings/agents", "Git /settings/git", "Catalogs /settings/catalogs", "Registries /settings/registries", "Secrets /settings/secrets", "Variables /variables", "Groups /settings/groups", "Updates /settings/updates", "Reliability /settings/reliability", "Files /settings/files", "Source History /settings/source-history", "Alerts /settings/alerts", "Webhooks /settings/webhooks", "Metrics History /settings/metrics-history", "Audit log /settings/audit", "General /settings/general", "Backup /settings/backup"}
	pages := map[string]struct {
		page, current string
		data          any
	}{
		"settings/alerts.html":          {"alerts", "Alerts", &alertSettingsData{pageData: pageData{Page: "settings"}}},
		"settings/appearance.html":      {"appearance", "Appearance", &pageData{Page: "settings"}},
		"settings/live-updates.html":    {"live-updates", "Live Updates", &pageData{Page: "settings"}},
		"settings/source-history.html":  {"source-history", "Source History", &sourceHistorySettingsData{pageData: pageData{Page: "settings"}}},
		"settings/variables.html":       {"variables", "Variables", &variablesData{pageData: pageData{Page: "variables"}}},
		"settings/metrics-history.html": {"metrics-history", "Metrics History", &metricsHistorySettingsData{pageData: pageData{Page: "settings"}}},
	}
	for name, tc := range pages {
		body := renderShellPage(t, &Handler{}, name, tc.data)
		if got := links(body, "Settings sections"); strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("%s: side nav %v", name, got)
		}
		if !strings.Contains(body, `class="ui-settings"`) || !strings.Contains(body, `class="ui-settings-body"`) {
			t.Errorf("%s: not using the settings layout", name)
		}
		if strings.Contains(body, "appearance-tabs") {
			t.Errorf("%s: old tab strip remains", name)
		}
		if !regexp.MustCompile(`aria-current="page">` + tc.current + `</a>`).MatchString(body) {
			t.Errorf("%s: %s not current", name, tc.current)
		}
	}
}
