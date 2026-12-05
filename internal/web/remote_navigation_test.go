package web

import (
	"bytes"
	"html/template"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRemoteNavigationRequiresEnablement(t *testing.T) {
	tmpl, err := template.New("layout.html").ParseFS(templateFS, "templates/layout.html", "templates/dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{}
	r := httptest.NewRequest("GET", "/", nil)
	render := func() string {
		t.Helper()
		var b bytes.Buffer
		if err := tmpl.Execute(&b, h.withGlobalTemplateData(r, &dashboardData{})); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	disabled := render()
	if strings.Contains(disabled, `href="/remote"`) || strings.Contains(disabled, "these counts do not summarize the fleet") {
		t.Fatal("disabled remote navigation or fleet guidance visible")
	}
	if !strings.Contains(disabled, "Container and image counts are from the local engine.") {
		t.Fatal("local inventory scope absent")
	}
	h.EnableRemoteNavigation()
	enabled := render()
	if !strings.Contains(enabled, `href="/remote"`) || !strings.Contains(enabled, "these counts do not summarize the fleet") {
		t.Fatal("enabled remote navigation or fleet scope absent")
	}
}
