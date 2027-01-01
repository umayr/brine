package web

import (
	"strings"
	"testing"

	"github.com/umayr/brine/internal/settingsfile"
)

// An owner who came through a provider may not know the owner password, so the
// row that asks for it offers them a new sign-in, which brings them back.
func TestThePasswordRowOffersAPersonToSignInAgain(t *testing.T) {
	t.Parallel()
	for name, page := range map[string]struct {
		next string
		data func(pageData) any
	}{
		"settings/tokens.html": {"/settings/tokens", func(p pageData) any {
			return &tokenSettingsData{pageData: p, BrowserSession: true, CanMake: true, Password: true}
		}},
		"settings/agents.html": {"/settings/agents", func(p pageData) any {
			return &agentSettingsData{pageData: p, BrowserSession: true, Password: true}
		}},
		"settings/files.html": {"/settings/files", func(p pageData) any {
			return &fileSettingsData{pageData: p, BrowserSession: true, Password: true}
		}},
	} {
		again := `href="/login/oidc?again=1&amp;next=` + strings.ReplaceAll(page.next, "/", "%2f") + `"`
		person := renderShellPage(t, name, page.data(pageData{Page: "settings", SSO: true, Person: true, File: &settingsfile.File{}}))
		if !strings.Contains(person, "Owner password") || !strings.Contains(person, again) {
			t.Errorf("%s does not offer a person to sign in again", name)
		}
		local := renderShellPage(t, name, page.data(pageData{Page: "settings", File: &settingsfile.File{}}))
		if !strings.Contains(local, "Current password") || strings.Contains(local, "again=1") {
			t.Errorf("%s offers the local owner a sign-in at a provider", name)
		}
	}
}
