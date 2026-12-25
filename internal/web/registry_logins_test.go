package web

import (
	"errors"
	"html"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/registrylogin"
)

var takesLogins = []agentapi.Feature{agentapi.Feature_FEATURE_SAVED_LOGINS, agentapi.Feature_FEATURE_SAVED_HUB_LOGIN}

// loginRig is updateRig with a login for the web image's registry saved.
func loginRig(t *testing.T, features []agentapi.Feature, allHosts bool, only ...string) *deployRig {
	t.Helper()
	r, _ := updateRig(t, "paired", hosttest.NewImage())
	r.host.Features = features
	store := registrylogin.Open(t.TempDir())
	login, err := registrylogin.New("registry.example.com", "reader", "saved-password", allHosts, only)
	if err != nil || store.Save(login) != nil {
		t.Fatal(err)
	}
	r.svc.Login = store.For
	r.handler.EnableRegistryLogins(store)
	return r
}

// A deploy carries the saved login of a registry it pulls from, to a host that
// may use it and whose agent takes it, and to no other.
func TestADeployCarriesTheSavedLogin(t *testing.T) {
	for name, c := range map[string]struct {
		features []agentapi.Feature
		all      bool
		only     []string
		want     bool
	}{
		"all hosts":    {takesLogins, true, nil, true},
		"this host":    {takesLogins, false, []string{"h1"}, true},
		"another host": {takesLogins, false, []string{"h2"}, false},
		"older agent":  {nil, true, nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := loginRig(t, c.features, c.all, c.only...)
			r.host.Answer = func(*agentapi.DeployRequest) []*agentapi.PlannedChange {
				return []*agentapi.PlannedChange{hosttest.PullChange(webImage, "web"), hosttest.PullChange(dbImage, "db")}
			}
			review := r.post("/web/stacks/web/host/plan", nil).Body.String()
			if strings.Contains(review, "with the saved login for registry.example.com.") != c.want {
				t.Errorf("review: %s", review)
			}
			r.post("/web/stacks/web/host/apply", url.Values{"request": {requestID(t, review)}, "take_over": {"on"}})
			sent := r.host.Applied.GetLogins()
			if (len(sent) == 1) != c.want || (c.want && (sent[0].GetRegistry() != "registry.example.com" || sent[0].GetPassword() != "saved-password")) {
				t.Errorf("%d logins sent", len(sent))
			}
		})
	}
}

// Logins that cannot be read stop a pull before anything is sent.
func TestUnreadableLoginsStopAPull(t *testing.T) {
	r := loginRig(t, takesLogins, true)
	r.svc.Login = func(string, string) (*agentapi.RegistryCredentials, error) {
		return nil, registrylogin.ErrUnreadable
	}
	for _, path := range []string{"/web/stacks/web/host/plan", "/web/stacks/web/host/update-pull"} {
		r.host.Answer = func(*agentapi.DeployRequest) []*agentapi.PlannedChange {
			return []*agentapi.PlannedChange{hosttest.PullChange(webImage, "web")}
		}
		if body := r.post(path, url.Values{}).Body.String(); !strings.Contains(body, "Saved registry logins are unreadable") {
			t.Errorf("%s: %s", path, body)
		}
	}
	if len(r.host.Pulled) != 0 || r.host.Applies != 0 {
		t.Error("something was pulled")
	}
}

func TestAnUpdatePullsWithTheSavedLogin(t *testing.T) {
	r := loginRig(t, takesLogins, true)
	form := r.post("/web/stacks/web/host/plan", url.Values{"action": {"update"}}).Body.String()
	if !strings.Contains(form, "with the saved login for registry.example.com.") || strings.Contains(form, `name="registry_password"`) {
		t.Errorf("the form: %s", form)
	}
	r.post("/web/stacks/web/host/update-pull", url.Values{})
	if len(r.host.Pulled) != 2 {
		t.Fatalf("%d pulls", len(r.host.Pulled))
	}
	if c := r.host.Pulled[0].GetCredentials(); !c.GetSaved() || c.GetPassword() != "saved-password" {
		t.Error("the saved login was not used")
	}
	if r.host.Pulled[1].GetCredentials() != nil {
		t.Error("another registry was given the login")
	}
	// Why the host kept the login to itself is said in Brine's words only.
	for sent, want := range map[string]string{
		"its token service uses http": "The login for registry.example.com was not sent: its token service uses http.",
		"text of the host's own":      "The login for registry.example.com was not sent: the host found it unsafe.",
	} {
		r.host.PullLines = func(string) ([]string, error) {
			return []string{`{"error":"` + agentapi.PullNotSentText + sent + `"}`}, errors.New("internal")
		}
		if out := html.UnescapeString(r.post("/web/stacks/web/host/update-pull", url.Values{}).Body.String()); !strings.Contains(out, want) || strings.Contains(out, "own") {
			t.Errorf("no %q: %s", want, out)
		}
	}
	r.host.Pulled = r.host.Pulled[:2]
	// One given for this pull goes before the saved one, and a refusal says
	// which was used.
	r.host.PullLines = func(ref string) ([]string, error) {
		return []string{`{"error":"` + agentapi.PullLoginText + `"}`}, errors.New("internal")
	}
	for want, given := range map[string]url.Values{
		"registry.example.com refused the saved login":    {},
		"registry.example.com refused the login you gave": pullForm("registry.example.com", "u", "typed"),
	} {
		if out := r.post("/web/stacks/web/host/update-pull", given).Body.String(); !strings.Contains(out, want) || strings.Contains(out, "typed") {
			t.Errorf("no %q: %s", want, out)
		}
	}
	if c := r.host.Pulled[3].GetCredentials(); len(r.host.Pulled) != 4 || c == nil || r.host.Pulled[2].GetCredentials().GetSaved() == c.GetSaved() {
		t.Error("the saved and the given login were not each used once")
	}
}

func TestTheRegistriesPageSaysWhereALoginIsNotUsed(t *testing.T) {
	r := loginRig(t, nil, false, "h2")
	r.dir.Listed = []hosts.Host{
		{ID: "h1", Name: "edge", Connected: true, Description: &agentapi.DescribeResponse{}},
		{ID: "h2", Name: "spare", Connected: true, Description: &agentapi.DescribeResponse{Features: takesLogins[:1]}},
		{ID: "h3", Name: "silent"},
	}
	page := r.do("GET", "/settings/registries", r.session, nil).Body.String()
	for _, want := range []string{"registry.example.com", "Not used on edge:", "not used to pull on spare:"} {
		if !strings.Contains(page, want) {
			t.Errorf("no %q: %s", want, page)
		}
	}
	if strings.Contains(page, "saved-password") || strings.Contains(page, `value="reader"`) {
		t.Error("the page shows the login")
	}
	// An older agent and a host the login is not for are not asked.
	for host, want := range map[string]string{"h1": "No login is saved that this host may use.", "h2": "takes no saved logins"} {
		if out := r.post("/settings/registries/test", url.Values{"registry": {"registry.example.com"}, "host": {host}}).Body.String(); !strings.Contains(out, want) {
			t.Errorf("%s: %s", host, out)
		}
	}
}

// A listing of tags is sent the saved login as an update check is, and only to
// a host whose agent takes one.
func TestListingTagsSendsTheSavedLogin(t *testing.T) {
	for name, c := range map[string]struct {
		features []agentapi.Feature
		want     string
	}{"takes logins": {takesLogins, "saved-password"}, "older agent": {nil, ""}} {
		r := loginRig(t, append([]agentapi.Feature{agentapi.Feature_FEATURE_IMAGE_UPDATES, agentapi.Feature_FEATURE_IMAGE_VERSIONS}, c.features...), true)
		r.checks(t, filepath.Join(t.TempDir(), "checks.json"))
		deployOnce(t, r)
		page := r.post("/web/stacks/web/updates", nil).Body.String()
		if len(r.host.Asked) != 2 {
			t.Fatalf("%s: %d listings: %s", name, len(r.host.Asked), page)
		}
		// The web service is the one on the registry with a saved login.
		for _, ask := range r.host.Asked {
			want := ""
			if ask.GetService() == "web" {
				want = c.want
			}
			if ask.GetLogin().GetPassword() != want {
				t.Errorf("%s: wrong login for %s", name, ask.GetService())
			}
		}
		if strings.Contains(page, "saved-password") {
			t.Errorf("%s: the page holds the password", name)
		}
	}
}
