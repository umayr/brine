package web

import (
	"strings"
	"testing"
)

func TestPeopleStepsNameBrinesAddress(t *testing.T) {
	data := &peopleSettingsData{pageData: pageData{Page: "settings"}, BrowserSession: true}
	body := renderShellPage(t, "settings/people.html", data)
	if !strings.Contains(body, `data-own-origin="https://brine.example.com"`) || !strings.Contains(body, "https://umayr.github.io/brine/access/provider/") {
		t.Error("without --public-url the example is not left for the page to replace, or the guide is no link")
	}
	data.Address = "https://brine.example.net"
	body = renderShellPage(t, "settings/people.html", data)
	for _, want := range []string{"https://brine.example.net/login/oidc/callback", "--public-url https://brine.example.net "} {
		if !strings.Contains(body, want) {
			t.Errorf("the steps do not say %q", want)
		}
	}
	if strings.Contains(body, "data-own-origin") || strings.Contains(body, "brine.example.com") {
		t.Error("the configured address is not the only one")
	}
}
