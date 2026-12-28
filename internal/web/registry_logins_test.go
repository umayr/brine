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

// loginRig is updateRig with a login for the web image's registry saved.
func loginRig(t *testing.T, allHosts bool, only ...string) *deployRig {
	t.Helper()
	r, _ := updateRig(t, "paired", hosttest.NewImage())
	r.host.Features = []agentapi.Feature{agentapi.Feature_FEATURE_SAVED_HUB_LOGIN}
	store := registrylogin.Open(t.TempDir())
	login, err := registrylogin.New("registry.example.com", "reader", "saved-password", allHosts, only)
	if err != nil || store.Save(login) != nil {
		t.Fatal(err)
	}
	r.svc.Login = store.For
	r.handler.RegistryLogins = store
	return r
}

// A deploy carries the saved login of a registry it pulls from, to a host that
// may use it, and to no other.
func TestADeployCarriesTheSavedLogin(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		all  bool
		only []string
		want bool
	}{
		"all hosts":    {true, nil, true},
		"this host":    {false, []string{"h1"}, true},
		"another host": {false, []string{"h2"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := loginRig(t, c.all, c.only...)
			r.host.Answer = func(*agentapi.DeployRequest) []*agentapi.PlannedChange {
				return []*agentapi.PlannedChange{hosttest.PullChange(webImage, "web"), hosttest.PullChange(dbImage, "db")}
			}
			review := r.post("/web/stacks/local/web/host/plan", nil).Body.String()
			if strings.Contains(review, "<dt>Saved login</dt><dd>registry.example.com</dd>") != c.want {
				t.Errorf("review: %s", review)
			}
			r.post("/web/stacks/local/web/host/apply", url.Values{"request": {requestID(t, review)}, "take_over": {"on"}})
			sent := r.host.Applied.GetLogins()
			if (len(sent) == 1) != c.want || (c.want && (sent[0].GetRegistry() != "registry.example.com" || sent[0].GetPassword() != "saved-password")) {
				t.Errorf("%d logins sent", len(sent))
			}
		})
	}
}

// Logins that cannot be read stop a pull before anything is sent.
func TestUnreadableLoginsStopAPull(t *testing.T) {
	t.Parallel()
	r := loginRig(t, true)
	r.svc.Login = func(string, string) (*agentapi.RegistryCredentials, error) {
		return nil, registrylogin.ErrUnreadable
	}
	for _, path := range []string{"/web/stacks/local/web/host/plan", "/web/stacks/local/web/host/update-pull"} {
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
	t.Parallel()
	r := loginRig(t, true)
	form := r.post("/web/stacks/local/web/host/plan", url.Values{"action": {"update"}}).Body.String()
	if !strings.Contains(form, "<dt>Saved login</dt><dd>registry.example.com</dd>") || strings.Contains(form, `name="registry_password"`) {
		t.Errorf("the form: %s", form)
	}
	r.post("/web/stacks/local/web/host/update-pull", url.Values{})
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
		if out := html.UnescapeString(r.post("/web/stacks/local/web/host/update-pull", url.Values{}).Body.String()); !strings.Contains(out, want) || strings.Contains(out, "own") {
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
		if out := r.post("/web/stacks/local/web/host/update-pull", given).Body.String(); !strings.Contains(out, want) || strings.Contains(out, "typed") {
			t.Errorf("no %q: %s", want, out)
		}
	}
	if c := r.host.Pulled[3].GetCredentials(); len(r.host.Pulled) != 4 || c == nil || r.host.Pulled[2].GetCredentials().GetSaved() == c.GetSaved() {
		t.Error("the saved and the given login were not each used once")
	}
}

func TestTheRegistriesPageSaysWhereALoginIsNotUsed(t *testing.T) {
	t.Parallel()
	r := loginRig(t, false, "h2")
	r.dir.Listed = []hosts.Host{
		{ID: "h1", Name: "edge", Connected: true, Description: &agentapi.DescribeResponse{}},
		{ID: "h2", Name: "spare", Connected: true, Description: &agentapi.DescribeResponse{Access: agentapi.Access_ACCESS_DEPLOY}},
		{ID: "h3", Name: "silent"},
	}
	page := r.do("GET", "/settings/registries", r.session, nil).Body.String()
	for _, want := range []string{"registry.example.com", "Not used on edge", "Docker Hub login not used on spare"} {
		if !strings.Contains(page, want) {
			t.Errorf("no %q: %s", want, page)
		}
	}
	if strings.Contains(page, "saved-password") || strings.Contains(page, `value="reader"`) {
		t.Error("the page shows the login")
	}
}

// A listing of tags is sent the saved login as an update check is.
func TestListingTagsSendsTheSavedLogin(t *testing.T) {
	t.Parallel()
	r := loginRig(t, true)
	r.checks(t, filepath.Join(t.TempDir(), "checks.json"))
	deployOnce(t, r)
	page := r.post("/web/stacks/local/web/updates", nil).Body.String()
	if len(r.host.Asked) != 2 {
		t.Fatalf("%d listings: %s", len(r.host.Asked), page)
	}
	// The web service is the one on the registry with a saved login.
	for _, ask := range r.host.Asked {
		if (ask.GetLogin().GetPassword() == "saved-password") != (ask.GetService() == "web") {
			t.Errorf("wrong login for %s", ask.GetService())
		}
	}
	if strings.Contains(page, "saved-password") {
		t.Error("the page holds the password")
	}
}
