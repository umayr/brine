package web

import (
	"bytes"
	"regexp"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/target"
)

func TestProjectInspectionReachableWithoutPlanning(t *testing.T) {
	templates, err := parseTemplates()
	if err != nil {
		t.Fatal(err)
	}
	for _, blocked := range []bool{true, false} {
		data := &stackDetailData{Stack: &store.Stack{Name: "demo"}, EngineAlignment: engineAlignment{Blocked: blocked}, StagingEnabled: true}
		var out bytes.Buffer
		if e := templates.pages["stacks/detail.html"].Execute(&out, data); e != nil {
			t.Fatal(e)
		}
		html := out.String()
		pos := strings.Index(html, "<section id=\"project-preview\"")
		endCompose := strings.Index(html, "<section id=\"panel-Containers\"")
		if pos < 0 || strings.Count(html, "<section id=\"project-preview\"") != 1 || pos >= endCompose {
			t.Fatalf("incorrect inspection panel position when blocked=%v", blocked)
		}
		if !strings.Contains(html[pos:], "Prepare local transfer review") {
			t.Fatal("missing separate transfer control")
		}
	}
}
func TestEndpointLabels(t *testing.T) {
	for _, tc := range []struct{ socket, label string }{{"/run/docker.sock", "Local"}, {"tcp://example.invalid:2376", "Network endpoint"}, {"", "Unconfirmed"}} {
		if got := target.Configured("docker", tc.socket).Location(); got != tc.label {
			t.Fatalf("selector %q: %s", tc.socket, got)
		}
	}
}

func TestDeployDisabledReasonIsVisibleAndDescribed(t *testing.T) {
	templates, err := parseTemplates()
	if err != nil {
		t.Fatal(err)
	}
	render := func(data *stackDetailData) string {
		var out bytes.Buffer
		if e := templates.pages["stacks/detail.html"].Execute(&out, data); e != nil {
			t.Fatal(e)
		}
		return out.String()
	}
	stack := &store.Stack{Name: "demo"}
	html := render(&stackDetailData{Stack: stack, BrokerProtected: true})
	if !strings.Contains(html, `aria-describedby="deploy-disabled-reason"`) || !strings.Contains(html, `<p id="deploy-disabled-reason" class="ui-action-note">`) || !strings.Contains(html, "Plan, Start, Stop, Restart, Down, Teardown and Delete are unavailable: Migrate off the retired secret broker first (Variables tab).") {
		t.Fatal("the broker reason is not visible helper text linked to Plan")
	}
	// A mismatched engine disables Plan with its own visible-to-assistive-tech reason.
	html = render(&stackDetailData{Stack: stack, EngineAlignment: engineAlignment{Blocked: true}})
	if !strings.Contains(html, `aria-describedby="engine-disabled-reason"`) || !strings.Contains(html, `id="engine-disabled-reason"`) || !strings.Contains(html, "Plan is unavailable: update config.engine before planning.") || strings.Contains(html, "deploy-disabled-reason") {
		t.Fatal("the engine reason is not linked to Plan")
	}
	if html := render(&stackDetailData{Stack: stack}); strings.Contains(html, "deploy-disabled-reason") || strings.Contains(html, "engine-disabled-reason") {
		t.Fatal("enabled Plan must not render a disabled reason")
	}
}

func TestGitWorkingTreeStateKeepsRawDetailBehindDisclosure(t *testing.T) {
	templates, err := parseTemplates()
	if err != nil {
		t.Fatal(err)
	}
	raw := "git --git-dir=.git: chdir /synthetic/stacks/demo/repo: no such file or directory"
	data := &stackDetailData{Stack: &store.Stack{Name: "demo", Git: &store.GitSource{URL: "https://example.invalid/repo.git", Branch: "main"}}, GitState: "Unavailable", GitStateDetail: raw}
	var out bytes.Buffer
	if e := templates.pages["stacks/detail.html"].Execute(&out, data); e != nil {
		t.Fatal(e)
	}
	html := out.String()
	if !strings.Contains(html, `<div class="stack-mono" data-git-state>Unavailable</div><details class="git-state-detail`) {
		t.Fatal("working tree headline must be the concise state")
	}
	if !strings.Contains(html, "<pre class=\"ui-raw\">"+raw+"</pre>") {
		t.Fatal("raw git detail must be preserved behind the disclosure")
	}
}

func TestStackPageHidesGitURLCredentials(t *testing.T) {
	templates, err := parseTemplates()
	if err != nil {
		t.Fatal(err)
	}
	const url = "https://synthetic-user:synthetic-secret@example.invalid/repo.git"
	var out bytes.Buffer
	data := &stackDetailData{Stack: &store.Stack{Name: "demo", Git: &store.GitSource{URL: url, Branch: "main", SyncError: "fatal: " + url}}}
	if e := templates.pages["stacks/detail.html"].Execute(&out, data); e != nil {
		t.Fatal(e)
	}
	if html := out.String(); strings.Count(html, "https://example.invalid/repo.git") != 3 || strings.Contains(html, "synthetic-") {
		t.Fatal("the page shows a user or password of the Git URL")
	}
}

func TestProtectedStackDisablesEveryRuntimeAction(t *testing.T) {
	templates, err := parseTemplates()
	if err != nil {
		t.Fatal(err)
	}
	render := func(protected bool) string {
		var out bytes.Buffer
		data := &stackDetailData{Stack: &store.Stack{Name: "demo"}, BrokerProtected: protected}
		data.HostCanStart, data.HostCanStop, data.HostCanRestart, data.HostCanDown, data.HostCanTeardown = true, true, true, true, true
		if e := templates.pages["stacks/detail.html"].Execute(&out, data); e != nil {
			t.Fatal(e)
		}
		return out.String()
	}
	buttons := func(html string) map[string]string {
		found := map[string]string{}
		for _, m := range regexp.MustCompile(`(?s)<button[^>]*data-stack-action[^>]*>.*?</button>`).FindAllString(html, -1) {
			for _, name := range []string{"Plan", "Start", "Stop", "Restart", "Down", "Teardown", "Delete"} {
				if strings.Contains(m, "<span>"+name+"</span>") {
					found[name] = m
				}
			}
		}
		return found
	}
	// The disabled attribute itself, not hx-disabled-elt.
	disabledAttr := regexp.MustCompile(`\sdisabled(\s|>)`)
	blocked := buttons(render(true))
	open := buttons(render(false))
	for _, name := range []string{"Plan", "Start", "Stop", "Restart", "Down", "Teardown", "Delete"} {
		described := "deploy-disabled-reason"
		if name == "Delete" {
			described = "delete-disabled-reason"
		}
		if b := blocked[name]; !disabledAttr.MatchString(b) || !strings.Contains(b, `aria-describedby="`+described+`"`) {
			t.Errorf("%s is not disabled with the reason on a protected stack: %s", name, b)
		}
		if b := open[name]; b == "" || disabledAttr.MatchString(b) {
			t.Errorf("%s is disabled on an ordinary stack: %s", name, b)
		}
	}
	if html := render(true); !strings.Contains(html, `id="delete-disabled-reason"`) || strings.Contains(render(false), "delete-disabled-reason") {
		t.Error("Delete's own reason is missing on a protected stack or shown on an ordinary one")
	}
}
